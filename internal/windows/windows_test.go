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
