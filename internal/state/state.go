package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
)

type PortMapping struct {
	ContainerPort int    `json:"container"`
	HostPort      int    `json:"host"`
	Service       string `json:"service"`
}

type Project struct {
	Name  string        `json:"name"`
	IP    string        `json:"ip"`
	Ports []PortMapping `json:"ports"`
}

type State struct {
	mu       sync.RWMutex
	projects map[string]*Project
	dataDir  string
}

func New(dataDir string) *State {
	return &State{
		projects: make(map[string]*Project),
		dataDir:  dataDir,
	}
}

func (s *State) AddProject(p *Project) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projects[p.Name] = p
}

func (s *State) RemoveProject(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.projects, name)
}

func (s *State) GetProject(name string) *Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.projects[name]
}

func (s *State) ListProjects() []*Project {
	s.mu.RLock()
	defer s.mu.RUnlock()
	result := make([]*Project, 0, len(s.projects))
	for _, p := range s.projects {
		result = append(result, p)
	}
	return result
}

func (s *State) IPInUse(ip string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, p := range s.projects {
		if p.IP == ip {
			return true
		}
	}
	return false
}

func (s *State) ClearAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.projects = make(map[string]*Project)
}

func (s *State) collisionsPath() string {
	return filepath.Join(s.dataDir, "collisions.json")
}

func (s *State) SaveCollision(project, ip string) error {
	collisions, _ := s.LoadCollisions()
	if collisions == nil {
		collisions = make(map[string]string)
	}
	collisions[project] = ip

	data, err := json.MarshalIndent(collisions, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(s.collisionsPath(), data, 0600)
}

func (s *State) LoadCollisions() (map[string]string, error) {
	data, err := os.ReadFile(s.collisionsPath())
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var collisions map[string]string
	if err := json.Unmarshal(data, &collisions); err != nil {
		return nil, err
	}
	return collisions, nil
}
