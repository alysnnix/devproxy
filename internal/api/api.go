package api

import (
	"context"
	"encoding/json"
	"fmt"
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
	Name      string              `json:"name"`
	IP        string              `json:"ip"`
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
	// Allow non-root users to connect
	os.Chmod(a.sockPath, 0666)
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
