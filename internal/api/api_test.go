package api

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
