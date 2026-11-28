package lab

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/governor"
)

// fakeGov answers like bmo-governor: every box is at the normal cap, and its
// state is whatever the test sets.
type fakeGov struct {
	mu       sync.Mutex
	state    string
	maxedFor float64
	set      []governor.Profile
}

func (f *fakeGov) box(id string) governor.Box {
	b := governor.Box{ID: id, CPUs: 10, MemMB: 32768, CPUAvg: 9.8, MemUsedMB: 4000, Profile: governor.Profile{Name: "normal", BaseCPUs: 6, MaxCPUs: 10, BaseMemMB: 16384, MaxMemMB: 32768}}
	b.State, b.MaxedFor = f.state, f.maxedFor
	if b.State == "maxed" {
		b.Maxed = "cpu"
	}
	if n := len(f.set); n > 0 && f.set[n-1].Name == "overdrive" {
		p := f.set[n-1]
		b.Profile, b.CPUs, b.MemMB, b.State = p, p.BaseCPUs, p.BaseMemMB, "ok"
	}
	return b
}

func startFakeGov(t *testing.T) (*governor.Client, *fakeGov) {
	t.Helper()
	f := &fakeGov{state: "ok"}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /boxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(f.box(r.PathValue("id")))
	})
	mux.HandleFunc("PUT /boxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		var p governor.Profile
		_ = json.NewDecoder(r.Body).Decode(&p)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.set = append(f.set, p)
		_ = json.NewEncoder(w).Encode(f.box(r.PathValue("id")))
	})
	sock := filepath.Join(t.TempDir(), "g.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return governor.NewClient(sock), f
}

func gpuStatus(t *testing.T, busy *bool) string {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"gpus":[{"id":"amd1","name":"MI50 #2","util":0,"vram_mib":10,"busy":%t}]}`, *busy)
	}))
	t.Cleanup(s.Close)
	return s.URL
}

func amdConfig(t *testing.T, gov *governor.Client, statusURL string) Config {
	return Config{MaxRuns: 3, GPU: true, GPUKind: "amd", GPUName: "MI50 #2", GPUDevices: []string{"/dev/kfd", "/dev/dri/renderD130"},
		GPUStatusURL: statusURL, AutoGPU: true, AutoGPUAfter: 0, Governor: gov,
		Overdrive: governor.Profile{Name: "overdrive", BaseCPUs: 24, MaxCPUs: 24, BaseMemMB: 65536, MaxMemMB: 65536}}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestLab_MaxedCPURunMovesToGPUAtBase(t *testing.T) {
	gov, fg := startFakeGov(t)
	busy := false
	m, fd, _ := setup(t, amdConfig(t, gov, gpuStatus(t, &busy)))
	r, err := m.Start(StartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the run to be ready", func() bool { x, _ := m.db.GetRun(r.ID); return x.Status == "running" })
	fd.mu.Lock()
	if len(fd.created) != 1 || len(fd.created[0].Devices) != 0 {
		t.Fatalf("a run starts on the CPU, got %+v", fd.created)
	}
	fd.mu.Unlock()

	fg.mu.Lock()
	fg.state, fg.maxedFor = "maxed", 60
	fg.mu.Unlock()
	waitFor(t, "the move to the GPU", func() bool { x, _ := m.db.GetRun(r.ID); return x.GPU == "amd" && x.Status == "running" })

	fd.mu.Lock()
	gpuSpec := fd.created[len(fd.created)-1]
	fd.mu.Unlock()
	if len(gpuSpec.Devices) != 2 || !strings.Contains(strings.Join(gpuSpec.Env, " "), "MESA_VK_WSI_DEBUG=sw") {
		t.Fatalf("the GPU container needs the card and Mesa's present path, got %+v", gpuSpec)
	}
	fg.mu.Lock()
	last := fg.set[len(fg.set)-1]
	fg.mu.Unlock()
	if last.Name != "" {
		t.Fatalf("after the move the run goes back to the default (base) profile, got %+v", last)
	}
	logs, _ := m.db.Logs(r.ID, 0, "", 100)
	found := false
	for _, l := range logs {
		if strings.Contains(l.Text, "Moved the run to the MI50 #2") {
			found = true
		}
	}
	if !found {
		t.Fatal("the move should be explained in the run's log")
	}
}

func TestLab_MaxedRunStaysOnCPUWhenGPUBusy(t *testing.T) {
	gov, fg := startFakeGov(t)
	busy := true
	m, fd, _ := setup(t, amdConfig(t, gov, gpuStatus(t, &busy)))
	r, _ := m.Start(StartRequest{})
	waitFor(t, "the run to be ready", func() bool { x, _ := m.db.GetRun(r.ID); return x.Status == "running" })
	fg.mu.Lock()
	fg.state, fg.maxedFor = "maxed", 60
	fg.mu.Unlock()
	waitFor(t, "a note in the log", func() bool {
		logs, _ := m.db.Logs(r.ID, 0, "warning", 100)
		for _, l := range logs {
			if strings.Contains(l.Text, "busy") {
				return true
			}
		}
		return false
	})
	x, _ := m.db.GetRun(r.ID)
	fd.mu.Lock()
	n := len(fd.created)
	fd.mu.Unlock()
	if x.GPU != "" || n != 1 {
		t.Fatalf("a busy GPU must not take the run, got gpu %q and %d containers", x.GPU, n)
	}
}

func TestLab_ComputeSkillGoesIntoOverdrive(t *testing.T) {
	gov, fg := startFakeGov(t)
	busy := false
	m, _, h := setup(t, amdConfig(t, gov, gpuStatus(t, &busy)))
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{"clientInfo": map[string]any{"name": "test-agent"}})
	if res := c.call("bmo_start_run", map[string]any{"gpu": "cpu"}); res.IsError {
		t.Fatalf("start: %+v", res)
	}
	res := c.call("bmo_compute", map[string]any{"reason": "pathfinding spikes"})
	if res.IsError || !strings.HasPrefix(res.Content[0].Text, "“This does compute!” —BMO") {
		t.Fatalf("overdrive should answer with BMO's line, got %+v", res)
	}
	fg.mu.Lock()
	last := fg.set[len(fg.set)-1]
	fg.mu.Unlock()
	if last.Name != "overdrive" || last.BaseCPUs != 24 || last.MaxMemMB != 65536 {
		t.Fatalf("overdrive profile not set, got %+v", last)
	}
	runs, _ := m.db.ListRuns(5)
	if runs[0].GPU != "amd" {
		t.Fatalf("overdrive takes the GPU too, got %q", runs[0].GPU)
	}
	var out struct {
		Run runView `json:"run"`
	}
	_ = json.Unmarshal(res.StructuredContent, &out)
	if out.Run.Resources == nil || !out.Run.Resources.Overdrive || out.Run.Resources.CPUs != 24 {
		t.Fatalf("the run should show overdrive, got %+v", out.Run.Resources)
	}

	// Only one run in overdrive at a time.
	c2 := &mcpClient{t: t, h: h, token: "secret-token"}
	c2.rpc("initialize", map[string]any{"clientInfo": map[string]any{"name": "other-agent"}})
	c2.call("bmo_start_run", map[string]any{"gpu": "cpu"})
	if res := c2.call("bmo_compute", map[string]any{}); !res.IsError || !strings.Contains(res.Content[0].Text, "already in overdrive") {
		t.Fatalf("a second overdrive must be refused, got %+v", res)
	}

	res = c.call("bmo_compute", map[string]any{"off": true})
	fg.mu.Lock()
	last = fg.set[len(fg.set)-1]
	fg.mu.Unlock()
	if res.IsError || last.Name != "" {
		t.Fatalf("off goes back to the default profile, got %+v / %+v", res, last)
	}
}
