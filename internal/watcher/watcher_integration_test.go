package watcher

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/events"
	"github.com/docker/go-connections/nat"
)

// --- Mock Docker client ---

type mockDockerClient struct {
	eventsCh    chan events.Message
	errCh       chan error
	inspectFunc func(ctx context.Context, id string) (container.InspectResponse, error)
	listFunc    func(ctx context.Context, opts container.ListOptions) ([]container.Summary, error)
}

func (m *mockDockerClient) Events(_ context.Context, _ events.ListOptions) (<-chan events.Message, <-chan error) {
	return m.eventsCh, m.errCh
}

func (m *mockDockerClient) ContainerInspect(ctx context.Context, containerID string) (container.InspectResponse, error) {
	if m.inspectFunc != nil {
		return m.inspectFunc(ctx, containerID)
	}
	return container.InspectResponse{}, nil
}

func (m *mockDockerClient) ContainerList(ctx context.Context, options container.ListOptions) ([]container.Summary, error) {
	if m.listFunc != nil {
		return m.listFunc(ctx, options)
	}
	return nil, nil
}

// --- Mock EventHandler ---

type handlerCall struct {
	method string
	info   ContainerInfo
}

type mockEventHandler struct {
	mu    sync.Mutex
	calls []handlerCall

	// Optional hooks to inject behavior (e.g. delays for serialization test).
	onStartFunc func(ctx context.Context, info ContainerInfo) error
	onDieFunc   func(ctx context.Context, info ContainerInfo) error
}

func (h *mockEventHandler) OnContainerStart(ctx context.Context, info ContainerInfo) error {
	h.mu.Lock()
	h.calls = append(h.calls, handlerCall{method: "start", info: info})
	h.mu.Unlock()
	if h.onStartFunc != nil {
		return h.onStartFunc(ctx, info)
	}
	return nil
}

func (h *mockEventHandler) OnContainerDie(ctx context.Context, info ContainerInfo) error {
	h.mu.Lock()
	h.calls = append(h.calls, handlerCall{method: "die", info: info})
	h.mu.Unlock()
	if h.onDieFunc != nil {
		return h.onDieFunc(ctx, info)
	}
	return nil
}

func (h *mockEventHandler) getCalls() []handlerCall {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]handlerCall, len(h.calls))
	copy(out, h.calls)
	return out
}

// inspectWithPorts returns an InspectResponse with the given port mapping.
func inspectWithPorts(ports nat.PortMap) container.InspectResponse {
	return container.InspectResponse{
		ContainerJSONBase: &container.ContainerJSONBase{
			HostConfig: &container.HostConfig{
				PortBindings: ports,
			},
		},
		NetworkSettings: &container.NetworkSettings{
			NetworkSettingsBase: container.NetworkSettingsBase{
				Ports: ports,
			},
		},
	}
}

// --- Tests ---

func TestStartEventDispatch(t *testing.T) {
	eventsCh := make(chan events.Message, 1)
	errCh := make(chan error, 1)

	docker := &mockDockerClient{
		eventsCh: eventsCh,
		errCh:    errCh,
		inspectFunc: func(_ context.Context, id string) (container.InspectResponse, error) {
			return inspectWithPorts(nat.PortMap{
				"8080/tcp": []nat.PortBinding{{HostIP: "0.0.0.0", HostPort: "32000"}},
			}), nil
		},
	}

	handler := &mockEventHandler{}
	w := New(docker, handler)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go w.Watch(ctx)

	// Send a start event with compose labels.
	eventsCh <- events.Message{
		Action: events.ActionStart,
		Actor: events.Actor{
			ID: "abc123",
			Attributes: map[string]string{
				"com.docker.compose.project": "myapp",
				"com.docker.compose.service": "web",
			},
		},
	}

	// Wait for handler to be called.
	deadline := time.After(2 * time.Second)
	for {
		calls := handler.getCalls()
		if len(calls) >= 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for OnContainerStart call")
		case <-time.After(10 * time.Millisecond):
		}
	}

	calls := handler.getCalls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(calls))
	}
	c := calls[0]
	if c.method != "start" {
		t.Errorf("expected method 'start', got %q", c.method)
	}
	if c.info.Project != "myapp" {
		t.Errorf("expected project 'myapp', got %q", c.info.Project)
	}
	if c.info.Service != "web" {
		t.Errorf("expected service 'web', got %q", c.info.Service)
	}
	if c.info.Ports[8080] != 32000 {
		t.Errorf("expected port mapping 8080->32000, got %v", c.info.Ports)
	}
}

func TestDieEventDispatch(t *testing.T) {
	eventsCh := make(chan events.Message, 1)
	errCh := make(chan error, 1)

	docker := &mockDockerClient{
		eventsCh: eventsCh,
		errCh:    errCh,
	}

	handler := &mockEventHandler{}
	w := New(docker, handler)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go w.Watch(ctx)

	eventsCh <- events.Message{
		Action: events.ActionDie,
		Actor: events.Actor{
			ID: "def456",
			Attributes: map[string]string{
				"com.docker.compose.project": "myapp",
				"com.docker.compose.service": "db",
			},
		},
	}

	deadline := time.After(2 * time.Second)
	for {
		calls := handler.getCalls()
		if len(calls) >= 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for OnContainerDie call")
		case <-time.After(10 * time.Millisecond):
		}
	}

	calls := handler.getCalls()
	if len(calls) != 1 {
		t.Fatalf("expected 1 call, got %d", len(calls))
	}
	c := calls[0]
	if c.method != "die" {
		t.Errorf("expected method 'die', got %q", c.method)
	}
	if c.info.Project != "myapp" {
		t.Errorf("expected project 'myapp', got %q", c.info.Project)
	}
	if c.info.Service != "db" {
		t.Errorf("expected service 'db', got %q", c.info.Service)
	}
}

func TestEventsWithoutComposeLabel(t *testing.T) {
	eventsCh := make(chan events.Message, 2)
	errCh := make(chan error, 1)

	inspectCalled := atomic.Bool{}

	docker := &mockDockerClient{
		eventsCh: eventsCh,
		errCh:    errCh,
		inspectFunc: func(_ context.Context, _ string) (container.InspectResponse, error) {
			inspectCalled.Store(true)
			return inspectWithPorts(nat.PortMap{
				"80/tcp": []nat.PortBinding{{HostIP: "0.0.0.0", HostPort: "8080"}},
			}), nil
		},
	}

	handler := &mockEventHandler{}
	w := New(docker, handler)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go w.Watch(ctx)

	// Send events for a container WITHOUT compose labels.
	eventsCh <- events.Message{
		Action: events.ActionStart,
		Actor: events.Actor{
			ID:         "nocompose1",
			Attributes: map[string]string{"name": "standalone-nginx"},
		},
	}
	eventsCh <- events.Message{
		Action: events.ActionDie,
		Actor: events.Actor{
			ID:         "nocompose2",
			Attributes: map[string]string{},
		},
	}

	// Now send a valid compose event to prove the watcher is processing.
	eventsCh <- events.Message{
		Action: events.ActionDie,
		Actor: events.Actor{
			ID: "sentinel",
			Attributes: map[string]string{
				"com.docker.compose.project": "sentinel-proj",
				"com.docker.compose.service": "svc",
			},
		},
	}

	// Wait for the sentinel event to be handled.
	deadline := time.After(2 * time.Second)
	for {
		calls := handler.getCalls()
		if len(calls) >= 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("timed out waiting for sentinel event")
		case <-time.After(10 * time.Millisecond):
		}
	}

	calls := handler.getCalls()
	// Only the sentinel event should have triggered a handler call.
	if len(calls) != 1 {
		t.Fatalf("expected exactly 1 handler call (sentinel), got %d: %+v", len(calls), calls)
	}
	if calls[0].info.Project != "sentinel-proj" {
		t.Errorf("expected sentinel-proj, got %q", calls[0].info.Project)
	}

	// ContainerInspect should NOT have been called for non-compose containers.
	if inspectCalled.Load() {
		t.Error("ContainerInspect was called for a container without compose labels")
	}
}

func TestPerProjectSerialization(t *testing.T) {
	eventsCh := make(chan events.Message, 10)
	errCh := make(chan error, 1)

	docker := &mockDockerClient{
		eventsCh: eventsCh,
		errCh:    errCh,
		inspectFunc: func(_ context.Context, _ string) (container.InspectResponse, error) {
			return inspectWithPorts(nat.PortMap{
				"80/tcp": []nat.PortBinding{{HostIP: "0.0.0.0", HostPort: "9000"}},
			}), nil
		},
	}

	// Track concurrency per project using atomic counters.
	// If the counter goes above 1 for a project, we have a concurrency violation.
	projectConcurrency := sync.Map{}
	maxConcurrency := atomic.Int32{}

	handler := &mockEventHandler{
		onStartFunc: func(_ context.Context, info ContainerInfo) error {
			key := info.Project
			valI, _ := projectConcurrency.LoadOrStore(key, &atomic.Int32{})
			counter := valI.(*atomic.Int32)
			cur := counter.Add(1)
			if cur > 1 {
				maxConcurrency.Store(cur)
			}
			// Hold the lock briefly to allow overlap if there were no serialization.
			time.Sleep(50 * time.Millisecond)
			counter.Add(-1)
			return nil
		},
	}

	w := New(docker, handler)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go w.Watch(ctx)

	// Send multiple start events for the SAME project concurrently.
	// Because handleEvent is synchronous within the event loop, we need
	// to ensure the events are fed fast enough. The watcher processes
	// events sequentially from the channel, but the project mutex ensures
	// that even if handleEvent were called concurrently (e.g. from
	// multiple goroutines), same-project events would be serialized.
	//
	// To test the mutex, we directly call handleEvent from multiple goroutines.
	cancel() // stop the Watch loop, we'll call handleEvent directly

	ctx2 := context.Background()
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			w.handleEvent(ctx2, events.Message{
				Action: events.ActionStart,
				Actor: events.Actor{
					ID: "container-same",
					Attributes: map[string]string{
						"com.docker.compose.project": "serialized-proj",
						"com.docker.compose.service": "svc",
					},
				},
			})
		}(i)
	}
	wg.Wait()

	if maxConcurrency.Load() > 1 {
		t.Errorf("detected concurrent handler calls for same project: max concurrency = %d", maxConcurrency.Load())
	}

	calls := handler.getCalls()
	if len(calls) != 5 {
		t.Errorf("expected 5 handler calls, got %d", len(calls))
	}
}

func TestPerProjectSerializationAllowsCrossProjectConcurrency(t *testing.T) {
	// Events for different projects should be able to run concurrently.
	docker := &mockDockerClient{
		eventsCh: make(chan events.Message, 10),
		errCh:    make(chan error, 1),
		inspectFunc: func(_ context.Context, _ string) (container.InspectResponse, error) {
			return inspectWithPorts(nat.PortMap{
				"80/tcp": []nat.PortBinding{{HostIP: "0.0.0.0", HostPort: "9000"}},
			}), nil
		},
	}

	// Track whether two different projects overlap in time.
	var (
		overlapDetected atomic.Bool
		running         sync.Map // project -> chan struct{} (signal when entered handler)
	)

	// Pre-create signal channels for each project.
	projACh := make(chan struct{}, 1)
	projBCh := make(chan struct{}, 1)
	running.Store("proj-a", projACh)
	running.Store("proj-b", projBCh)

	handler := &mockEventHandler{
		onStartFunc: func(_ context.Context, info ContainerInfo) error {
			// Signal that this project's handler has entered.
			chI, _ := running.Load(info.Project)
			ch := chI.(chan struct{})
			ch <- struct{}{}

			// Wait for the OTHER project to also be running.
			var otherKey string
			if info.Project == "proj-a" {
				otherKey = "proj-b"
			} else {
				otherKey = "proj-a"
			}
			otherChI, _ := running.Load(otherKey)
			otherCh := otherChI.(chan struct{})

			select {
			case <-otherCh:
				// The other project's handler is running concurrently.
				overlapDetected.Store(true)
				// Put the signal back so the other goroutine can also see it.
				otherCh <- struct{}{}
			case <-time.After(500 * time.Millisecond):
				// Timed out waiting; no concurrency detected for this pair.
			}

			return nil
		},
	}

	w := New(docker, handler)
	ctx := context.Background()

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		w.handleEvent(ctx, events.Message{
			Action: events.ActionStart,
			Actor: events.Actor{
				ID: "c-a",
				Attributes: map[string]string{
					"com.docker.compose.project": "proj-a",
					"com.docker.compose.service": "svc",
				},
			},
		})
	}()
	go func() {
		defer wg.Done()
		w.handleEvent(ctx, events.Message{
			Action: events.ActionStart,
			Actor: events.Actor{
				ID: "c-b",
				Attributes: map[string]string{
					"com.docker.compose.project": "proj-b",
					"com.docker.compose.service": "svc",
				},
			},
		})
	}()
	wg.Wait()

	if !overlapDetected.Load() {
		t.Error("events for different projects were not processed concurrently; expected cross-project parallelism")
	}
}
