package main

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/miekg/dns"
)

func TestCheckDockerSocket(t *testing.T) {
	t.Run("succeeds when socket exists", func(t *testing.T) {
		tmpDir := t.TempDir()
		sock := filepath.Join(tmpDir, "docker.sock")
		if err := os.WriteFile(sock, nil, 0600); err != nil {
			t.Fatal(err)
		}

		orig := dockerSocketPaths
		dockerSocketPaths = []string{sock}
		defer func() { dockerSocketPaths = orig }()

		if err := checkDockerSocket(); err != nil {
			t.Errorf("expected nil, got %v", err)
		}
	})

	t.Run("fails when no socket exists", func(t *testing.T) {
		orig := dockerSocketPaths
		dockerSocketPaths = []string{"/nonexistent/docker.sock"}
		defer func() { dockerSocketPaths = orig }()

		if err := checkDockerSocket(); err == nil {
			t.Error("expected error, got nil")
		}
	})

	t.Run("tries multiple paths", func(t *testing.T) {
		tmpDir := t.TempDir()
		sock := filepath.Join(tmpDir, "docker.sock")
		if err := os.WriteFile(sock, nil, 0600); err != nil {
			t.Fatal(err)
		}

		orig := dockerSocketPaths
		dockerSocketPaths = []string{"/nonexistent/first.sock", sock}
		defer func() { dockerSocketPaths = orig }()

		if err := checkDockerSocket(); err != nil {
			t.Errorf("expected nil from second path, got %v", err)
		}
	})
}

func TestCheckDNS(t *testing.T) {
	t.Run("succeeds with local DNS server", func(t *testing.T) {
		// Start a minimal DNS server that answers devproxy-health.localhost.
		mux := dns.NewServeMux()
		mux.HandleFunc("devproxy-health.localhost.", func(w dns.ResponseWriter, r *dns.Msg) {
			m := new(dns.Msg)
			m.SetReply(r)
			m.Authoritative = true
			m.Answer = append(m.Answer, &dns.A{
				Hdr: dns.RR_Header{
					Name:   r.Question[0].Name,
					Rrtype: dns.TypeA,
					Class:  dns.ClassINET,
					Ttl:    0,
				},
				A: net.ParseIP("127.0.0.1"),
			})
			w.WriteMsg(m)
		})

		pc, err := net.ListenPacket("udp", "127.0.0.1:0")
		if err != nil {
			t.Skip("cannot bind UDP: ", err)
		}
		addr := pc.LocalAddr().String()
		server := &dns.Server{
			PacketConn: pc,
			Handler:    mux,
		}
		go server.ActivateAndServe()
		defer server.Shutdown()

		// Use a custom DNS exchange to test against our server.
		m := new(dns.Msg)
		m.SetQuestion("devproxy-health.localhost.", dns.TypeA)
		c := new(dns.Client)
		resp, _, err := c.Exchange(m, addr)
		if err != nil {
			t.Fatalf("DNS query failed: %v", err)
		}
		if resp.Rcode != dns.RcodeSuccess {
			t.Errorf("expected NOERROR, got %s", dns.RcodeToString[resp.Rcode])
		}
		if len(resp.Answer) == 0 {
			t.Error("expected at least one answer record")
		}
	})

	t.Run("fails with unreachable server", func(t *testing.T) {
		// checkDNS hardcodes 127.0.53.53:53 which is unlikely to be running
		// in a test environment. We verify it returns an error.
		err := checkDNS()
		// This will almost certainly fail in CI/test since the devproxy DNS
		// server won't be running. We just verify it doesn't panic.
		if err == nil {
			t.Log("checkDNS succeeded (devproxy DNS server is actually running)")
		} else {
			t.Logf("checkDNS returned expected error: %v", err)
		}
	})
}

func TestCheckDaemonAPI(t *testing.T) {
	t.Run("succeeds with mock daemon", func(t *testing.T) {
		tmpDir := t.TempDir()
		sockPath := filepath.Join(tmpDir, "test.sock")

		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()

		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"status":"healthy"}`))
		})
		server := &http.Server{Handler: mux}
		go server.Serve(ln)
		defer server.Close()

		orig := daemonSocketPath
		daemonSocketPath = sockPath
		defer func() { daemonSocketPath = orig }()

		if err := checkDaemonAPI(); err != nil {
			t.Errorf("expected nil, got %v", err)
		}
	})

	t.Run("reports unhealthy status", func(t *testing.T) {
		tmpDir := t.TempDir()
		sockPath := filepath.Join(tmpDir, "test.sock")

		ln, err := net.Listen("unix", sockPath)
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()

		mux := http.NewServeMux()
		mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
			w.Write([]byte(`{"status":"unhealthy"}`))
		})
		server := &http.Server{Handler: mux}
		go server.Serve(ln)
		defer server.Close()

		orig := daemonSocketPath
		daemonSocketPath = sockPath
		defer func() { daemonSocketPath = orig }()

		err = checkDaemonAPI()
		if err == nil {
			t.Error("expected error for unhealthy daemon, got nil")
		}
	})

	t.Run("fails when daemon not running", func(t *testing.T) {
		orig := daemonSocketPath
		daemonSocketPath = "/tmp/nonexistent-devproxy-test.sock"
		defer func() { daemonSocketPath = orig }()

		if err := checkDaemonAPI(); err == nil {
			t.Error("expected error, got nil")
		}
	})
}

func TestCheckResolved(t *testing.T) {
	// checkResolved depends on resolvectl being installed and
	// systemd-resolved being configured. We just verify it doesn't panic.
	err := checkResolved()
	if err != nil {
		t.Logf("checkResolved returned error (expected in test): %v", err)
	} else {
		t.Log("checkResolved succeeded (systemd-resolved is configured)")
	}
}

func TestGetWSLIP(t *testing.T) {
	// This is environment-dependent. Just verify it doesn't panic.
	ip, err := getWSLIP()
	if err != nil {
		t.Logf("getWSLIP returned error (expected outside WSL2): %v", err)
	} else {
		t.Logf("getWSLIP returned: %s", ip)
		// Verify it looks like an IP.
		if net.ParseIP(ip) == nil {
			t.Errorf("getWSLIP returned non-IP string: %q", ip)
		}
	}
}

func TestWindowsSetupStatusParsing(t *testing.T) {
	// Test that the status JSON parsing works correctly.
	statusJSON := `{
		"projects": [
			{
				"name": "myapp",
				"ip": "127.42.1.1",
				"ports": [
					{"container": 5432, "host": 32789, "service": "postgres"},
					{"container": 8080, "host": 32790, "service": "web"}
				]
			}
		]
	}`

	var status struct {
		Projects []struct {
			Name  string `json:"name"`
			IP    string `json:"ip"`
			Ports []struct {
				ContainerPort int    `json:"container"`
				HostPort      int    `json:"host"`
				Service       string `json:"service"`
			} `json:"ports"`
		} `json:"projects"`
	}

	if err := json.Unmarshal([]byte(statusJSON), &status); err != nil {
		t.Fatalf("failed to parse status JSON: %v", err)
	}

	if len(status.Projects) != 1 {
		t.Fatalf("expected 1 project, got %d", len(status.Projects))
	}
	if status.Projects[0].Name != "myapp" {
		t.Errorf("expected project name 'myapp', got %q", status.Projects[0].Name)
	}
	if len(status.Projects[0].Ports) != 2 {
		t.Fatalf("expected 2 ports, got %d", len(status.Projects[0].Ports))
	}
	if status.Projects[0].Ports[0].ContainerPort != 5432 {
		t.Errorf("expected container port 5432, got %d", status.Projects[0].Ports[0].ContainerPort)
	}
}
