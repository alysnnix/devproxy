package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"sync"
	"syscall"
	"time"

	"github.com/docker/docker/client"

	"github.com/alysnnix/devproxy/internal/api"
	"github.com/alysnnix/devproxy/internal/dns"
	"github.com/alysnnix/devproxy/internal/forwarder"
	"github.com/alysnnix/devproxy/internal/ipman"
	"github.com/alysnnix/devproxy/internal/state"
	"github.com/alysnnix/devproxy/internal/watcher"
)

type Daemon struct {
	mu         sync.Mutex
	state      *state.State
	ipman      *ipman.IPManager
	dns        *dns.Server
	api        *api.API
	forwarders map[string][]*forwarder.Forwarder
	cancelFns  map[string]context.CancelFunc
	dataDir    string
	socketPath string
}

func New(dataDir, socketPath string) *Daemon {
	s := state.New(dataDir)
	return &Daemon{
		state:      s,
		ipman:      ipman.New(s),
		dns:        dns.New("127.0.53.53:53"),
		forwarders: make(map[string][]*forwarder.Forwarder),
		cancelFns:  make(map[string]context.CancelFunc),
		dataDir:    dataDir,
		socketPath: socketPath,
	}
}

func (d *Daemon) Run() error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Handle signals
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)

	// Ensure runtime directory exists
	if err := os.MkdirAll(filepath.Dir(d.socketPath), 0755); err != nil {
		return fmt.Errorf("failed to create runtime directory: %w", err)
	}

	// Write PID file
	pidPath := filepath.Join(filepath.Dir(d.socketPath), "devproxy.pid")
	os.WriteFile(pidPath, []byte(fmt.Sprintf("%d", os.Getpid())), 0644)
	defer os.Remove(pidPath)

	// Cleanup stale state
	slog.Info("cleaning up stale state...")
	d.ipman.CleanupLoopbackIPs()

	// Load collisions
	d.state.LoadCollisions()

	// Start DNS
	d.ipman.AddLoopbackIP("127.0.53.53")
	go d.dns.ListenAndServe()
	slog.Info("DNS server started", "addr", "127.0.53.53:53")

	// Start API
	d.api = api.New(d.socketPath, d.state, d.dnsHealthCheck)
	go d.api.ListenAndServe()

	// Connect to Docker
	docker, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		return fmt.Errorf("failed to create Docker client: %w", err)
	}
	defer docker.Close()

	w := watcher.New(docker, d)

	// Start event listening (buffered)
	watchCtx, watchCancel := context.WithCancel(ctx)
	defer watchCancel()
	go w.Watch(watchCtx)

	// Scan existing containers
	slog.Info("scanning existing containers...")
	if err := w.ScanExisting(ctx); err != nil {
		slog.Error("failed to scan existing containers", "error", err)
	}

	slog.Info("devproxy daemon ready")

	// Wait for signals
	for {
		select {
		case sig := <-sigCh:
			switch sig {
			case syscall.SIGHUP:
				slog.Info("SIGHUP received, performing full re-scan...")
				d.teardownAll()
				w.ScanExisting(ctx)
			case syscall.SIGTERM, syscall.SIGINT:
				slog.Info("shutting down...")
				d.shutdown()
				return nil
			}
		case <-ctx.Done():
			return nil
		}
	}
}

func (d *Daemon) OnContainerStart(ctx context.Context, info watcher.ContainerInfo) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	project := info.Project

	// Allocate IP if not already assigned
	existing := d.state.GetProject(project)
	var ip string
	if existing != nil {
		ip = existing.IP
	} else {
		var err error
		ip, err = d.ipman.Allocate(project)
		if err != nil {
			return err
		}
		if err := d.ipman.AddLoopbackIP(ip); err != nil {
			return err
		}
		d.dns.Register(project, ip)
	}

	// Sort ports by service name for deterministic allocation
	type portEntry struct {
		service       string
		containerPort int
		hostPort      int
	}
	var entries []portEntry
	for cp, hp := range info.Ports {
		entries = append(entries, portEntry{info.Service, cp, hp})
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].service < entries[j].service
	})

	// Collect existing port mappings to avoid duplicate forwarders
	var existingPorts []state.PortMapping
	if existing != nil {
		existingPorts = existing.Ports
	}

	// Create forwarders only for NEW ports
	var newPortMappings []state.PortMapping
	for _, e := range entries {
		listenAddr := fmt.Sprintf("%s:%d", ip, e.containerPort)

		cancelKey := project + ":" + e.service + ":" + listenAddr

		// Skip if a forwarder for this listen address already exists
		if _, exists := d.cancelFns[cancelKey]; exists {
			slog.Debug("forwarder already active, skipping", "project", project, "listen", listenAddr)
			continue
		}

		newPortMappings = append(newPortMappings, state.PortMapping{
			ContainerPort: e.containerPort,
			HostPort:      e.hostPort,
			Service:       e.service,
		})

		// When host port == container port, Docker's 0.0.0.0 binding already
		// covers the project loopback IP. No forwarder needed — DNS alone is enough.
		if e.hostPort == e.containerPort {
			slog.Info("direct access via Docker binding (host==container port)",
				"project", project, "service", e.service, "port", e.containerPort)
			continue
		}

		targetAddr := fmt.Sprintf("127.0.0.1:%d", e.hostPort)

		fwdCtx, fwdCancel := context.WithCancel(ctx)
		fwd := forwarder.New(listenAddr, targetAddr)
		go func() {
			if err := fwd.Start(fwdCtx); err != nil {
				slog.Warn("forwarder bind failed", "listen", listenAddr, "error", err)
			}
		}()

		d.forwarders[project] = append(d.forwarders[project], fwd)
		d.cancelFns[cancelKey] = fwdCancel

		slog.Info("forwarding", "project", project, "listen", listenAddr, "target", targetAddr)
	}

	// Merge existing + new port mappings (deduplicated by listen addr)
	mergedPorts := existingPorts
	for _, np := range newPortMappings {
		duplicate := false
		for _, ep := range existingPorts {
			if ep.ContainerPort == np.ContainerPort {
				duplicate = true
				break
			}
		}
		if !duplicate {
			mergedPorts = append(mergedPorts, np)
		}
	}

	// Update state with merged ports
	p := &state.Project{
		Name:  project,
		IP:    ip,
		Ports: mergedPorts,
	}
	d.state.AddProject(p)

	return nil
}

func (d *Daemon) OnContainerDie(ctx context.Context, info watcher.ContainerInfo) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	project := info.Project
	service := info.Service

	// Cancel only forwarders belonging to this service
	prefix := project + ":" + service + ":"
	for key, cancel := range d.cancelFns {
		if len(key) >= len(prefix) && key[:len(prefix)] == prefix {
			cancel()
			delete(d.cancelFns, key)
		}
	}

	// Remove this service's ports from the project state
	p := d.state.GetProject(project)
	if p == nil {
		return nil
	}

	var remaining []state.PortMapping
	for _, pm := range p.Ports {
		if pm.Service != service {
			remaining = append(remaining, pm)
		}
	}

	if len(remaining) == 0 {
		// No more services in this project — full teardown
		delete(d.forwarders, project)
		d.dns.Unregister(project)
		d.ipman.RemoveLoopbackIP(p.IP)
		d.state.RemoveProject(project)
		slog.Info("project removed", "project", project)
	} else {
		// Update project with remaining ports
		p.Ports = remaining
		d.state.AddProject(p)
		slog.Info("service removed", "project", project, "service", service, "remaining", len(remaining))
	}

	return nil
}

func (d *Daemon) teardownAll() {
	d.mu.Lock()
	defer d.mu.Unlock()

	for _, cancel := range d.cancelFns {
		cancel()
	}
	d.cancelFns = make(map[string]context.CancelFunc)
	d.forwarders = make(map[string][]*forwarder.Forwarder)

	for _, p := range d.state.ListProjects() {
		d.dns.Unregister(p.Name)
		d.ipman.RemoveLoopbackIP(p.IP)
	}
	d.state.ClearAll()
}

func (d *Daemon) shutdown() {
	done := make(chan struct{})
	go func() {
		d.teardownAll()
		d.dns.Shutdown()
		d.api.Shutdown()
		d.ipman.RemoveLoopbackIP("127.0.53.53")
		close(done)
	}()

	select {
	case <-done:
		slog.Info("clean shutdown complete")
	case <-time.After(5 * time.Second):
		slog.Warn("shutdown timeout, force exiting")
	}
}

func (d *Daemon) dnsHealthCheck() bool {
	return d.dns != nil
}
