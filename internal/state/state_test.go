package state

import (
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
