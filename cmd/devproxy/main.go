package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/alysnnix/devproxy/internal/daemon"
	"github.com/alysnnix/devproxy/internal/ipman"
	"github.com/alysnnix/devproxy/internal/state"
	"github.com/alysnnix/devproxy/internal/windows"
	"github.com/miekg/dns"
)

var version = "v1.0.0"

const (
	colorReset = "\033[0m"
	colorBold  = "\033[1m"
	colorDim   = "\033[2m"
	colorGreen = "\033[32m"
	colorRed   = "\033[31m"
	colorCyan  = "\033[36m"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: devproxy <command>")
		fmt.Fprintln(os.Stderr, "commands: daemon, down, status, cleanup, doctor, windows-setup, windows-cleanup")
		os.Exit(1)
	}

	switch os.Args[1] {
	case "daemon":
		runDaemon()
	case "down":
		runDown()
	case "status":
		runStatus()
	case "cleanup":
		runCleanup()
	case "doctor":
		runDoctor()
	case "windows-setup":
		runWindowsSetup()
	case "windows-cleanup":
		runWindowsCleanup()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		os.Exit(1)
	}
}

func runDaemon() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug})))

	dataDir := os.Getenv("STATE_DIRECTORY")
	if dataDir == "" {
		dataDir = "/var/lib/devproxy"
	}

	socketPath := os.Getenv("RUNTIME_DIRECTORY")
	if socketPath == "" {
		socketPath = "/run/devproxy"
	}
	socketPath += "/devproxy.sock"

	d := daemon.New(dataDir, socketPath)
	if err := d.Run(); err != nil {
		slog.Error("daemon failed", "error", err)
		os.Exit(1)
	}
}

func runDown() {
	pidPath := "/run/devproxy/devproxy.pid"

	data, err := os.ReadFile(pidPath)
	if err != nil {
		fmt.Println("No devproxy daemon running")
		return
	}

	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		fmt.Fprintf(os.Stderr, "invalid PID file: %v\n", err)
		os.Remove(pidPath)
		return
	}

	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		fmt.Fprintf(os.Stderr, "failed to stop daemon (PID %d): %v\n", pid, err)
		os.Remove(pidPath)
		return
	}

	fmt.Printf("stopped devproxy daemon (PID %d)\n", pid)
	os.Remove(pidPath)

	// Cleanup stale state
	s := state.New("")
	m := ipman.New(s)
	m.CleanupLoopbackIPs()
	fmt.Println("Cleaned up loopback IPs")
}

func runStatus() {
	jsonFlag := false
	verboseFlag := false
	for _, arg := range os.Args[2:] {
		switch arg {
		case "--json":
			jsonFlag = true
		case "--verbose", "-v":
			verboseFlag = true
		}
	}

	client := unixClient("/run/devproxy/devproxy.sock")
	resp, err := client.Get("http://devproxy/status")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: daemon not running? %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()

	if jsonFlag {
		var raw json.RawMessage
		json.NewDecoder(resp.Body).Decode(&raw)
		out, _ := json.MarshalIndent(raw, "", "  ")
		fmt.Println(string(out))
		return
	}

	var result struct {
		Projects []struct {
			Name      string `json:"name"`
			IP        string `json:"ip"`
			WindowsIP string `json:"windowsIp"`
			Ports     []struct {
				Container int    `json:"container"`
				Host      int    `json:"host"`
				Service   string `json:"service"`
			} `json:"ports"`
		} `json:"projects"`
	}
	json.NewDecoder(resp.Body).Decode(&result)

	if len(result.Projects) == 0 {
		fmt.Println()
		fmt.Printf("  %sNo projects running.%s\n", colorDim, colorReset)
		fmt.Printf("  Start a docker-compose project to get started.\n")
		fmt.Println()
		return
	}

	totalServices := 0
	for _, p := range result.Projects {
		totalServices += len(p.Ports)
	}

	fmt.Println()
	fmt.Printf("  %sdevproxy%s %s%s%s · %d projects · %d services\n",
		colorBold, colorReset, colorDim, version, colorReset,
		len(result.Projects), totalServices)
	fmt.Println()

	if verboseFlag {
		fmt.Printf("  %s       SERVICE              ENDPOINT                          WINDOWS%s\n", colorDim, colorReset)
	} else {
		fmt.Printf("  %s       SERVICE              ENDPOINT%s\n", colorDim, colorReset)
	}

	for i, p := range result.Projects {
		fmt.Printf("  %s%s%s %s· %s%s\n",
			colorBold, p.Name, colorReset,
			colorDim, p.IP, colorReset)

		for j, port := range p.Ports {
			connector := "├─"
			if j == len(p.Ports)-1 {
				connector = "└─"
			}

			endpoint := fmt.Sprintf("%s.localhost:%d", p.Name, port.Container)

			if verboseFlag {
				winEndpoint := fmt.Sprintf("%s:%d", p.WindowsIP, port.Container)
				fmt.Printf("  %s %s●%s %-20s %s%-33s%s %s%s%s\n",
					connector, colorGreen, colorReset,
					port.Service,
					colorCyan, endpoint, colorReset,
					colorDim, winEndpoint, colorReset)
			} else {
				fmt.Printf("  %s %s●%s %-20s %s%s%s\n",
					connector, colorGreen, colorReset,
					port.Service,
					colorCyan, endpoint, colorReset)
			}
		}

		if i < len(result.Projects)-1 {
			fmt.Println()
		}
	}
	fmt.Println()
}

func runCleanup() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	fmt.Println("Cleaning up stale devproxy state...")

	s := state.New("")
	m := ipman.New(s)
	if err := m.CleanupLoopbackIPs(); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		fmt.Println("Note: cleanup requires root/CAP_NET_ADMIN")
		os.Exit(1)
	}
	fmt.Println("Cleanup complete")
}

func unixClient(sockPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return net.Dial("unix", sockPath)
			},
		},
	}
}

// dockerSocketPaths lists the Docker socket paths to try, in order.
var dockerSocketPaths = []string{
	"/var/run/docker.sock",
	"/mnt/wsl/docker-desktop/shared-sockets/guest-services/docker.sock",
}

// checkDockerSocket verifies that the Docker socket is accessible.
func checkDockerSocket() error {
	for _, p := range dockerSocketPaths {
		if _, err := os.Stat(p); err == nil {
			return nil
		}
	}
	return fmt.Errorf("Docker socket not found (tried %s)", strings.Join(dockerSocketPaths, ", "))
}

// checkDNS queries devproxy-health.localhost on 127.0.53.53:53.
func checkDNS() error {
	m := new(dns.Msg)
	m.SetQuestion("devproxy-health.localhost.", dns.TypeA)

	c := new(dns.Client)
	resp, _, err := c.Exchange(m, "127.0.53.53:53")
	if err != nil {
		return fmt.Errorf("DNS query failed: %w", err)
	}
	if resp.Rcode != dns.RcodeSuccess {
		return fmt.Errorf("DNS query returned rcode %d (%s)", resp.Rcode, dns.RcodeToString[resp.Rcode])
	}
	return nil
}

// daemonSocketPath is the default path to the devproxy daemon socket.
var daemonSocketPath = "/run/devproxy/devproxy.sock"

// checkDaemonAPI connects to the daemon Unix socket and GETs /health.
func checkDaemonAPI() error {
	client := unixClient(daemonSocketPath)
	resp, err := client.Get("http://devproxy/health")
	if err != nil {
		return fmt.Errorf("cannot reach daemon: %w", err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("daemon unhealthy (status %d): %s", resp.StatusCode, string(body))
	}
	return nil
}

// checkResolved runs resolvectl to verify systemd-resolved can resolve
// devproxy-health.localhost.
func checkResolved() error {
	cmd := exec.Command("resolvectl", "query", "devproxy-health.localhost")
	output, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("resolvectl failed: %s", strings.TrimSpace(string(output)))
	}
	return nil
}

func runDoctor() {
	type check struct {
		name string
		fn   func() error
	}

	checks := []check{
		{"Docker socket", checkDockerSocket},
		{"DNS server (127.0.53.53)", checkDNS},
		{"Daemon API", checkDaemonAPI},
		{"systemd-resolved", checkResolved},
	}

	allPassed := true
	dnsDirectOK := false

	fmt.Println()
	for _, c := range checks {
		err := c.fn()
		if err != nil {
			fmt.Printf("  %s✗%s %s: %v\n", colorRed, colorReset, c.name, err)
			allPassed = false
		} else {
			fmt.Printf("  %s✓%s %s\n", colorGreen, colorReset, c.name)
			if c.name == "DNS server (127.0.53.53)" {
				dnsDirectOK = true
			}
		}
	}

	// If DNS direct query works but systemd-resolved fails, give a hint.
	if dnsDirectOK {
		// Check if resolved was the one that failed
		if err := checkResolved(); err != nil {
			fmt.Println()
			fmt.Printf("  %sHint: DNS server is running but systemd-resolved cannot resolve%s\n", colorDim, colorReset)
			fmt.Printf("  %sdevproxy domains. Check /etc/systemd/resolved.conf.d/ config.%s\n", colorDim, colorReset)
		}
	}

	fmt.Println()
	if allPassed {
		fmt.Printf("  %s%sAll checks passed.%s\n", colorBold, colorGreen, colorReset)
	} else {
		fmt.Printf("  %sSome checks failed. See above for details.%s\n", colorRed, colorReset)
		os.Exit(1)
	}
	fmt.Println()
}

// getWSLIP returns the WSL2 eth0 IPv4 address.
func getWSLIP() (string, error) {
	iface, err := net.InterfaceByName("eth0")
	if err != nil {
		// Fallback: parse hostname -I output
		out, cmdErr := exec.Command("hostname", "-I").Output()
		if cmdErr != nil {
			return "", fmt.Errorf("cannot detect WSL2 IP: eth0 not found and hostname -I failed")
		}
		fields := strings.Fields(string(out))
		if len(fields) == 0 {
			return "", fmt.Errorf("hostname -I returned no addresses")
		}
		return fields[0], nil
	}

	addrs, err := iface.Addrs()
	if err != nil {
		return "", fmt.Errorf("cannot get eth0 addresses: %w", err)
	}
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.To4() != nil {
			return ipNet.IP.String(), nil
		}
	}
	return "", fmt.Errorf("no IPv4 address found on eth0")
}

func runWindowsSetup() {
	// Connect to daemon to get project list.
	client := unixClient(daemonSocketPath)
	resp, err := client.Get("http://devproxy/status")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: daemon not running? %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()

	var status struct {
		Projects []struct {
			Name  string              `json:"name"`
			IP    string              `json:"ip"`
			Ports []state.PortMapping `json:"ports"`
		} `json:"projects"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		fmt.Fprintf(os.Stderr, "error decoding status: %v\n", err)
		os.Exit(1)
	}

	if len(status.Projects) == 0 {
		fmt.Fprintln(os.Stderr, "No active projects. Start some containers first.")
		os.Exit(1)
	}

	// Detect WSL2 IP.
	wslIP, err := getWSLIP()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}

	// Convert to state.Project for GenerateSetupScript.
	projects := make([]*state.Project, len(status.Projects))
	for i, p := range status.Projects {
		projects[i] = &state.Project{
			Name:  p.Name,
			IP:    p.IP,
			Ports: p.Ports,
		}
	}

	script := windows.GenerateSetupScript(projects, wslIP)

	// Check for --execute flag.
	executeFlag := false
	for _, arg := range os.Args[2:] {
		if arg == "--execute" {
			executeFlag = true
		}
	}

	if executeFlag {
		// Write to temp file and print instructions.
		tmpDir := os.TempDir()
		tmpFile := filepath.Join(tmpDir, "devproxy-setup.ps1")
		if err := os.WriteFile(tmpFile, []byte(script), 0644); err != nil {
			fmt.Fprintf(os.Stderr, "error writing temp file: %v\n", err)
			os.Exit(1)
		}

		fmt.Printf("Script written to: %s\n", tmpFile)
		fmt.Println()
		fmt.Println("Run in an elevated PowerShell on Windows:")
		fmt.Printf("  powershell.exe -ExecutionPolicy Bypass -File %s\n", tmpFile)
	} else {
		fmt.Print(script)
	}
}

func runWindowsCleanup() {
	script := windows.GenerateCleanupScript()
	fmt.Print(script)
}
