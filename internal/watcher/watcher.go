package watcher

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"sync"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/docker/api/types/filters"
)

var validNameRe = regexp.MustCompile(`^[a-zA-Z0-9_-]+$`)

// DockerClient is the subset of the Docker API used by the Watcher.
// The full client.APIClient satisfies this interface.
type DockerClient interface {
	Events(ctx context.Context, options events.ListOptions) (<-chan events.Message, <-chan error)
	ContainerInspect(ctx context.Context, containerID string) (container.InspectResponse, error)
	ContainerList(ctx context.Context, options container.ListOptions) ([]container.Summary, error)
}

type ContainerInfo struct {
	Project string
	Service string
	Ports   map[int]int // containerPort -> hostPort
}

type EventHandler interface {
	OnContainerStart(ctx context.Context, info ContainerInfo) error
	OnContainerDie(ctx context.Context, info ContainerInfo) error
}

type Watcher struct {
	docker    DockerClient
	handler   EventHandler
	projectMu sync.Map // map[string]*sync.Mutex
}

func New(docker DockerClient, handler EventHandler) *Watcher {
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
	project = labels["com.docker.compose.project"]
	service = labels["com.docker.compose.service"]
	if project != "" && (!validNameRe.MatchString(project) || len(project) > 128) {
		slog.Warn("invalid compose project name in container label", "project", project)
		return "", ""
	}
	if service != "" && (!validNameRe.MatchString(service) || len(service) > 128) {
		slog.Warn("invalid compose service name in container label", "service", service)
		return "", ""
	}
	return project, service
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
	for i, delay := range backoffSequence() {
		inspect, err := w.docker.ContainerInspect(ctx, containerID)
		if err != nil {
			return nil, fmt.Errorf("inspect failed: %w", err)
		}

		// On first inspect, check if the container even has port bindings configured.
		// Containers with only EXPOSE (no -p) will never have host port mappings.
		if i == 0 && (inspect.HostConfig == nil || len(inspect.HostConfig.PortBindings) == 0) {
			return nil, nil // no published ports, skip without error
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
