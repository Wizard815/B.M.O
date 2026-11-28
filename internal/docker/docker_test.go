package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDocker_CreateLocksDownRuns(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/"+APIVersion+"/containers/create") {
			t.Errorf("path %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		_, _ = w.Write([]byte(`{"Id":"abc"}`))
	}))
	defer srv.Close()
	c := NewWithHTTP(srv.URL, srv.Client())
	id, err := c.Create(context.Background(), Spec{Image: "bmo-runner:x", Ports: []string{"7070/tcp"}, MemoryMB: 512, CPUs: 1.5, GPU: "nvidia", CPUShares: 256, OOMScoreAdj: 500})
	if err != nil || id != "abc" {
		t.Fatalf("%s %v", id, err)
	}
	host := body["HostConfig"].(map[string]any)
	if host["CapDrop"].([]any)[0] != "ALL" || host["SecurityOpt"].([]any)[0] != "no-new-privileges" {
		t.Errorf("run not locked down: %v", host)
	}
	if host["Memory"].(float64) != 512<<20 || host["NanoCpus"].(float64) != 1.5e9 {
		t.Errorf("limits wrong: %v", host)
	}
	if host["CpuShares"].(float64) != 256 || host["OomScoreAdj"].(float64) != 500 {
		t.Errorf("run should give way to other containers: %v", host)
	}
	if _, ok := host["Binds"]; ok {
		t.Error("runs must not mount host folders")
	}
	if host["DeviceRequests"] == nil {
		t.Error("gpu run should request the NVIDIA device")
	}
}

func TestDocker_ErrorsCarryTheMessage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(404)
		_, _ = w.Write([]byte(`{"message":"No such image: bmo-runner:x"}`))
	}))
	defer srv.Close()
	c := NewWithHTTP(srv.URL, srv.Client())
	_, err := c.Create(context.Background(), Spec{Image: "bmo-runner:x"})
	if !NotFound(err) || !strings.Contains(err.Error(), "No such image") {
		t.Fatalf("got %v", err)
	}
	if err := c.Remove(context.Background(), "gone"); err != nil {
		t.Fatalf("removing a missing container is fine, got %v", err)
	}
}

func TestDocker_CoresUsed(t *testing.T) {
	prev := Usage{CPUTotal: 1e9, SystemCPU: 10e9, OnlineCPUs: 8}
	cur := Usage{CPUTotal: 3e9, SystemCPU: 18e9, OnlineCPUs: 8}
	if got := CoresUsed(prev, cur); got != 2 {
		t.Fatalf("got %v cores, want 2", got)
	}
	if got := CoresUsed(cur, prev); got != 0 {
		t.Fatalf("a counter going back should read 0, got %v", got)
	}
}
