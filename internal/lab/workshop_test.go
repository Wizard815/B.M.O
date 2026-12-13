package lab

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

const wsKey = "bmo-workshop-key-0123456789abcdef"

// fakeWorkshop stands in for Workshop: one workspace, its port proxy in
// front of the fake runner, exec, files and cancel. Every call needs
// B.M.O's Workshop key.
type fakeWorkshop struct {
	mu        sync.Mutex
	spec      map[string]any
	polls     int
	state     string
	files     map[string][]byte
	execs     []string
	cancelled bool
	srv       *httptest.Server
}

func newFakeWorkshop(t *testing.T) *fakeWorkshop {
	f := &fakeWorkshop{state: "queued", files: map[string][]byte{}}
	runner := fakeRunner(t)
	ru, _ := url.Parse(runner.URL)
	rp := httputil.NewSingleHostReverseProxy(ru)
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+wsKey {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"error":"send your Workshop key"}`))
				return
			}
			h(w, r)
		}
	}
	run := func() map[string]any {
		return map[string]any{"run": map[string]any{"id": "w1", "state": f.state, "now_cores": 0.75, "now_memory_mb": 640}, "summary": "B.M.O run " + f.state}
	}
	mux.HandleFunc("POST /api/runs", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		_ = json.NewDecoder(r.Body).Decode(&f.spec)
		_ = json.NewEncoder(w).Encode(run())
	}))
	mux.HandleFunc("GET /api/runs/w1", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.polls++
		if f.state == "queued" && f.polls > 1 {
			f.state = "ready"
		}
		_ = json.NewEncoder(w).Encode(run())
	}))
	mux.HandleFunc("PUT /api/runs/w1/files", auth(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.files[r.URL.Query().Get("path")] = b
		f.mu.Unlock()
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /api/runs/w1/exec", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Command string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		f.execs = append(f.execs, in.Command)
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"exit_code":0,"output":""}`))
	}))
	mux.HandleFunc("POST /api/runs/w1/cancel", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.cancelled, f.state = true, "ended"
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(run())
	}))
	mux.HandleFunc("/api/runs/w1/port/7070/{rest...}", auth(func(w http.ResponseWriter, r *http.Request) {
		r.URL.Path = "/" + r.PathValue("rest")
		r.Header.Del("Authorization")
		rp.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/api/runs/w1/port/6080/{rest...}", auth(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("novnc page at /" + r.PathValue("rest")))
	}))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func setupWorkshop(t *testing.T) (*Manager, *fakeWorkshop, http.Handler) {
	t.Helper()
	f := newFakeWorkshop(t)
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "bmo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := Config{DataDir: dir, RunnerImage: "bmo-runner:test", MaxRuns: 2, Token: "secret-token", CPUs: 2, MemoryMB: 4096,
		MaxLife: time.Hour, FPSCap: 60, Backend: "workshop", WorkshopURL: f.srv.URL + "/", WorkshopKey: wsKey}
	m := NewManager(cfg, db, nil)
	t.Cleanup(func() {
		for _, id := range m.ActiveIDs() {
			_, _ = m.Stop(id, "test over")
		}
	})
	w := &Web{M: m, MCP: &MCPServer{M: m, PublicURL: "http://bmo.test"}, Cfg: cfg}
	return m, f, w.Handler()
}

func TestLab_WorkshopBackendRunsTheRunThere(t *testing.T) {
	m, f, h := setupWorkshop(t)
	m.Recover(context.Background()) // no Docker of its own: must not need one
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{"clientInfo": map[string]string{"name": "hermes"}})

	if res := c.call("bmo_start_run", map[string]any{"gpu": "nvidia"}); !res.IsError {
		t.Fatal("a GPU run was sent to Workshop")
	}
	res := c.call("bmo_start_run", map[string]any{"label": "jump check", "profile": "laptop"})
	if res.IsError {
		t.Fatalf("start: %s", res.Content[0].Text)
	}
	var started struct {
		Run runView `json:"run"`
	}
	_ = json.Unmarshal(res.StructuredContent, &started)
	if started.Run.State != "running" {
		t.Fatalf("not running: %+v", started.Run)
	}
	id := started.Run.ID

	// What B.M.O asked Workshop for: a locked-down workspace from the runner
	// image, network off, the runner's two ports, the run's size.
	f.mu.Lock()
	sp := f.spec
	execs := append([]string{}, f.execs...)
	f.mu.Unlock()
	if sp["image"] != "bmo-runner:test" || sp["keep"] != true || sp["network"] != false || sp["gpu"] != "none" || sp["backend"] != "local" {
		t.Fatalf("spec: %v", sp)
	}
	if sp["session"] != id {
		t.Fatalf("session %v, want the B.M.O run id", sp["session"])
	}
	if sp["cpus"] != 2.0 || sp["memory_mb"] != 4096.0 || sp["title"] != "B.M.O: jump check" || sp["hours"] != 1.0 {
		t.Fatalf("size or title: %v", sp)
	}
	if ports, _ := json.Marshal(sp["ports"]); string(ports) != "[7070,6080]" {
		t.Fatalf("ports %s", ports)
	}
	env, _ := sp["env"].(map[string]any)
	if env["BMO_RUN"] != id || env["BMO_MAX_FPS"] != "60" {
		t.Fatalf("env %v", env)
	}
	if len(execs) != 1 || !strings.Contains(execs[0], "nohup bmo-runner") || strings.Contains(execs[0], "tar -xzf") {
		t.Fatalf("runner start: %q", execs)
	}

	// Tool calls go through Workshop's port proxy with B.M.O's key.
	if r := c.call("run_project", map[string]any{"profiling": true}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	if r := c.call("take_screenshot", map[string]any{}); r.IsError || len(r.Content) != 2 {
		t.Fatalf("screenshot: %+v", r)
	}
	deadline := time.Now().Add(6 * time.Second)
	var r store.Run
	for time.Now().Before(deadline) {
		r, _ = m.db.GetRun(id)
		if r.Samples == 3 && r.Errors == 1 && r.MaxMemMB > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if r.Samples != 3 || r.Errors != 1 || r.Steps != 2 || r.Shots != 1 {
		t.Fatalf("logs/fps/steps: samples %d errors %d steps %d shots %d", r.Samples, r.Errors, r.Steps, r.Shots)
	}
	if r.MaxMemMB != 640 || r.MaxCores != 0.75 {
		t.Fatalf("usage from Workshop: cores %v mem %v", r.MaxCores, r.MaxMemMB)
	}

	// The live view goes through Workshop too; the browser only sees B.M.O.
	req := httptest.NewRequest("GET", "/runs/"+id+"/vnc/vnc.html", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || rec.Body.String() != "novnc page at /vnc.html" {
		t.Fatalf("live view: %d %s", rec.Code, rec.Body.String())
	}

	if r := c.call("bmo_stop_run", nil); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	f.mu.Lock()
	cancelled := f.cancelled
	f.mu.Unlock()
	if r, _ := m.db.GetRun(id); r.Status != "done" || !cancelled {
		t.Fatalf("stop: %s, workspace closed %v", r.Status, cancelled)
	}
}

func TestLab_WorkshopBackendCopiesTheProject(t *testing.T) {
	m, f, _ := setupWorkshop(t)
	src := filepath.Join(t.TempDir(), "src")
	_ = os.MkdirAll(filepath.Join(src, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "project.godot"), []byte("[application]\n"), 0o644)
	_ = os.WriteFile(filepath.Join(src, ".git", "HEAD"), []byte("ref"), 0o644)
	r := store.Run{ID: "r1", Label: "game", CPUs: 1, MemoryMB: 2048}
	_ = m.db.PutRun(r)
	ru, vu, err := m.startWorkshop(context.Background(), r, src)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimRight(f.srv.URL, "/") + "/api/runs/w1/port/"
	if ru != base+"7070" || vu != base+"6080" {
		t.Fatalf("urls %s %s", ru, vu)
	}
	f.mu.Lock()
	pack := f.files[".bmo/project.tgz"]
	execs := f.execs
	f.mu.Unlock()
	zr, err := gzip.NewReader(strings.NewReader(string(pack)))
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	var names []string
	for {
		h, err := tr.Next()
		if err != nil {
			break
		}
		names = append(names, h.Name)
	}
	if strings.Join(names, ",") != "project/,project/project.godot" {
		t.Fatalf("packed %v", names)
	}
	if len(execs) != 1 || !strings.Contains(execs[0], "tar -xzf /work/.bmo/project.tgz -C /work") {
		t.Fatalf("exec %q", execs)
	}
	if got, _ := m.db.GetRun("r1"); got.Container != "workshop:w1" {
		t.Fatalf("container %q", got.Container)
	}
}

func TestLab_WorkshopKeyStaysWithWorkshop(t *testing.T) {
	w := newWorkshopClient("http://workshop:8175", wsKey)
	for u, want := range map[string]bool{
		"http://workshop:8175/api/runs/w1/port/7070/health": true,
		"http://workshop:8176/x":                            false,
		"https://workshop:8175/x":                           false,
		"http://127.0.0.1:32768/health":                     false,
	} {
		p, _ := url.Parse(u)
		if w.owns(p) != want {
			t.Errorf("%s: owns = %v", u, !want)
		}
	}
	var none *workshopClient
	if none.owns(&url.URL{Host: "workshop:8175"}) {
		t.Fatal("no Workshop, no key")
	}
}
