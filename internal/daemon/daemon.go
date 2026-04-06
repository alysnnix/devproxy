package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sort"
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

	// Create forwarders
	var portMappings []state.PortMapping
	for _, e := range entries {
		listenAddr := fmt.Sprintf("%s:%d", ip, e.containerPort)
		targetAddr := fmt.Sprintf("127.0.0.1:%d", e.hostPort)

		fwdCtx, fwdCancel := context.WithCancel(ctx)
		fwd := forwarder.New(listenAddr, targetAddr)
		go func() {
			if err := fwd.Start(fwdCtx); err != nil {
				slog.Error("forwarder error", "listen", listenAddr, "error", err)
			}
		}()

		d.forwarders[project] = append(d.forwarders[project], fwd)
		d.cancelFns[project+":"+listenAddr] = fwdCancel

		portMappings = append(portMappings, state.PortMapping{
			ContainerPort: e.containerPort,
			HostPort:      e.hostPort,
			Service:       e.service,
		})

		slog.Info("forwarding", "project", project, "listen", listenAddr, "target", targetAddr)
	}

	// Update state
	p := &state.Project{
		Name:  project,
		IP:    ip,
		Ports: portMappings,
	}
	d.state.AddProject(p)

	return nil
}

func (d *Daemon) OnContainerDie(ctx context.Context, info watcher.ContainerInfo) error {
	project := info.Project

	// Cancel all forwarders for this project
	for key, cancel := range d.cancelFns {
		if len(key) > len(project) && key[:len(project)+1] == project+":" {
			cancel()
			delete(d.cancelFns, key)
		}
	}
	delete(d.forwarders, project)

	p := d.state.GetProject(project)
	if p == nil {
		return nil
	}

	d.dns.Unregister(project)
	d.ipman.RemoveLoopbackIP(p.IP)
	d.state.RemoveProject(project)

	slog.Info("project removed", "project", project)
	return nil
}

func (d *Daemon) teardownAll() {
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
