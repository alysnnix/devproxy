package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"

	"github.com/alysnnix/devproxy/internal/daemon"
	"github.com/alysnnix/devproxy/internal/ipman"
	"github.com/alysnnix/devproxy/internal/state"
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
