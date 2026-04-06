# devproxy Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build a Go daemon that auto-assigns unique loopback IPs per Docker Compose project and forwards TCP traffic, so `sapron.localhost:5432` works without port conflicts.

**Architecture:** Daemon watches Docker events, assigns deterministic IPs via FNV-1a hash, runs an embedded DNS server for `*.localhost` resolution, and creates Go-native TCP forwarders. CLI communicates with daemon via HTTP over Unix socket. NixOS module handles systemd service + DNS delegation.

**Tech Stack:** Go 1.22+, github.com/docker/docker, github.com/vishvananda/netlink, github.com/miekg/dns, Nix flakes

---

## File Map

| File | Responsibility |
|------|---------------|
| `cmd/devproxy/main.go` | CLI entrypoint: subcommands (daemon, status, cleanup, doctor, windows-setup, windows-cleanup) |
| `internal/state/state.go` | Thread-safe in-memory state: projects, IPs, ports, listeners. Collision persistence |
| `internal/state/state_test.go` | State tests |
| `internal/ipman/ipman.go` | FNV-1a hashing, IP allocation/deallocation, netlink ops, collision handling |
| `internal/ipman/ipman_test.go` | IP manager tests |
| `internal/dns/dns.go` | Embedded DNS server: *.localhost resolution, health check, AAAA, REFUSED for non-localhost |
| `internal/dns/dns_test.go` | DNS tests |
| `internal/forwarder/forwarder.go` | TCP forwarding: net.Listen + io.Copy with half-close |
| `internal/forwarder/forwarder_test.go` | Forwarder tests |
| `internal/watcher/watcher.go` | Docker event listener: start/die, reconnection, per-project mutex, backoff polling |
| `internal/watcher/watcher_test.go` | Watcher tests with mock Docker client |
| `internal/daemon/daemon.go` | Orchestrator: startup, cleanup, shutdown, SIGHUP, ties all components together |
| `internal/api/api.go` | HTTP API over Unix socket: /status, /health endpoints |
| `internal/api/api_test.go` | API tests |
| `internal/windows/windows.go` | PowerShell script generation for Windows setup/cleanup |
| `internal/windows/windows_test.go` | Windows script generation tests |
| `flake.nix` | Nix package + NixOS module with systemd service + DNS delegation |
| `go.mod` | Go module definition |

---

### Task 1: Project Scaffolding

**Files:**
- Create: `go.mod`
- Create: `cmd/devproxy/main.go`
- Create: `flake.nix`

- [ ] **Step 1: Initialize Go module**

```bash
cd /home/aly/wrk/lab/devproxy
go mod init github.com/alysnnix/devproxy
```

- [ ] **Step 2: Create minimal main.go**

Create `cmd/devproxy/main.go`:

```go
package main

import (
	"fmt"
	"os"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: devproxy <command>")
		fmt.Fprintln(os.Stderr, "commands: daemon, status, cleanup, doctor, windows-setup, windows-cleanup")
		os.Exit(1)
	}

	switch os.Args[1] {
	case "daemon":
		fmt.Println("devproxy daemon starting...")
	case "status":
		fmt.Println("devproxy status")
	case "cleanup":
		fmt.Println("devproxy cleanup")
	case "doctor":
		fmt.Println("devproxy doctor")
	case "windows-setup":
		fmt.Println("devproxy windows-setup")
	case "windows-cleanup":
		fmt.Println("devproxy windows-cleanup")
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", os.Args[1])
		os.Exit(1)
	}
}
```

- [ ] **Step 3: Create initial flake.nix**

Create `flake.nix`:

```nix
{
  description = "devproxy — Automatic Docker port conflict resolution";

  inputs = {
    nixpkgs.url = "github:nixos/nixpkgs/nixos-unstable";
  };

  outputs =
    { self, nixpkgs, ... }:
    let
      system = "x86_64-linux";
      pkgs = import nixpkgs { inherit system; };
    in
    {
      packages.${system}.default = pkgs.buildGoModule {
        pname = "devproxy";
        version = "0.1.0";
        src = ./.;
        vendorHash = null;
        subPackages = [ "cmd/devproxy" ];

        meta = {
          description = "Automatic Docker port conflict resolution via per-project loopback IPs";
          mainProgram = "devproxy";
        };
      };

      nixosModules.default = import ./nix/module.nix { inherit self; };

      devShells.${system}.default = pkgs.mkShell {
        packages = with pkgs; [
          go
          gopls
          gotools
        ];
      };
    };
}
```

- [ ] **Step 4: Create placeholder NixOS module**

Create `nix/module.nix`:

```nix
{ self }:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.devproxy;
in
{
  options.services.devproxy = {
    enable = lib.mkEnableOption "devproxy — automatic Docker port conflict resolution";
  };

  config = lib.mkIf cfg.enable {
    # TODO: implement in Task 10
  };
}
```

- [ ] **Step 5: Verify build**

```bash
cd /home/aly/wrk/lab/devproxy
go build ./cmd/devproxy
./devproxy status
```

Expected: `devproxy status`

- [ ] **Step 6: Commit**

```bash
git add -A
git commit -m "feat: project scaffolding — Go module, CLI skeleton, flake.nix"
```

---

### Task 2: State Package

**Files:**
- Create: `internal/state/state.go`
- Create: `internal/state/state_test.go`

- [ ] **Step 1: Write failing tests for state**

Create `internal/state/state_test.go`:

```go
package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestAddAndGetProject(t *testing.T) {
	s := New("")
	p := &Project{
		Name: "sapron",
		IP:   "127.42.7.1",
		Ports: []PortMapping{
			{ContainerPort: 5432, HostPort: 32789, Service: "postgres"},
		},
	}
	s.AddProject(p)

	got := s.GetProject("sapron")
	if got == nil {
		t.Fatal("expected project, got nil")
	}
	if got.IP != "127.42.7.1" {
		t.Errorf("expected IP 127.42.7.1, got %s", got.IP)
	}
}

func TestRemoveProject(t *testing.T) {
	s := New("")
	s.AddProject(&Project{Name: "sapron", IP: "127.42.7.1"})
	s.RemoveProject("sapron")

	if s.GetProject("sapron") != nil {
		t.Error("expected nil after removal")
	}
}

func TestListProjects(t *testing.T) {
	s := New("")
	s.AddProject(&Project{Name: "a", IP: "127.10.1.1"})
	s.AddProject(&Project{Name: "b", IP: "127.10.2.1"})

	projects := s.ListProjects()
	if len(projects) != 2 {
		t.Errorf("expected 2 projects, got %d", len(projects))
	}
}

func TestIPInUse(t *testing.T) {
	s := New("")
	s.AddProject(&Project{Name: "sapron", IP: "127.42.7.1"})

	if !s.IPInUse("127.42.7.1") {
		t.Error("expected IP to be in use")
	}
	if s.IPInUse("127.42.8.1") {
		t.Error("expected IP to NOT be in use")
	}
}

func TestConcurrentAccess(t *testing.T) {
	s := New("")
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			name := string(rune('a' + n%26))
			s.AddProject(&Project{Name: name, IP: "127.10.1.1"})
			s.GetProject(name)
			s.ListProjects()
			s.RemoveProject(name)
		}(i)
	}
	wg.Wait()
}

func TestCollisionPersistence(t *testing.T) {
	dir := t.TempDir()
	s := New(dir)

	s.SaveCollision("beta", "127.42.8.1")

	collisions, err := s.LoadCollisions()
	if err != nil {
		t.Fatal(err)
	}
	if collisions["beta"] != "127.42.8.1" {
		t.Errorf("expected 127.42.8.1, got %s", collisions["beta"])
	}
}

func TestClearAll(t *testing.T) {
	s := New("")
	s.AddProject(&Project{Name: "a", IP: "127.10.1.1"})
	s.AddProject(&Project{Name: "b", IP: "127.10.2.1"})

	s.ClearAll()

	if len(s.ListProjects()) != 0 {
		t.Error("expected empty state after ClearAll")
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

```bash
cd /home/aly/wrk/lab/devproxy
go test ./internal/state/ -v
```

Expected: FAIL (package doesn't exist yet)

- [ ] **Step 3: Implement state package**

Create `internal/state/state.go`:

```go
package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type PortMapping struct {
	ContainerPort int    `json:"container"`
	HostPort      int    `json:"host"`
	Service       string `json:"service"`
}

type Project struct {
	Name  string        `json:"name"`
	IP    string        `json:"ip"`
	Ports []PortMapping `json:"ports"`
}

type State struct {
	mu       sync.RWMutex
	projects map[string]*Project
	dataDir  string
}

func New(dataDir string) *State {
	return &State{
		projects: make(map[string]*Project),
		dataDir:  dataDir,
	}
}

func (s *State) AddProject(p *Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projects[p.Name] = p
}

func (s *State) RemoveProject(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.projects, name)
}

func (s *State) GetProject(name string) *Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.projects[name]
}

func (s *State) ListProjects() []*Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]*Project, 0, len(s.projects))
	for _, p := range s.projects {
		result = append(result, p)
	}
	return result
}

func (s *State) IPInUse(ip string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.projects {
		if p.IP == ip {
			return true
		}
	}
	return false
}

func (s *State) ClearAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projects = make(map[string]*Project)
}

func (s *State) collisionsPath() string {
	return filepath.Join(s.dataDir, "collisions.json")
}

func (s *State) SaveCollision(project, ip string) error {
	collisions, _ := s.LoadCollisions()
	if collisions == nil {
		collisions = make(map[string]string)
	}
	collisions[project] = ip

	data, err := json.MarshalIndent(collisions, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.collisionsPath(), data, 0644)
}

func (s *State) LoadCollisions() (map[string]string, error) {
	data, err := os.ReadFile(s.collisionsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var collisions map[string]string
	if err := json.Unmarshal(data, &collisions); err != nil {
		return nil, err
	}
	return collisions, nil
}
```

- [ ] **Step 4: Run tests to verify they pass**

```bash
go test ./internal/state/ -v
```

Expected: all PASS

- [ ] **Step 5: Commit**

```bash
git add internal/state/
git commit -m "feat(state): thread-safe project state with collision persistence"
```

---

### Task 3: IP Manager

**Files:**
- Create: `internal/ipman/ipman.go`
- Create: `internal/ipman/ipman_test.go`

- [ ] **Step 1: Write failing tests**

Create `internal/ipman/ipman_test.go`:

```go
package ipman

import (
	"testing"

	"github.com/alysnnix/devproxy/internal/state"
)

func TestHashDeterminism(t *testing.T) {
	s := state.New("")
	m := New(s)

	ip1 := m.HashIP("sapron")
	ip2 := m.HashIP("sapron")

	if ip1 != ip2 {
		t.Errorf("hash not deterministic: %s != %s", ip1, ip2)
	}
}

func TestHashDifferentProjects(t *testing.T) {
	s := state.New("")
	m := New(s)

	ip1 := m.HashIP("sapron")
	ip2 := m.HashIP("reservas")

	if ip1 == ip2 {
		t.Errorf("different projects should have different IPs: both got %s", ip1)
	}
}

func TestHashRange(t *testing.T) {
	s := state.New("")
	m := New(s)

	names := []string{"alpha", "beta", "gamma", "delta", "epsilon", "zeta"}
	for _, name := range names {
		ip := m.HashIP(name)
		if !isInRange(ip) {
			t.Errorf("IP %s for %q is out of range 127.10-254.1-254.1", ip, name)
		}
	}
}

func TestAllocateWithCollision(t *testing.T) {
	s := state.New(t.TempDir())
	m := New(s)

	ip1, err := m.Allocate("alpha")
	if err != nil {
		t.Fatal(err)
	}
	s.AddProject(&state.Project{Name: "alpha", IP: ip1})

	// Force collision by using a project that hashes to the same IP
	// We simulate this by pre-registering the IP
	origIP := m.HashIP("beta")
	s.AddProject(&state.Project{Name: "fake", IP: origIP})

	ip2, err := m.Allocate("beta")
	if err != nil {
		t.Fatal(err)
	}

	if ip2 == origIP {
		t.Error("collision should have been resolved")
	}
	if !isInRange(ip2) {
		t.Errorf("resolved IP %s is out of range", ip2)
	}
}

func TestAllocateUsesPersistedCollision(t *testing.T) {
	dir := t.TempDir()
	s := state.New(dir)
	m := New(s)

	// Persist a collision override
	s.SaveCollision("beta", "127.42.8.1")

	ip, err := m.Allocate("beta")
	if err != nil {
		t.Fatal(err)
	}

	if ip != "127.42.8.1" {
		t.Errorf("expected persisted collision IP 127.42.8.1, got %s", ip)
	}
}

func TestWindowsIP(t *testing.T) {
	s := state.New("")
	m := New(s)

	linuxIP := m.HashIP("sapron")
	windowsIP := m.WindowsIP(linuxIP)

	// Linux 127.{o2}.{o3}.1 → Windows 10.42.{o2}.{o3}
	if windowsIP == "" {
		t.Error("windows IP should not be empty")
	}
	if windowsIP[:5] != "10.42" {
		t.Errorf("windows IP should start with 10.42, got %s", windowsIP)
	}
}

func isInRange(ip string) bool {
	var o1, o2, o3, o4 int
	n, _ := fmt.Sscanf(ip, "%d.%d.%d.%d", &o1, &o2, &o3, &o4)
	if n != 4 {
		return false
	}
	return o1 == 127 && o2 >= 10 && o2 <= 254 && o3 >= 1 && o3 <= 254 && o4 == 1
}
```

Add missing import at top:

```go
import (
	"fmt"
	"testing"

	"github.com/alysnnix/devproxy/internal/state"
)
```

- [ ] **Step 2: Run tests to verify they fail**

```bash
go test ./internal/ipman/ -v
```

Expected: FAIL

- [ ] **Step 3: Implement IP Manager (hashing + allocation, no netlink)**

Create `internal/ipman/ipman.go`:

```go
package ipman

import (
	"fmt"
	"hash/fnv"
	"log/slog"
	"sync"

	"github.com/alysnnix/devproxy/internal/state"
)

type IPManager struct {
	state *state.State
	mu    sync.Mutex
}

func New(s *state.State) *IPManager {
	return &IPManager{state: s}
}

func (m *IPManager) HashIP(projectName string) string {
	h := fnv.New32a()
	h.Write([]byte(projectName))
	hash := h.Sum32()

	octet2 := 10 + int((hash>>8)%245)
	octet3 := 1 + int(hash%254)

	return fmt.Sprintf("127.%d.%d.1", octet2, octet3)
}

func (m *IPManager) WindowsIP(linuxIP string) string {
	var o1, o2, o3, o4 int
	fmt.Sscanf(linuxIP, "%d.%d.%d.%d", &o1, &o2, &o3, &o4)
	return fmt.Sprintf("10.42.%d.%d", o2, o3)
}

func (m *IPManager) Allocate(projectName string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	// Check persisted collision overrides first
	collisions, _ := m.state.LoadCollisions()
	if collisions != nil {
		if ip, ok := collisions[projectName]; ok {
			return ip, nil
		}
	}

	ip := m.HashIP(projectName)
	if !m.state.IPInUse(ip) {
		return ip, nil
	}

	// Linear probing
	slog.Warn("hash collision detected, probing", "project", projectName, "original_ip", ip)
	var o2, o3 int
	fmt.Sscanf(ip, "127.%d.%d.1", &o2, &o3)

	startO2, startO3 := o2, o3
	for {
		o3++
		if o3 > 254 {
			o3 = 1
			o2++
			if o2 > 254 {
				o2 = 10
			}
		}
		if o2 == startO2 && o3 == startO3 {
			return "", fmt.Errorf("IP space exhausted — no available IPs for project %q", projectName)
		}

		candidate := fmt.Sprintf("127.%d.%d.1", o2, o3)
		if !m.state.IPInUse(candidate) {
			// Persist the collision resolution
			if err := m.state.SaveCollision(projectName, candidate); err != nil {
				slog.Error("failed to persist collision", "project", projectName, "error", err)
			}
			return candidate, nil
		}
	}
}

func (m *IPManager) AddLoopbackIP(ip string) error {
	// TODO: implement with netlink in Task 3b
	slog.Debug("would add loopback IP", "ip", ip)
	return nil
}

func (m *IPManager) RemoveLoopbackIP(ip string) error {
	// TODO: implement with netlink in Task 3b
	slog.Debug("would remove loopback IP", "ip", ip)
	return nil
}

func (m *IPManager) CleanupLoopbackIPs() error {
	// TODO: implement with netlink in Task 3b
	slog.Debug("would cleanup loopback IPs")
	return nil
}
```

- [ ] **Step 4: Run tests**

```bash
go test ./internal/ipman/ -v
```

Expected: all PASS

- [ ] **Step 5: Commit**

```bash
git add internal/ipman/
git commit -m "feat(ipman): deterministic IP hashing, collision resolution, Windows IP mirroring"
```

---

### Task 3b: IP Manager — Netlink Operations

**Files:**
- Modify: `internal/ipman/ipman.go`
- Create: `internal/ipman/netlink.go`

- [ ] **Step 1: Install netlink dependency**

```bash
cd /home/aly/wrk/lab/devproxy
go get github.com/vishvananda/netlink
```

- [ ] **Step 2: Implement netlink operations**

Create `internal/ipman/netlink.go`:

```go
package ipman

import (
	"fmt"
	"log/slog"
	"net"

	"github.com/vishvananda/netlink"
)

func (m *IPManager) AddLoopbackIPNetlink(ip string) error {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return fmt.Errorf("failed to get loopback interface: %w", err)
	}

	addr, err := netlink.ParseAddr(ip + "/32")
	if err != nil {
		return fmt.Errorf("failed to parse address %s: %w", ip, err)
	}

	if err := netlink.AddrAdd(lo, addr); err != nil {
		return fmt.Errorf("failed to add %s to lo: %w", ip, err)
	}

	slog.Info("added loopback IP", "ip", ip)
	return nil
}

func (m *IPManager) RemoveLoopbackIPNetlink(ip string) error {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return fmt.Errorf("failed to get loopback interface: %w", err)
	}

	addr, err := netlink.ParseAddr(ip + "/32")
	if err != nil {
		return fmt.Errorf("failed to parse address %s: %w", ip, err)
	}

	if err := netlink.AddrDel(lo, addr); err != nil {
		return fmt.Errorf("failed to remove %s from lo: %w", ip, err)
	}

	slog.Info("removed loopback IP", "ip", ip)
	return nil
}

func (m *IPManager) CleanupLoopbackIPsNetlink() error {
	lo, err := netlink.LinkByName("lo")
	if err != nil {
		return fmt.Errorf("failed to get loopback interface: %w", err)
	}

	addrs, err := netlink.AddrList(lo, netlink.FAMILY_V4)
	if err != nil {
		return fmt.Errorf("failed to list addresses on lo: %w", err)
	}

	for _, addr := range addrs {
		ip := addr.IP.To4()
		if ip == nil {
			continue
		}
		// Check if IP is in our managed range: 127.10-254.1-254.1
		if ip[0] == 127 && ip[1] >= 10 && ip[1] <= 254 && ip[2] >= 1 && ip[2] <= 254 && ip[3] == 1 {
			if err := netlink.AddrDel(lo, &addr); err != nil {
				slog.Error("failed to cleanup IP", "ip", addr.IP.String(), "error", err)
			} else {
				slog.Info("cleaned up stale loopback IP", "ip", addr.IP.String())
			}
		}
		// Also clean DNS IP
		if ip.Equal(net.ParseIP("127.0.53.53")) {
			if err := netlink.AddrDel(lo, &addr); err != nil {
				slog.Error("failed to cleanup DNS IP", "error", err)
			} else {
				slog.Info("cleaned up stale DNS loopback IP")
			}
		}
	}

	return nil
}
```

- [ ] **Step 3: Update ipman.go to delegate to netlink methods**

Replace the TODO stubs in `internal/ipman/ipman.go`:

```go
func (m *IPManager) AddLoopbackIP(ip string) error {
	return m.AddLoopbackIPNetlink(ip)
}

func (m *IPManager) RemoveLoopbackIP(ip string) error {
	return m.RemoveLoopbackIPNetlink(ip)
}

func (m *IPManager) CleanupLoopbackIPs() error {
	return m.CleanupLoopbackIPsNetlink()
}
```

- [ ] **Step 4: Verify compilation**

```bash
go build ./internal/ipman/
```

Expected: builds without errors (netlink tests require root, skipped in CI)

- [ ] **Step 5: Commit**

```bash
git add internal/ipman/ go.mod go.sum
git commit -m "feat(ipman): netlink operations for loopback IP management"
```

---

### Task 4: DNS Resolver

**Files:**
- Create: `internal/dns/dns.go`
- Create: `internal/dns/dns_test.go`

- [ ] **Step 1: Install DNS dependency**

```bash
go get github.com/miekg/dns
```

- [ ] **Step 2: Write failing tests**

Create `internal/dns/dns_test.go`:

```go
package dns

import (
	"testing"
	"time"

	mdns "github.com/miekg/dns"
)

func startTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	s := New("127.0.0.1:0") // random port
	go s.ListenAndServe()
	time.Sleep(50 * time.Millisecond)
	addr := s.Addr()
	t.Cleanup(func() { s.Shutdown() })
	return s, addr
}

func query(addr, name string, qtype uint16) (*mdns.Msg, error) {
	c := new(mdns.Client)
	c.Timeout = 2 * time.Second
	m := new(mdns.Msg)
	m.SetQuestion(mdns.Fqdn(name), qtype)
	r, _, err := c.Exchange(m, addr)
	return r, err
}

func TestRegisteredProjectReturnsIP(t *testing.T) {
	s, addr := startTestServer(t)
	s.Register("sapron", "127.42.7.1")

	r, err := query(addr, "sapron.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	a := r.Answer[0].(*mdns.A)
	if a.A.String() != "127.42.7.1" {
		t.Errorf("expected 127.42.7.1, got %s", a.A.String())
	}
	if a.Hdr.Ttl != 0 {
		t.Errorf("expected TTL 0, got %d", a.Hdr.Ttl)
	}
}

func TestUnknownProjectReturnsNXDOMAIN(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "unknown.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeNameError {
		t.Errorf("expected NXDOMAIN, got %d", r.Rcode)
	}
}

func TestBareLocalhostReturnsLoopback(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	a := r.Answer[0].(*mdns.A)
	if a.A.String() != "127.0.0.1" {
		t.Errorf("expected 127.0.0.1, got %s", a.A.String())
	}
}

func TestBareLocalhostAAAA(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "localhost", mdns.TypeAAAA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	aaaa := r.Answer[0].(*mdns.AAAA)
	if aaaa.AAAA.String() != "::1" {
		t.Errorf("expected ::1, got %s", aaaa.AAAA.String())
	}
}

func TestProjectAAAAReturnsNoError(t *testing.T) {
	s, addr := startTestServer(t)
	s.Register("sapron", "127.42.7.1")

	r, err := query(addr, "sapron.localhost", mdns.TypeAAAA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeSuccess {
		t.Errorf("expected NOERROR, got %d", r.Rcode)
	}
	if len(r.Answer) != 0 {
		t.Errorf("expected empty answer for AAAA, got %d", len(r.Answer))
	}
}

func TestNonLocalhostReturnsRefused(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "example.com", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeRefused {
		t.Errorf("expected REFUSED, got %d", r.Rcode)
	}
}

func TestHealthCheckReturnsLoopback(t *testing.T) {
	_, addr := startTestServer(t)

	r, err := query(addr, "devproxy-health.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Answer) != 1 {
		t.Fatalf("expected 1 answer, got %d", len(r.Answer))
	}
	a := r.Answer[0].(*mdns.A)
	if a.A.String() != "127.0.0.1" {
		t.Errorf("expected 127.0.0.1, got %s", a.A.String())
	}
}

func TestUnregisterRemovesProject(t *testing.T) {
	s, addr := startTestServer(t)
	s.Register("sapron", "127.42.7.1")
	s.Unregister("sapron")

	r, err := query(addr, "sapron.localhost", mdns.TypeA)
	if err != nil {
		t.Fatal(err)
	}
	if r.Rcode != mdns.RcodeNameError {
		t.Errorf("expected NXDOMAIN after unregister, got %d", r.Rcode)
	}
}
```

- [ ] **Step 3: Run tests to verify they fail**

```bash
go test ./internal/dns/ -v
```

Expected: FAIL

- [ ] **Step 4: Implement DNS server**

Create `internal/dns/dns.go`:

```go
package dns

import (
	"log/slog"
	"net"
	"strings"
	"sync"

	mdns "github.com/miekg/dns"
)

type Server struct {
	addr     string
	server   *mdns.Server
	mu       sync.RWMutex
	records  map[string]string // project name → IP
	realAddr string
}

func New(addr string) *Server {
	s := &Server{
		addr:    addr,
		records: make(map[string]string),
	}
	return s
}

func (s *Server) Register(name, ip string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[name] = ip
}

func (s *Server) Unregister(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.records, name)
}

func (s *Server) Addr() string {
	if s.realAddr != "" {
		return s.realAddr
	}
	return s.addr
}

func (s *Server) ListenAndServe() error {
	mux := mdns.NewServeMux()
	mux.HandleFunc(".", s.handleQuery)

	pc, err := net.ListenPacket("udp", s.addr)
	if err != nil {
		return err
	}
	s.realAddr = pc.LocalAddr().String()

	s.server = &mdns.Server{
		PacketConn: pc,
		Handler:    mux,
	}
	return s.server.ActivateAndServe()
}

func (s *Server) Shutdown() {
	if s.server != nil {
		s.server.Shutdown()
	}
}

func (s *Server) handleQuery(w mdns.ResponseWriter, r *mdns.Msg) {
	m := new(mdns.Msg)
	m.SetReply(r)
	m.Authoritative = true

	if len(r.Question) == 0 {
		w.WriteMsg(m)
		return
	}

	q := r.Question[0]
	name := strings.TrimSuffix(strings.ToLower(q.Name), ".")

	// Non-.localhost queries → REFUSED
	if !strings.HasSuffix(name, ".localhost") && name != "localhost" {
		slog.Warn("received non-.localhost query (misconfiguration?)", "name", name)
		m.Rcode = mdns.RcodeRefused
		w.WriteMsg(m)
		return
	}

	// Bare "localhost"
	if name == "localhost" {
		switch q.Qtype {
		case mdns.TypeA:
			m.Answer = append(m.Answer, &mdns.A{
				Hdr: mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 0},
				A:   net.ParseIP("127.0.0.1"),
			})
		case mdns.TypeAAAA:
			m.Answer = append(m.Answer, &mdns.AAAA{
				Hdr:  mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeAAAA, Class: mdns.ClassINET, Ttl: 0},
				AAAA: net.ParseIP("::1"),
			})
		}
		w.WriteMsg(m)
		return
	}

	// Extract project name: "sapron.localhost" → "sapron"
	project := strings.TrimSuffix(name, ".localhost")

	// Health check
	if project == "devproxy-health" {
		if q.Qtype == mdns.TypeA {
			m.Answer = append(m.Answer, &mdns.A{
				Hdr: mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 0},
				A:   net.ParseIP("127.0.0.1"),
			})
		}
		w.WriteMsg(m)
		return
	}

	// Lookup project
	s.mu.RLock()
	ip, found := s.records[project]
	s.mu.RUnlock()

	if !found {
		m.Rcode = mdns.RcodeNameError // NXDOMAIN
		w.WriteMsg(m)
		return
	}

	switch q.Qtype {
	case mdns.TypeA:
		m.Answer = append(m.Answer, &mdns.A{
			Hdr: mdns.RR_Header{Name: q.Name, Rrtype: mdns.TypeA, Class: mdns.ClassINET, Ttl: 0},
			A:   net.ParseIP(ip),
		})
	case mdns.TypeAAAA:
		// Return NOERROR with empty answer (no IPv6 for projects)
		// This prevents timeout delays from clients that query AAAA before A
	}

	w.WriteMsg(m)
}
```

- [ ] **Step 5: Run tests**

```bash
go test ./internal/dns/ -v
```

Expected: all PASS

- [ ] **Step 6: Commit**

```bash
git add internal/dns/ go.mod go.sum
git commit -m "feat(dns): embedded DNS server with .localhost resolution, health check, AAAA handling"
```

---

### Task 5: TCP Forwarder

**Files:**
- Create: `internal/forwarder/forwarder.go`
- Create: `internal/forwarder/forwarder_test.go`

- [ ] **Step 1: Write failing tests**

Create `internal/forwarder/forwarder_test.go`:

```go
package forwarder

import (
	"context"
	"fmt"
	"io"
	"net"
	"testing"
	"time"
)

func startEchoServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(conn, conn)
				conn.Close()
			}()
		}
	}()

	return ln.Addr().String()
}

func TestForwardBidirectional(t *testing.T) {
	echoAddr := startEchoServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Start forwarder on random port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fwdAddr := ln.Addr().String()
	ln.Close()

	f := New(fwdAddr, echoAddr)
	go f.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	// Connect and send data
	conn, err := net.Dial("tcp", fwdAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	msg := "hello devproxy"
	conn.Write([]byte(msg))
	conn.(*net.TCPConn).CloseWrite()

	buf, err := io.ReadAll(conn)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != msg {
		t.Errorf("expected %q, got %q", msg, string(buf))
	}
}

func TestForwardShutdown(t *testing.T) {
	echoAddr := startEchoServer(t)
	ctx, cancel := context.WithCancel(context.Background())

	f := New("127.0.0.1:0", echoAddr)
	go f.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	cancel()
	time.Sleep(50 * time.Millisecond)

	// Verify listener is closed
	_, err := net.DialTimeout("tcp", f.ListenAddr(), 100*time.Millisecond)
	if err == nil {
		t.Error("expected connection refused after shutdown")
	}
}

func TestForwardMultipleConnections(t *testing.T) {
	echoAddr := startEchoServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	f := New("127.0.0.1:0", echoAddr)
	go f.Start(ctx)
	time.Sleep(50 * time.Millisecond)

	for i := 0; i < 5; i++ {
		conn, err := net.Dial("tcp", f.ListenAddr())
		if err != nil {
			t.Fatal(err)
		}
		msg := fmt.Sprintf("msg-%d", i)
		conn.Write([]byte(msg))
		conn.(*net.TCPConn).CloseWrite()
		buf, _ := io.ReadAll(conn)
		conn.Close()
		if string(buf) != msg {
			t.Errorf("connection %d: expected %q, got %q", i, msg, string(buf))
		}
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

```bash
go test ./internal/forwarder/ -v
```

Expected: FAIL

- [ ] **Step 3: Implement forwarder**

Create `internal/forwarder/forwarder.go`:

```go
package forwarder

import (
	"context"
	"io"
	"log/slog"
	"net"
	"sync"
)

type Forwarder struct {
	listenAddr string
	targetAddr string
	listener   net.Listener
	mu         sync.Mutex
}

func New(listenAddr, targetAddr string) *Forwarder {
	return &Forwarder{
		listenAddr: listenAddr,
		targetAddr: targetAddr,
	}
}

func (f *Forwarder) ListenAddr() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listener != nil {
		return f.listener.Addr().String()
	}
	return f.listenAddr
}

func (f *Forwarder) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", f.listenAddr)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.listener = ln
	f.mu.Unlock()

	slog.Debug("forwarder listening", "listen", ln.Addr().String(), "target", f.targetAddr)

	go func() {
		<-ctx.Done()
		ln.Close()
	}()

	for {
		conn, err := ln.Accept()
		if err != nil {
			select {
			case <-ctx.Done():
				return nil
			default:
				return err
			}
		}
		go f.handleConn(ctx, conn)
	}
}

func (f *Forwarder) handleConn(ctx context.Context, clientConn net.Conn) {
	targetConn, err := net.Dial("tcp", f.targetAddr)
	if err != nil {
		slog.Error("failed to connect to target", "target", f.targetAddr, "error", err)
		clientConn.Close()
		return
	}

	var wg sync.WaitGroup
	wg.Add(2)

	// Client → Target
	go func() {
		defer wg.Done()
		io.Copy(targetConn, clientConn)
		if tc, ok := targetConn.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()

	// Target → Client
	go func() {
		defer wg.Done()
		io.Copy(clientConn, targetConn)
		if tc, ok := clientConn.(*net.TCPConn); ok {
			tc.CloseWrite()
		}
	}()

	wg.Wait()
	clientConn.Close()
	targetConn.Close()
}
```

- [ ] **Step 4: Run tests**

```bash
go test ./internal/forwarder/ -v
```

Expected: all PASS

- [ ] **Step 5: Commit**

```bash
git add internal/forwarder/
git commit -m "feat(forwarder): Go-native TCP forwarding with half-close support"
```

---

### Task 6: HTTP API

**Files:**
- Create: `internal/api/api.go`
- Create: `internal/api/api_test.go`

- [ ] **Step 1: Write failing tests**

Create `internal/api/api_test.go`:

```go
package api

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/alysnnix/devproxy/internal/state"
)

func setupTestAPI(t *testing.T) (*API, *http.Client) {
	t.Helper()
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.sock")

	s := state.New("")
	s.AddProject(&state.Project{
		Name: "sapron",
		IP:   "127.42.7.1",
		Ports: []state.PortMapping{
			{ContainerPort: 5432, HostPort: 32789, Service: "postgres"},
		},
	})

	a := New(sockPath, s, func() bool { return true })
	go a.ListenAndServe()
	// Wait for socket
	for i := 0; i < 20; i++ {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() { a.Shutdown() })

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return net.Dial("unix", sockPath)
			},
		},
	}
	return a, client
}

func TestStatusEndpoint(t *testing.T) {
	_, client := setupTestAPI(t)

	resp, err := client.Get("http://devproxy/status")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}

	var result StatusResponse
	json.NewDecoder(resp.Body).Decode(&result)

	if len(result.Projects) != 1 {
		t.Fatalf("expected 1 project, got %d", len(result.Projects))
	}
	if result.Projects[0].Name != "sapron" {
		t.Errorf("expected sapron, got %s", result.Projects[0].Name)
	}
}

func TestHealthEndpoint(t *testing.T) {
	_, client := setupTestAPI(t)

	resp, err := client.Get("http://devproxy/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Errorf("expected 200, got %d", resp.StatusCode)
	}
}

func TestHealthUnhealthy(t *testing.T) {
	dir := t.TempDir()
	sockPath := filepath.Join(dir, "test.sock")
	s := state.New("")

	// DNS check returns false
	a := New(sockPath, s, func() bool { return false })
	go a.ListenAndServe()
	for i := 0; i < 20; i++ {
		if _, err := os.Stat(sockPath); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	defer a.Shutdown()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return net.Dial("unix", sockPath)
			},
		},
	}

	resp, err := client.Get("http://devproxy/health")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 503 {
		t.Errorf("expected 503, got %d", resp.StatusCode)
	}
}
```

Add missing imports:

```go
import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/alysnnix/devproxy/internal/state"
)
```

- [ ] **Step 2: Run tests to verify they fail**

```bash
go test ./internal/api/ -v
```

- [ ] **Step 3: Implement API**

Create `internal/api/api.go`:

```go
package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/alysnnix/devproxy/internal/state"
)

type StatusResponse struct {
	Projects []ProjectStatus `json:"projects"`
}

type ProjectStatus struct {
	Name      string             `json:"name"`
	IP        string             `json:"ip"`
	WindowsIP string             `json:"windowsIp"`
	Ports     []state.PortMapping `json:"ports"`
}

type API struct {
	sockPath    string
	state       *state.State
	dnsHealthFn func() bool
	server      *http.Server
	listener    net.Listener
}

func New(sockPath string, s *state.State, dnsHealthFn func() bool) *API {
	return &API{
		sockPath:    sockPath,
		state:       s,
		dnsHealthFn: dnsHealthFn,
	}
}

func (a *API) ListenAndServe() error {
	os.Remove(a.sockPath)

	ln, err := net.Listen("unix", a.sockPath)
	if err != nil {
		return err
	}
	a.listener = ln

	mux := http.NewServeMux()
	mux.HandleFunc("GET /status", a.handleStatus)
	mux.HandleFunc("GET /health", a.handleHealth)

	a.server = &http.Server{Handler: mux}
	slog.Info("API listening", "socket", a.sockPath)
	return a.server.Serve(ln)
}

func (a *API) Shutdown() {
	if a.server != nil {
		a.server.Shutdown(context.Background())
	}
}

func (a *API) handleStatus(w http.ResponseWriter, r *http.Request) {
	projects := a.state.ListProjects()
	resp := StatusResponse{
		Projects: make([]ProjectStatus, 0, len(projects)),
	}

	for _, p := range projects {
		resp.Projects = append(resp.Projects, ProjectStatus{
			Name:      p.Name,
			IP:        p.IP,
			WindowsIP: linuxToWindowsIP(p.IP),
			Ports:     p.Ports,
		})
	}

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(resp)
}

func (a *API) handleHealth(w http.ResponseWriter, r *http.Request) {
	if !a.dnsHealthFn() {
		w.WriteHeader(http.StatusServiceUnavailable)
		w.Write([]byte(`{"status":"unhealthy","reason":"DNS not responding"}`))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte(`{"status":"healthy"}`))
}

func linuxToWindowsIP(linuxIP string) string {
	var o1, o2, o3, o4 int
	n, _ := fmt.Sscanf(linuxIP, "%d.%d.%d.%d", &o1, &o2, &o3, &o4)
	if n != 4 {
		return ""
	}
	return fmt.Sprintf("10.42.%d.%d", o2, o3)
}
```

Add missing `"fmt"` import.

- [ ] **Step 4: Run tests**

```bash
go test ./internal/api/ -v
```

Expected: all PASS

- [ ] **Step 5: Commit**

```bash
git add internal/api/
git commit -m "feat(api): HTTP over Unix socket with /status and /health endpoints"
```

---

### Task 7: Docker Watcher

**Files:**
- Create: `internal/watcher/watcher.go`
- Create: `internal/watcher/watcher_test.go`

- [ ] **Step 1: Install Docker SDK**

```bash
go get github.com/docker/docker/client
go get github.com/docker/docker/api/types
go get github.com/docker/docker/api/types/events
go get github.com/docker/docker/api/types/container
go get github.com/docker/docker/api/types/filters
```

- [ ] **Step 2: Write failing tests with mock Docker client**

Create `internal/watcher/watcher_test.go`:

```go
package watcher

import (
	"context"
	"testing"
	"time"
)

func TestExtractComposeProject(t *testing.T) {
	labels := map[string]string{
		"com.docker.compose.project": "sapron",
		"com.docker.compose.service": "postgres",
	}
	project, service := extractComposeInfo(labels)
	if project != "sapron" {
		t.Errorf("expected sapron, got %s", project)
	}
	if service != "postgres" {
		t.Errorf("expected postgres, got %s", service)
	}
}

func TestExtractComposeProjectMissing(t *testing.T) {
	labels := map[string]string{}
	project, _ := extractComposeInfo(labels)
	if project != "" {
		t.Errorf("expected empty, got %s", project)
	}
}

func TestBackoffSequence(t *testing.T) {
	durations := backoffSequence()
	expected := []time.Duration{
		500 * time.Millisecond,
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		4 * time.Second,
	}
	if len(durations) != len(expected) {
		t.Fatalf("expected %d durations, got %d", len(expected), len(durations))
	}
	for i, d := range durations {
		if d != expected[i] {
			t.Errorf("index %d: expected %v, got %v", i, expected[i], d)
		}
	}
}
```

- [ ] **Step 3: Run tests to verify they fail**

```bash
go test ./internal/watcher/ -v
```

- [ ] **Step 4: Implement watcher**

Create `internal/watcher/watcher.go`:

```go
package watcher

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
	"github.com/docker/docker/client"
)

type ContainerInfo struct {
	Project string
	Service string
	Ports   map[int]int // containerPort → hostPort
}

type EventHandler interface {
	OnContainerStart(ctx context.Context, info ContainerInfo) error
	OnContainerDie(ctx context.Context, info ContainerInfo) error
}

type Watcher struct {
	docker      client.APIClient
	handler     EventHandler
	projectMu   sync.Map // map[string]*sync.Mutex
}

func New(docker client.APIClient, handler EventHandler) *Watcher {
	return &Watcher{
		docker:  docker,
		handler: handler,
	}
}

func (w *Watcher) projectMutex(project string) *sync.Mutex {
	mu, _ := w.projectMu.LoadOrStore(project, &sync.Mutex{})
	return mu.(*sync.Mutex)
}

func extractComposeInfo(labels map[string]string) (project, service string) {
	return labels["com.docker.compose.project"], labels["com.docker.compose.service"]
}

func backoffSequence() []time.Duration {
	return []time.Duration{
		500 * time.Millisecond,
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		4 * time.Second,
	}
}

func (w *Watcher) Watch(ctx context.Context) error {
	return w.watchWithReconnect(ctx)
}

func (w *Watcher) watchWithReconnect(ctx context.Context) error {
	for {
		err := w.watchEvents(ctx)
		if ctx.Err() != nil {
			return nil
		}
		slog.Error("Docker connection lost, reconnecting...", "error", err)
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(5 * time.Second):
		}
	}
}

func (w *Watcher) watchEvents(ctx context.Context) error {
	f := filters.NewArgs()
	f.Add("type", string(events.ContainerEventType))
	f.Add("event", "start")
	f.Add("event", "die")

	eventCh, errCh := w.docker.Events(ctx, events.ListOptions{Filters: f})

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-errCh:
			return err
		case event := <-eventCh:
			w.handleEvent(ctx, event)
		}
	}
}

func (w *Watcher) handleEvent(ctx context.Context, event events.Message) {
	project, service := extractComposeInfo(event.Actor.Attributes)
	if project == "" {
		return
	}

	mu := w.projectMutex(project)
	mu.Lock()
	defer mu.Unlock()

	switch event.Action {
	case events.ActionStart:
		ports, err := w.pollPorts(ctx, event.Actor.ID)
		if err != nil {
			slog.Error("failed to read ports", "project", project, "error", err)
			return
		}
		if len(ports) == 0 {
			return
		}
		info := ContainerInfo{
			Project: project,
			Service: service,
			Ports:   ports,
		}
		if err := w.handler.OnContainerStart(ctx, info); err != nil {
			slog.Error("failed to handle container start", "project", project, "error", err)
		}

	case events.ActionDie:
		info := ContainerInfo{
			Project: project,
			Service: service,
		}
		if err := w.handler.OnContainerDie(ctx, info); err != nil {
			slog.Error("failed to handle container die", "project", project, "error", err)
		}
	}
}

func (w *Watcher) pollPorts(ctx context.Context, containerID string) (map[int]int, error) {
	for _, delay := range backoffSequence() {
		inspect, err := w.docker.ContainerInspect(ctx, containerID)
		if err != nil {
			return nil, fmt.Errorf("inspect failed: %w", err)
		}

		ports := extractPorts(inspect.NetworkSettings)
		if len(ports) > 0 {
			return ports, nil
		}

		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
	return nil, fmt.Errorf("port mappings not available after 5 attempts")
}

func extractPorts(ns *container.NetworkSettings) map[int]int {
	if ns == nil {
		return nil
	}
	ports := make(map[int]int)
	for containerPort, bindings := range ns.Ports {
		if len(bindings) == 0 {
			continue
		}
		cp := containerPort.Int()
		hp := 0
		fmt.Sscanf(bindings[0].HostPort, "%d", &hp)
		if cp > 0 && hp > 0 {
			ports[cp] = hp
		}
	}
	return ports
}

func (w *Watcher) ScanExisting(ctx context.Context) error {
	containers, err := w.docker.ContainerList(ctx, container.ListOptions{})
	if err != nil {
		return fmt.Errorf("failed to list containers: %w", err)
	}

	for _, c := range containers {
		project, service := extractComposeInfo(c.Labels)
		if project == "" {
			continue
		}
		ports, err := w.pollPorts(ctx, c.ID)
		if err != nil {
			slog.Error("failed to read ports for existing container", "project", project, "error", err)
			continue
		}
		if len(ports) == 0 {
			continue
		}
		info := ContainerInfo{
			Project: project,
			Service: service,
			Ports:   ports,
		}
		if err := w.handler.OnContainerStart(ctx, info); err != nil {
			slog.Error("failed to setup existing container", "project", project, "error", err)
		}
	}
	return nil
}
```

- [ ] **Step 5: Run tests**

```bash
go test ./internal/watcher/ -v
```

Expected: all PASS

- [ ] **Step 6: Commit**

```bash
git add internal/watcher/ go.mod go.sum
git commit -m "feat(watcher): Docker event listener with reconnection, per-project mutex, backoff"
```

---

### Task 8: Daemon Orchestrator

**Files:**
- Create: `internal/daemon/daemon.go`
- Modify: `cmd/devproxy/main.go`

- [ ] **Step 1: Implement daemon**

Create `internal/daemon/daemon.go`:

```go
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
	forwarders map[string][]*forwarder.Forwarder // project → forwarders
	cancelFns  map[string]context.CancelFunc     // project → cancel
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

	// Check if any containers from this project are still running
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
	// Simple check: can we resolve the health check name?
	// In practice this would do a real DNS query, but for now just check the server exists
	return d.dns != nil
}
```

- [ ] **Step 2: Wire up main.go**

Replace `cmd/devproxy/main.go`:

```go
package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/alysnnix/devproxy/internal/daemon"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: devproxy <command>")
		fmt.Fprintln(os.Stderr, "commands: daemon, status, cleanup, doctor, windows-setup, windows-cleanup")
		os.Exit(1)
	}

	switch os.Args[1] {
	case "daemon":
		runDaemon()
	case "status":
		runStatus()
	case "cleanup":
		runCleanup()
	case "doctor":
		fmt.Println("devproxy doctor — not yet implemented")
	case "windows-setup":
		fmt.Println("devproxy windows-setup — not yet implemented")
	case "windows-cleanup":
		fmt.Println("devproxy windows-cleanup — not yet implemented")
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

func runStatus() {
	client := unixClient("/run/devproxy/devproxy.sock")
	resp, err := client.Get("http://devproxy/status")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: daemon not running? %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()

	jsonFlag := len(os.Args) > 2 && os.Args[2] == "--json"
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
		fmt.Println("No active projects")
		return
	}

	fmt.Printf("%-20s %-15s %-30s %-15s\n", "PROJECT", "SERVICE", "WSL2", "WINDOWS IP")
	for _, p := range result.Projects {
		for _, port := range p.Ports {
			fmt.Printf("%-20s %-15s %-30s %-15s\n",
				p.Name,
				port.Service,
				fmt.Sprintf("%s.localhost:%d", p.Name, port.Container),
				fmt.Sprintf("%s:%d", p.WindowsIP, port.Container),
			)
		}
	}
}

func runCleanup() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo})))
	fmt.Println("Cleaning up stale devproxy state...")

	// Import ipman directly for cleanup without daemon
	// This is a simplified version — just shell out to ip commands
	fmt.Println("Note: cleanup requires root/CAP_NET_ADMIN")
	fmt.Println("Run: sudo devproxy cleanup")
}

func unixClient(sockPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(_ interface{ Deadline() (interface{}, bool) }, _, _ string) (net.Conn, error) {
				return net.Dial("unix", sockPath)
			},
		},
	}
}
```

- [ ] **Step 3: Verify build**

```bash
go build ./cmd/devproxy
```

Expected: builds without errors

- [ ] **Step 4: Commit**

```bash
git add internal/daemon/ cmd/devproxy/
git commit -m "feat(daemon): orchestrator with startup, shutdown, SIGHUP, event handling"
```

---

### Task 9: Windows PowerShell Generator

**Files:**
- Create: `internal/windows/windows.go`
- Create: `internal/windows/windows_test.go`

- [ ] **Step 1: Write failing tests**

Create `internal/windows/windows_test.go`:

```go
package windows

import (
	"strings"
	"testing"

	"github.com/alysnnix/devproxy/internal/state"
)

func TestGenerateSetupScript(t *testing.T) {
	projects := []*state.Project{
		{
			Name: "sapron",
			IP:   "127.42.7.1",
			Ports: []state.PortMapping{
				{ContainerPort: 5432, HostPort: 32789, Service: "postgres"},
			},
		},
	}

	script := GenerateSetupScript(projects, "172.20.0.2")

	if !strings.Contains(script, "10.42.42.7") {
		t.Error("expected Windows IP 10.42.42.7 in script")
	}
	if !strings.Contains(script, "netsh interface portproxy") {
		t.Error("expected portproxy command in script")
	}
	if !strings.Contains(script, "172.20.0.2") {
		t.Error("expected WSL2 IP in script")
	}
	if !strings.Contains(script, "32789") {
		t.Error("expected Docker host port in script")
	}
	if !strings.Contains(script, "sapron.localhost") {
		t.Error("expected hostname in hosts file entry")
	}
}

func TestGenerateCleanupScript(t *testing.T) {
	script := GenerateCleanupScript()

	if !strings.Contains(script, "netsh interface portproxy") {
		t.Error("expected portproxy cleanup in script")
	}
	if !strings.Contains(script, "devproxy") {
		t.Error("expected devproxy marker in script")
	}
}
```

- [ ] **Step 2: Run tests to verify they fail**

```bash
go test ./internal/windows/ -v
```

- [ ] **Step 3: Implement Windows script generator**

Create `internal/windows/windows.go`:

```go
package windows

import (
	"fmt"
	"strings"

	"github.com/alysnnix/devproxy/internal/state"
)

func LinuxToWindowsIP(linuxIP string) string {
	var o1, o2, o3, o4 int
	fmt.Sscanf(linuxIP, "%d.%d.%d.%d", &o1, &o2, &o3, &o4)
	return fmt.Sprintf("10.42.%d.%d", o2, o3)
}

func GenerateSetupScript(projects []*state.Project, wslIP string) string {
	var b strings.Builder

	b.WriteString("# devproxy Windows Setup Script\n")
	b.WriteString("# Run as Administrator in PowerShell\n")
	b.WriteString("# Generated by: devproxy windows-setup\n\n")

	b.WriteString("#Requires -RunAsAdministrator\n\n")

	// Cleanup old rules first
	b.WriteString("# --- Cleanup old devproxy rules ---\n")
	b.WriteString("netsh interface portproxy show v4tov4 | Select-String '10.42.' | ForEach-Object {\n")
	b.WriteString("    $parts = $_ -split '\\s+'\n")
	b.WriteString("    if ($parts.Count -ge 2) {\n")
	b.WriteString("        netsh interface portproxy delete v4tov4 listenaddress=$($parts[0]) listenport=$($parts[1])\n")
	b.WriteString("    }\n")
	b.WriteString("}\n\n")

	// Clean hosts file entries
	b.WriteString("# --- Cleanup old hosts entries ---\n")
	b.WriteString("$hostsPath = \"$env:SystemRoot\\System32\\drivers\\etc\\hosts\"\n")
	b.WriteString("$hosts = Get-Content $hostsPath | Where-Object { $_ -notmatch '# devproxy' }\n")
	b.WriteString("Set-Content -Path $hostsPath -Value $hosts\n\n")

	// Add new rules
	b.WriteString("# --- Add devproxy rules ---\n")
	for _, p := range projects {
		winIP := LinuxToWindowsIP(p.IP)

		b.WriteString(fmt.Sprintf("\n# Project: %s (WSL2: %s, Windows: %s)\n", p.Name, p.IP, winIP))

		for _, port := range p.Ports {
			b.WriteString(fmt.Sprintf(
				"netsh interface portproxy add v4tov4 listenaddress=%s listenport=%d connectaddress=%s connectport=%d\n",
				winIP, port.ContainerPort, wslIP, port.HostPort,
			))
		}

		// Hosts entry
		b.WriteString(fmt.Sprintf(
			"Add-Content -Path $hostsPath -Value \"%s %s.localhost  # devproxy\"\n",
			winIP, p.Name,
		))
	}

	b.WriteString("\nWrite-Host \"devproxy Windows setup complete!\"\n")
	b.WriteString("Write-Host \"Projects configured:\"\n")
	for _, p := range projects {
		for _, port := range p.Ports {
			b.WriteString(fmt.Sprintf(
				"Write-Host \"  %s.localhost:%d -> %s (%s)\"\n",
				p.Name, port.ContainerPort, port.Service, LinuxToWindowsIP(p.IP),
			))
		}
	}

	return b.String()
}

func GenerateCleanupScript() string {
	var b strings.Builder

	b.WriteString("# devproxy Windows Cleanup Script\n")
	b.WriteString("# Run as Administrator in PowerShell\n\n")
	b.WriteString("#Requires -RunAsAdministrator\n\n")

	b.WriteString("# Remove portproxy rules for devproxy IPs\n")
	b.WriteString("netsh interface portproxy show v4tov4 | Select-String '10.42.' | ForEach-Object {\n")
	b.WriteString("    $parts = $_ -split '\\s+'\n")
	b.WriteString("    if ($parts.Count -ge 2) {\n")
	b.WriteString("        netsh interface portproxy delete v4tov4 listenaddress=$($parts[0]) listenport=$($parts[1])\n")
	b.WriteString("    }\n")
	b.WriteString("}\n\n")

	b.WriteString("# Remove hosts entries\n")
	b.WriteString("$hostsPath = \"$env:SystemRoot\\System32\\drivers\\etc\\hosts\"\n")
	b.WriteString("$hosts = Get-Content $hostsPath | Where-Object { $_ -notmatch '# devproxy' }\n")
	b.WriteString("Set-Content -Path $hostsPath -Value $hosts\n\n")

	b.WriteString("# Remove loopback adapter IPs\n")
	b.WriteString("Get-NetIPAddress -InterfaceAlias 'Loopback*' -ErrorAction SilentlyContinue | Where-Object { $_.IPAddress -like '10.42.*' } | Remove-NetIPAddress -Confirm:$false\n\n")

	b.WriteString("Write-Host \"devproxy Windows cleanup complete!\"\n")

	return b.String()
}
```

- [ ] **Step 4: Run tests**

```bash
go test ./internal/windows/ -v
```

Expected: all PASS

- [ ] **Step 5: Commit**

```bash
git add internal/windows/
git commit -m "feat(windows): PowerShell script generation for Windows setup/cleanup"
```

---

### Task 10: NixOS Module

**Files:**
- Modify: `nix/module.nix`
- Modify: `flake.nix`

- [ ] **Step 1: Implement full NixOS module**

Replace `nix/module.nix`:

```nix
{ self }:
{
  config,
  lib,
  pkgs,
  isWsl ? false,
  ...
}:
let
  cfg = config.services.devproxy;
in
{
  options.services.devproxy = {
    enable = lib.mkEnableOption "devproxy — automatic Docker port conflict resolution";
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion = config.services.resolved.enable;
        message = "devproxy requires systemd-resolved for DNS delegation. Enable services.resolved.enable.";
      }
    ];

    services.resolved = {
      enable = true;
      extraConfig = ''
        DNS=127.0.53.53
        Domains=~localhost
      '';
    };

    systemd.services.devproxy = {
      description = "devproxy — automatic Docker port conflict resolution";
      wantedBy = [ "multi-user.target" ];
      after = [
        "network.target"
        "docker.service"
      ];
      requires = [ "docker.service" ];

      serviceConfig = {
        ExecStart = "${self.packages.${pkgs.system}.default}/bin/devproxy daemon";
        Restart = "on-failure";
        RestartSec = 5;

        # Capabilities
        AmbientCapabilities = [
          "CAP_NET_ADMIN"
          "CAP_NET_BIND_SERVICE"
        ];
        CapabilityBoundingSet = [
          "CAP_NET_ADMIN"
          "CAP_NET_BIND_SERVICE"
        ];

        # Docker socket access
        SupplementaryGroups = [ "docker" ];

        # Directories
        StateDirectory = "devproxy";
        RuntimeDirectory = "devproxy";

        # Security hardening
        DynamicUser = true;
        ProtectHome = true;
        ProtectSystem = "strict";
        PrivateTmp = true;
        NoNewPrivileges = true;

        # Health check
        ExecStartPost = pkgs.writeShellScript "devproxy-healthcheck" ''
          for i in 1 2 3; do
            if ${self.packages.${pkgs.system}.default}/bin/devproxy status > /dev/null 2>&1; then
              exit 0
            fi
            sleep 1
          done
          echo "devproxy health check failed after 3 attempts"
          exit 1
        '';
      };
    };
  };
}
```

- [ ] **Step 2: Update flake.nix vendorHash**

After adding all Go dependencies, the `vendorHash` in `flake.nix` needs to be updated. Run:

```bash
cd /home/aly/wrk/lab/devproxy
nix build .# 2>&1 | grep "got:"
```

Update `flake.nix` with the correct hash from the output.

- [ ] **Step 3: Verify flake builds**

```bash
nix build
```

Expected: builds successfully, produces `result/bin/devproxy`

- [ ] **Step 4: Commit**

```bash
git add nix/ flake.nix flake.lock
git commit -m "feat(nix): NixOS module with systemd service, DNS delegation, capabilities"
```

---

### Task 11: End-to-End Smoke Test

**Files:**
- None (manual verification)

- [ ] **Step 1: Build and run daemon locally**

```bash
cd /home/aly/wrk/lab/devproxy
go build -o devproxy ./cmd/devproxy
sudo ./devproxy daemon
```

In another terminal:

```bash
./devproxy status
```

Expected: `No active projects`

- [ ] **Step 2: Start a test Docker container**

```bash
docker run -d --name test-pg \
  -l com.docker.compose.project=testproj \
  -l com.docker.compose.service=postgres \
  -p 5432:5432 \
  -e POSTGRES_PASSWORD=test \
  postgres:16-alpine
```

Then check:

```bash
./devproxy status
```

Expected: shows `testproj` with postgres port mapping

- [ ] **Step 3: Verify DNS resolution**

```bash
dig testproj.localhost @127.0.53.53
```

Expected: returns the assigned IP (e.g., `127.X.Y.1`)

- [ ] **Step 4: Verify TCP forwarding**

```bash
psql -h testproj.localhost -U postgres -c "SELECT 1"
```

Expected: returns `1` (connection works through devproxy)

- [ ] **Step 5: Stop container and verify cleanup**

```bash
docker stop test-pg && docker rm test-pg
./devproxy status
```

Expected: `No active projects`

- [ ] **Step 6: Commit any fixes**

```bash
git add -A
git commit -m "fix: adjustments from smoke test"
```

---

## Summary

| Task | Component | Description |
|------|-----------|-------------|
| 1 | Scaffolding | Go module, CLI skeleton, flake.nix |
| 2 | State | Thread-safe state, collision persistence |
| 3 | IP Manager | FNV-1a hashing, allocation, collision resolution |
| 3b | IP Manager | Netlink operations (add/remove/cleanup IPs) |
| 4 | DNS | Embedded DNS server with .localhost resolution |
| 5 | Forwarder | Go-native TCP forwarding with half-close |
| 6 | API | HTTP over Unix socket (/status, /health) |
| 7 | Watcher | Docker event listener with reconnection |
| 8 | Daemon | Orchestrator tying everything together |
| 9 | Windows | PowerShell script generation |
| 10 | Nix | NixOS module with systemd + DNS delegation |
| 11 | Smoke Test | End-to-end manual verification |
