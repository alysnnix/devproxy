package ipman

import (
	"fmt"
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

	// Force collision by pre-registering the IP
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
