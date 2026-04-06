package watcher

import (
	"testing"
	"time"
)

func TestExtractComposeProject(t *testing.T) {
	labels := map[string]string{
		"com.docker.compose.project": "sapron",
		"com.docker.compose.service": "postgres",
	}
	project, service := extractComposeInfo(labels)
	if project != "sapron" {
		t.Errorf("expected sapron, got %s", project)
	}
	if service != "postgres" {
		t.Errorf("expected postgres, got %s", service)
	}
}

func TestExtractComposeProjectMissing(t *testing.T) {
	labels := map[string]string{}
	project, _ := extractComposeInfo(labels)
	if project != "" {
		t.Errorf("expected empty, got %s", project)
	}
}

func TestExtractComposeInfoRejectsInvalidProject(t *testing.T) {
	labels := map[string]string{
		"com.docker.compose.project": `foo"; rm -rf /; #`,
		"com.docker.compose.service": "postgres",
	}
	project, service := extractComposeInfo(labels)
	if project != "" || service != "" {
		t.Errorf("expected empty strings for invalid project, got project=%q service=%q", project, service)
	}
}

func TestExtractComposeInfoRejectsInvalidService(t *testing.T) {
	labels := map[string]string{
		"com.docker.compose.project": "myapp",
		"com.docker.compose.service": "pg;drop table",
	}
	project, service := extractComposeInfo(labels)
	if project != "" || service != "" {
		t.Errorf("expected empty strings for invalid service, got project=%q service=%q", project, service)
	}
}

func TestExtractComposeInfoRejectsTooLongName(t *testing.T) {
	long := ""
	for i := 0; i < 129; i++ {
		long += "a"
	}
	labels := map[string]string{
		"com.docker.compose.project": long,
		"com.docker.compose.service": "svc",
	}
	project, _ := extractComposeInfo(labels)
	if project != "" {
		t.Error("expected empty project for name exceeding 128 chars")
	}
}

func TestBackoffSequence(t *testing.T) {
	durations := backoffSequence()
	expected := []time.Duration{
		500 * time.Millisecond,
		1 * time.Second,
		2 * time.Second,
		4 * time.Second,
		4 * time.Second,
	}
	if len(durations) != len(expected) {
		t.Fatalf("expected %d durations, got %d", len(expected), len(durations))
	}
	for i, d := range durations {
		if d != expected[i] {
			t.Errorf("index %d: expected %v, got %v", i, expected[i], d)
		}
	}
}
