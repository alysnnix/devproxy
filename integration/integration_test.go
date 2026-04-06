//go:build integration

package integration

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/image"
	"github.com/docker/docker/api/types/network"
	"github.com/docker/docker/client"
	mdns "github.com/miekg/dns"
	"github.com/docker/go-connections/nat"

	"github.com/alysnnix/devproxy/internal/dns"
	"github.com/alysnnix/devproxy/internal/forwarder"
	"github.com/alysnnix/devproxy/internal/ipman"
	"github.com/alysnnix/devproxy/internal/state"
	"github.com/alysnnix/devproxy/internal/watcher"
)

const (
	testImage           = "nginx:alpine"
	containerNamePrefix = "devproxy-test-"
	pollInterval        = 200 * time.Millisecond
	pollTimeout         = 15 * time.Second
)

// testDaemon wraps the real devproxy components with ephemeral ports and a
// temp data directory. It does NOT bind to port 53 or use a Unix socket.
type testDaemon struct {
	state      *state.State
	ipman      *ipman.IPManager
	dns        *dns.Server
	forwarders map[string][]*forwarder.Forwarder
	cancelFns  map[string]context.CancelFunc
	dataDir    string
	ctx        context.Context
	cancel     context.CancelFunc
	mu         sync.Mutex
}

func newTestDaemon(t *testing.T) *testDaemon {
	t.Helper()

	dataDir := t.TempDir()
	s := state.New(dataDir)
	im := ipman.New(s)

	// DNS on a random port to avoid needing port 53.
	dnsServer := dns.New("127.0.0.1:0")

	ctx, cancel := context.WithCancel(context.Background())

	td := &testDaemon{
		state:      s,
		ipman:      im,
		dns:        dnsServer,
		forwarders: make(map[string][]*forwarder.Forwarder),
		cancelFns:  make(map[string]context.CancelFunc),
		dataDir:    dataDir,
		ctx:        ctx,
		cancel:     cancel,
	}

	// Cleanup stale IPs from previous failed runs.
	im.CleanupLoopbackIPs()

	// Start the DNS server in the background.
	dnsReady := make(chan struct{})
	go func() {
		// ListenAndServe blocks; the server sets realAddr once listening.
		// We poll Addr() until it changes from the configured address.
		go func() {
			for {
				if dnsServer.Addr() != "127.0.0.1:0" {
					close(dnsReady)
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		if err := dnsServer.ListenAndServe(); err != nil {
			// Ignore errors after context is done (shutdown).
			select {
			case <-ctx.Done():
			default:
				t.Logf("DNS server error: %v", err)
			}
		}
	}()

	select {
	case <-dnsReady:
	case <-time.After(5 * time.Second):
		t.Fatal("DNS server did not start in time")
	}

	t.Logf("test DNS server listening on %s", dnsServer.Addr())

	t.Cleanup(func() {
		td.shutdown()
	})

	return td
}

// startWatcher connects to Docker and starts watching events. It also scans
// existing containers so tests that start containers before the watcher can
// still be detected.
func (td *testDaemon) startWatcher(t *testing.T, dockerClient *client.Client) {
	t.Helper()
	w := watcher.New(dockerClient, td)
	go w.Watch(td.ctx)
	if err := w.ScanExisting(td.ctx); err != nil {
		t.Fatalf("ScanExisting: %v", err)
	}
}

// OnContainerStart implements watcher.EventHandler.
func (td *testDaemon) OnContainerStart(ctx context.Context, info watcher.ContainerInfo) error {
	td.mu.Lock()
	defer td.mu.Unlock()

	project := info.Project

	existing := td.state.GetProject(project)
	var ip string
	if existing != nil {
		ip = existing.IP
	} else {
		var err error
		ip, err = td.ipman.Allocate(project)
		if err != nil {
			return err
		}
		if err := td.ipman.AddLoopbackIP(ip); err != nil {
			return err
		}
		td.dns.Register(project, ip)
	}

	var portMappings []state.PortMapping
	for cp, hp := range info.Ports {
		listenAddr := fmt.Sprintf("%s:%d", ip, cp)
		targetAddr := fmt.Sprintf("127.0.0.1:%d", hp)

		fwdCtx, fwdCancel := context.WithCancel(ctx)
		fwd := forwarder.New(listenAddr, targetAddr)
		go func() {
			if err := fwd.Start(fwdCtx); err != nil {
				slog.Error("forwarder error", "listen", listenAddr, "error", err)
			}
		}()

		td.forwarders[project] = append(td.forwarders[project], fwd)
		td.cancelFns[project+":"+listenAddr] = fwdCancel

		portMappings = append(portMappings, state.PortMapping{
			ContainerPort: cp,
			HostPort:      hp,
			Service:       info.Service,
		})
	}

	p := &state.Project{
		Name:  project,
		IP:    ip,
		Ports: portMappings,
	}
	td.state.AddProject(p)
	return nil
}

// OnContainerDie implements watcher.EventHandler.
func (td *testDaemon) OnContainerDie(ctx context.Context, info watcher.ContainerInfo) error {
	td.mu.Lock()
	defer td.mu.Unlock()

	project := info.Project

	for key, cancel := range td.cancelFns {
		if len(key) > len(project) && key[:len(project)+1] == project+":" {
			cancel()
			delete(td.cancelFns, key)
		}
	}
	delete(td.forwarders, project)

	p := td.state.GetProject(project)
	if p == nil {
		return nil
	}

	td.dns.Unregister(project)
	td.ipman.RemoveLoopbackIP(p.IP)
	td.state.RemoveProject(project)
	return nil
}

func (td *testDaemon) shutdown() {
	td.cancel()

	td.mu.Lock()
	defer td.mu.Unlock()

	for _, cancel := range td.cancelFns {
		cancel()
	}
	td.cancelFns = make(map[string]context.CancelFunc)
	td.forwarders = make(map[string][]*forwarder.Forwarder)

	for _, p := range td.state.ListProjects() {
		td.dns.Unregister(p.Name)
		td.ipman.RemoveLoopbackIP(p.IP)
	}
	td.state.ClearAll()
	td.dns.Shutdown()
}

// ---------------------------------------------------------------------------
// Docker helpers
// ---------------------------------------------------------------------------

func skipIfNotRoot(t *testing.T) {
	t.Helper()
	if os.Getuid() != 0 {
		t.Skip("requires root (CAP_NET_ADMIN for loopback IPs)")
	}
}

func newDockerClient(t *testing.T) *client.Client {
	t.Helper()
	c, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		t.Skipf("requires Docker: %v", err)
	}
	// Verify connectivity.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := c.Ping(ctx); err != nil {
		t.Skipf("requires Docker daemon: %v", err)
	}
	return c
}

func pullTestImage(t *testing.T, ctx context.Context, dockerClient *client.Client) {
	t.Helper()
	// Check if image already exists.
	_, _, err := dockerClient.ImageInspectWithRaw(ctx, testImage)
	if err == nil {
		return
	}
	t.Logf("pulling %s ...", testImage)
	reader, err := dockerClient.ImagePull(ctx, testImage, image.PullOptions{})
	if err != nil {
		t.Fatalf("image pull failed: %v", err)
	}
	defer reader.Close()
	io.Copy(io.Discard, reader) // wait for pull to complete
}

// createTestContainer creates a Docker container with compose labels and an
// exposed port. It registers a t.Cleanup to force-remove the container.
func createTestContainer(t *testing.T, ctx context.Context, dockerClient *client.Client, project, service string) string {
	t.Helper()

	name := containerNamePrefix + project + "-" + service

	// Remove any leftover container from a previous run.
	dockerClient.ContainerRemove(ctx, name, container.RemoveOptions{Force: true})

	resp, err := dockerClient.ContainerCreate(ctx,
		&container.Config{
			Image: testImage,
			Labels: map[string]string{
				"com.docker.compose.project": project,
				"com.docker.compose.service": service,
			},
			ExposedPorts: nat.PortSet{
				"80/tcp": struct{}{},
			},
		},
		&container.HostConfig{
			PortBindings: nat.PortMap{
				"80/tcp": []nat.PortBinding{
					{HostIP: "0.0.0.0", HostPort: "0"}, // random host port
				},
			},
		},
		&network.NetworkingConfig{},
		nil,
		name,
	)
	if err != nil {
		t.Fatalf("ContainerCreate: %v", err)
	}

	containerID := resp.ID

	t.Cleanup(func() {
		// Force remove regardless of state.
		rmCtx, rmCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer rmCancel()
		dockerClient.ContainerStop(rmCtx, containerID, container.StopOptions{})
		dockerClient.ContainerRemove(rmCtx, containerID, container.RemoveOptions{Force: true})
	})

	if err := dockerClient.ContainerStart(ctx, containerID, container.StartOptions{}); err != nil {
		t.Fatalf("ContainerStart: %v", err)
	}

	return containerID
}

// ---------------------------------------------------------------------------
// Polling helpers
// ---------------------------------------------------------------------------

func waitForProject(t *testing.T, s *state.State, project string) *state.Project {
	t.Helper()
	deadline := time.Now().Add(pollTimeout)
	for time.Now().Before(deadline) {
		if p := s.GetProject(project); p != nil {
			return p
		}
		time.Sleep(pollInterval)
	}
	t.Fatalf("project %q did not appear in state within %v", project, pollTimeout)
	return nil
}

func waitForProjectGone(t *testing.T, s *state.State, project string) {
	t.Helper()
	deadline := time.Now().Add(pollTimeout)
	for time.Now().Before(deadline) {
		if s.GetProject(project) == nil {
			return
		}
		time.Sleep(pollInterval)
	}
	t.Fatalf("project %q was not removed from state within %v", project, pollTimeout)
}

// ---------------------------------------------------------------------------
// DNS helper
// ---------------------------------------------------------------------------

func queryDNS(t *testing.T, dnsAddr, name string) (ip string, rcode int) {
	t.Helper()
	c := new(mdns.Client)
	c.Timeout = 2 * time.Second
	m := new(mdns.Msg)
	m.SetQuestion(mdns.Fqdn(name), mdns.TypeA)

	r, _, err := c.Exchange(m, dnsAddr)
	if err != nil {
		t.Fatalf("DNS query for %q to %s failed: %v", name, dnsAddr, err)
	}
	if len(r.Answer) > 0 {
		if a, ok := r.Answer[0].(*mdns.A); ok {
			return a.A.String(), r.Rcode
		}
	}
	return "", r.Rcode
}

// ---------------------------------------------------------------------------
// TCP helper
// ---------------------------------------------------------------------------

// dialTCP connects to addr and attempts a simple HTTP request to nginx.
// Returns true if the connection succeeds and nginx responds.
func dialTCP(addr string, timeout time.Duration) bool {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return false
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(timeout))

	// Send a minimal HTTP request.
	fmt.Fprintf(conn, "GET / HTTP/1.0\r\nHost: test\r\n\r\n")
	buf := make([]byte, 128)
	n, _ := conn.Read(buf)
	// nginx should respond with "HTTP/1.1 200" or similar.
	return n > 0 && string(buf[:4]) == "HTTP"
}

// waitForTCP polls the address until TCP connects or timeout.
func waitForTCP(t *testing.T, addr string) {
	t.Helper()
	deadline := time.Now().Add(pollTimeout)
	for time.Now().Before(deadline) {
		if dialTCP(addr, 1*time.Second) {
			return
		}
		time.Sleep(pollInterval)
	}
	t.Fatalf("TCP connection to %s did not succeed within %v", addr, pollTimeout)
}

// ---------------------------------------------------------------------------
// Tests
// ---------------------------------------------------------------------------

func TestFullLifecycle(t *testing.T) {
	skipIfNotRoot(t)
	dockerClient := newDockerClient(t)
	ctx := context.Background()
	pullTestImage(t, ctx, dockerClient)

	td := newTestDaemon(t)
	td.startWatcher(t, dockerClient)

	project := "testlifecycle"
	service := "web"

	// Start a container.
	createTestContainer(t, ctx, dockerClient, project, service)

	// Wait for daemon to detect it.
	p := waitForProject(t, td.state, project)
	t.Logf("project %q: IP=%s, ports=%v", p.Name, p.IP, p.Ports)

	// Verify IP is assigned and looks valid.
	if net.ParseIP(p.IP) == nil {
		t.Fatalf("invalid IP %q", p.IP)
	}
	if len(p.Ports) == 0 {
		t.Fatal("expected at least one port mapping")
	}

	// Verify DNS resolves.
	dnsAddr := td.dns.Addr()
	ip, rcode := queryDNS(t, dnsAddr, project+".localhost")
	if rcode != mdns.RcodeSuccess {
		t.Fatalf("DNS query returned rcode %d, expected success", rcode)
	}
	if ip != p.IP {
		t.Fatalf("DNS returned %s, expected %s", ip, p.IP)
	}

	// Verify TCP forwarding works: connect to the project IP on port 80.
	fwdAddr := fmt.Sprintf("%s:80", p.IP)
	waitForTCP(t, fwdAddr)

	// Stop the container.
	stopCtx, stopCancel := context.WithTimeout(ctx, 10*time.Second)
	defer stopCancel()
	if err := dockerClient.ContainerStop(stopCtx, containerNamePrefix+project+"-"+service, container.StopOptions{}); err != nil {
		t.Fatalf("ContainerStop: %v", err)
	}

	// Wait for cleanup.
	waitForProjectGone(t, td.state, project)

	// Verify DNS returns NXDOMAIN.
	_, rcode = queryDNS(t, dnsAddr, project+".localhost")
	if rcode != mdns.RcodeNameError {
		t.Fatalf("DNS after removal: rcode=%d, expected NXDOMAIN(%d)", rcode, mdns.RcodeNameError)
	}
}

func TestBurstContainers(t *testing.T) {
	skipIfNotRoot(t)
	dockerClient := newDockerClient(t)
	ctx := context.Background()
	pullTestImage(t, ctx, dockerClient)

	td := newTestDaemon(t)
	td.startWatcher(t, dockerClient)

	const count = 5
	projects := make([]string, count)
	for i := range projects {
		projects[i] = fmt.Sprintf("testburst%d", i)
	}

	// Start all containers concurrently.
	var wg sync.WaitGroup
	for _, proj := range projects {
		wg.Add(1)
		go func(p string) {
			defer wg.Done()
			createTestContainer(t, ctx, dockerClient, p, "web")
		}(proj)
	}
	wg.Wait()

	// Wait for all projects to appear.
	seenIPs := make(map[string]string) // ip -> project
	for _, proj := range projects {
		p := waitForProject(t, td.state, proj)
		t.Logf("burst project %q: IP=%s", p.Name, p.IP)

		if prev, dup := seenIPs[p.IP]; dup {
			t.Fatalf("IP collision: %s assigned to both %q and %q", p.IP, prev, p.Name)
		}
		seenIPs[p.IP] = p.Name
	}

	// Verify DNS for each.
	dnsAddr := td.dns.Addr()
	for _, proj := range projects {
		p := td.state.GetProject(proj)
		ip, rcode := queryDNS(t, dnsAddr, proj+".localhost")
		if rcode != mdns.RcodeSuccess {
			t.Errorf("DNS for %q: rcode=%d", proj, rcode)
		}
		if ip != p.IP {
			t.Errorf("DNS for %q: got %s, want %s", proj, ip, p.IP)
		}
	}
}

func TestRapidRestart(t *testing.T) {
	skipIfNotRoot(t)
	dockerClient := newDockerClient(t)
	ctx := context.Background()
	pullTestImage(t, ctx, dockerClient)

	td := newTestDaemon(t)
	td.startWatcher(t, dockerClient)

	project := "testrestart"
	service := "web"
	containerName := containerNamePrefix + project + "-" + service

	// Start container.
	containerID := createTestContainer(t, ctx, dockerClient, project, service)
	_ = containerID

	// Wait for it to appear.
	p := waitForProject(t, td.state, project)
	originalIP := p.IP
	t.Logf("original IP: %s", originalIP)

	// Stop the container.
	stopCtx, stopCancel := context.WithTimeout(ctx, 10*time.Second)
	defer stopCancel()
	if err := dockerClient.ContainerStop(stopCtx, containerName, container.StopOptions{}); err != nil {
		t.Fatalf("ContainerStop: %v", err)
	}

	// Wait for cleanup.
	waitForProjectGone(t, td.state, project)

	// Immediately create a new container with the same project/service.
	// The old container cleanup registered a t.Cleanup that will remove it.
	createTestContainer(t, ctx, dockerClient, project, service)

	// Wait for re-detection.
	p2 := waitForProject(t, td.state, project)
	t.Logf("restarted IP: %s", p2.IP)

	// Same project name should get the same deterministic IP.
	if p2.IP != originalIP {
		t.Fatalf("IP changed after restart: was %s, now %s", originalIP, p2.IP)
	}

	// Verify forwarding works (no EADDRINUSE).
	fwdAddr := fmt.Sprintf("%s:80", p2.IP)
	waitForTCP(t, fwdAddr)
}
