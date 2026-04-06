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
			if err := m.state.SaveCollision(projectName, candidate); err != nil {
				slog.Error("failed to persist collision", "project", projectName, "error", err)
			}
			return candidate, nil
		}
	}
}

// Netlink stubs — implemented in netlink.go (Task 3b)
func (m *IPManager) AddLoopbackIP(ip string) error {
	slog.Debug("would add loopback IP", "ip", ip)
	return nil
}

func (m *IPManager) RemoveLoopbackIP(ip string) error {
	slog.Debug("would remove loopback IP", "ip", ip)
	return nil
}

func (m *IPManager) CleanupLoopbackIPs() error {
	slog.Debug("would cleanup loopback IPs")
	return nil
}
