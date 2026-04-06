package ipman

import (
	"fmt"
	"log/slog"
	"net"

	"github.com/vishvananda/netlink"
)

func (m *IPManager) addLoopbackIPNetlink(ip string) error {
	parsed := net.ParseIP(ip)
	if parsed == nil || !parsed.IsLoopback() {
		return fmt.Errorf("refusing to add non-loopback IP %s to lo", ip)
	}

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

func (m *IPManager) removeLoopbackIPNetlink(ip string) error {
	parsed := net.ParseIP(ip)
	if parsed == nil || !parsed.IsLoopback() {
		return fmt.Errorf("refusing to remove non-loopback IP %s from lo", ip)
	}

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

func (m *IPManager) cleanupLoopbackIPsNetlink() error {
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
