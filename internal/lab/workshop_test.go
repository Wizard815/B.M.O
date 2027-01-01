package lab

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

const wsKey = "bmo-workshop-key-0123456789abcdef"

// fakeWorkshop stands in for Workshop: it takes B.M.O's workspace request,
// gets it ready, takes files and commands, and passes port 7070 to a fake
// runner the way Workshop's port proxy does (the key stays with Workshop).
type fakeWorkshop struct {
	mu        sync.Mutex
	srv       *httptest.Server
	requests  []map[string]any
	files     map[string][]byte
	execs     []string
	cancelled []string
	polls     int
	state     string
	runnerKey []string // Authorization headers the runner saw
	vncAuth   []string
	leftOver  string          // an open workspace from before a restart
	picks     []string        // GPU Workshop picks for each new workspace, in turn ("" = CPU)
	ended     map[string]bool // closed workspaces
	gpuList   string          // GET /api/gpus answer; "" = 404
}

func newFakeWorkshop(t *testing.T) *fakeWorkshop {
	f := &fakeWorkshop{files: map[string][]byte{}, state: "queued", ended: map[string]bool{}}
	runner := fakeRunner(t)
	ru, _ := url.Parse(runner.URL)
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+wsKey {
				w.WriteHeader(401)
				_, _ = w.Write([]byte(`{"error":"send Authorization: Bearer <your Workshop key>"}`))
				return
			}
			h(w, r)
		}
	}
	run := func(id, state string) map[string]any {
		x := map[string]any{"id": id, "state": state, "cores_now": 0.5, "memory_mb_now": 300.0}
		var n int
		_, _ = fmt.Sscanf(id, "w%d", &n)
		if n > 0 && n <= len(f.picks) && f.picks[n-1] != "" {
			x["spec"] = map[string]any{"gpu": f.picks[n-1]}
			x["gpu_reason"] = "auto: " + f.picks[n-1] + " free (util 0%)"
		} else if n > 0 && n <= len(f.picks) {
			x["gpu_reason"] = "auto: no GPU free (p4 busy), running on CPU"
		}
		return map[string]any{"run": x, "log_tail": "== workshop: ready\n"}
	}
	mux.HandleFunc("POST /api/runs", auth(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		f.requests = append(f.requests, in)
		id := fmt.Sprintf("w%d", len(f.requests))
		x := run(id, "queued")
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(x)
	}))
	mux.HandleFunc("GET /api/gpus", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.gpuList == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(f.gpuList))
	}))
	mux.HandleFunc("GET /api/runs", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		runs := []map[string]any{{"id": "done1", "state": "ended"}}
		if f.leftOver != "" {
			runs = append(runs, map[string]any{"id": f.leftOver, "state": "ready"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"runs": runs})
	}))
	mux.HandleFunc("GET /api/runs/{id}", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.polls++
		if f.polls > 1 && f.state == "queued" {
			f.state = "ready"
		}
		st := f.state
		if f.ended[r.PathValue("id")] {
			st = "ended"
		}
		x := run(r.PathValue("id"), st)
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(x)
	}))
	mux.HandleFunc("PUT /api/runs/{id}/files", auth(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.files[r.URL.Query().Get("path")] = b
		f.mu.Unlock()
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /api/runs/{id}/exec", auth(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Command string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		f.mu.Lock()
		f.execs = append(f.execs, in.Command)
		f.mu.Unlock()
		_, _ = w.Write([]byte(`{"exit_code":0,"output":""}`))
	}))
	mux.HandleFunc("POST /api/runs/{id}/cancel", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.cancelled = append(f.cancelled, r.PathValue("id"))
		f.ended[r.PathValue("id")] = true
		x := run(r.PathValue("id"), "ended")
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(x)
	}))
	mux.HandleFunc("/api/runs/{id}/port/7070/{rest...}", auth(func(w http.ResponseWriter, r *http.Request) {
		p := &httputil.ReverseProxy{Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(ru)
			pr.Out.URL.Path = "/" + r.PathValue("rest")
			pr.Out.Header.Del("Authorization")
		}}
		p.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/api/runs/{id}/port/6080/{rest...}", auth(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.vncAuth = append(f.vncAuth, r.Header.Get("Cookie"))
		f.mu.Unlock()
		w.Header().Set("X-Frame-Options", "DENY")
		_, _ = w.Write([]byte("novnc " + r.PathValue("rest")))
	}))
	// What the runner sees: never Workshop's key.
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func workshopSetup(t *testing.T, f *fakeWorkshop) (*Manager, http.Handler) {
	t.Helper()
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "bmo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg := Config{DataDir: dir, RunnerImage: "bmo-runner:4.7.2", MaxRuns: 2, Token: "secret-token", CPUs: 2, MemoryMB: 4096,
		MaxLife: time.Hour, WorkshopURL: f.srv.URL + "/", WorkshopKey: wsKey, FPSCap: 60}
	m := NewManager(cfg, db, nil)
	t.Cleanup(func() {
		for _, id := range m.ActiveIDs() {
			_, _ = m.Stop(id, "test over")
		}
		for i := 0; i < 100 && len(m.ActiveIDs()) > 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
	})
	return m, (&Web{M: m, MCP: &MCPServer{M: m, PublicURL: "http://bmo.test"}, Cfg: cfg}).Handler()
}

func TestLab_RunsGoToWorkshop(t *testing.T) {
	f := newFakeWorkshop(t)
	m, h := workshopSetup(t, f)
	if m.RunsOn() != "workshop" || m.Budget()["runs_on"] != "workshop" {
		t.Fatalf("runs on %s", m.RunsOn())
	}
	r, err := m.Start(StartRequest{Label: "jump check", Profile: "laptop", By: "hermes"})
	if err != nil {
		t.Fatal(err)
	}
	if r, err = m.WaitReady(t.Context(), r.ID, 10*time.Second); err != nil || r.Status != "running" {
		t.Fatalf("not running: %v %+v", err, r)
	}

	f.mu.Lock()
	req := f.requests[0]
	execs := append([]string{}, f.execs...)
	f.mu.Unlock()
	env, _ := req["env"].(map[string]any)
	ports, _ := json.Marshal(req["ports"])
	if req["image"] != "bmo-runner:4.7.2" || req["keep"] != true || req["network"] != false || req["gpu"] != "none" ||
		req["cpus"] != 2.0 || req["memory_mb"] != 4096.0 || string(ports) != "[7070,6080]" || req["hours"] != 1.3 {
		t.Fatalf("workspace request: %v", req)
	}
	if env["BMO_RUN"] != r.ID || env["BMO_WAIT_PROJECT"] != "1" || env["BMO_MAX_FPS"] != "60" || !strings.Contains(req["setup"].(string), "bmo-runner &") {
		t.Fatalf("env/setup: %v %v", env, req["setup"])
	}
	if !strings.Contains(req["title"].(string), "B.M.O: jump check") {
		t.Fatalf("title %v", req["title"])
	}
	// The demo game: nothing to copy, just the go-ahead.
	if len(execs) != 1 || execs[0] != "touch /work/.bmo-go" {
		t.Fatalf("execs %v", execs)
	}

	// Tool calls reach the runner through Workshop's port proxy.
	raw, err := m.Call(t.Context(), r.ID, "take_screenshot", json.RawMessage(`{}`), "hermes")
	if err != nil || !strings.Contains(string(raw), "image/png") {
		t.Fatalf("call: %v %s", err, raw)
	}
	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		x, _ := m.db.GetRun(r.ID)
		u, _ := m.db.UsageAfter(r.ID, 0, 100)
		if x.Samples == 3 && x.Errors == 1 && len(u) > 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	x, _ := m.db.GetRun(r.ID)
	u, _ := m.db.UsageAfter(r.ID, 0, 100)
	if x.Samples != 3 || x.Errors != 1 || x.Steps != 1 || x.Shots != 1 || len(u) == 0 || u[0].MemMB != 300 {
		t.Fatalf("logs, frame rates, steps or usage not copied: %+v usage %v", x, u)
	}

	// The live view goes through Workshop with B.M.O's key, never the
	// browser's cookie, and Workshop's frame header doesn't block the dashboard.
	req2 := httptest.NewRequest("GET", "/runs/"+r.ID+"/vnc/vnc.html", nil)
	req2.Header.Set("Authorization", "Bearer secret-token")
	req2.Header.Set("Cookie", "bmo_session=abc")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req2)
	if rec.Code != 200 || rec.Body.String() != "novnc vnc.html" || rec.Header().Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("live view: %d %q frame %q", rec.Code, rec.Body.String(), rec.Header().Get("X-Frame-Options"))
	}
	f.mu.Lock()
	if f.vncAuth[0] != "" {
		t.Fatalf("browser cookie passed to Workshop: %q", f.vncAuth[0])
	}
	f.mu.Unlock()

	if _, err := m.Stop(r.ID, "done testing"); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cancelled) == 0 || f.cancelled[0] != "w1" {
		t.Fatalf("stop didn't close the workspace: %v", f.cancelled)
	}
}

func TestLab_WorkshopEndingTheRunEndsIt(t *testing.T) {
	f := newFakeWorkshop(t)
	m, _ := workshopSetup(t, f)
	r, _ := m.Start(StartRequest{})
	if _, err := m.WaitReady(t.Context(), r.ID, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	f.state = "ended"
	f.mu.Unlock()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if x, _ := m.db.GetRun(r.ID); !x.Active() {
			if !strings.Contains(x.Phase, "Workshop ended the run") {
				t.Fatalf("reason: %q", x.Phase)
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("B.M.O didn't notice Workshop ended the run")
}

func TestLab_WorkshopRefusesWithoutKeyAndGPU(t *testing.T) {
	f := newFakeWorkshop(t)
	m, _ := workshopSetup(t, f)
	if _, err := m.Start(StartRequest{GPU: "gpu"}); err == nil || !strings.Contains(err.Error(), "BMO_GPU_ORDER") {
		t.Fatalf("gpu run with no GPU order: %v", err)
	}
	m.cfg.WorkshopKey = "wrong"
	m.host = newWorkshopHost(m.cfg)
	r, _ := m.Start(StartRequest{})
	_, err := m.WaitReady(t.Context(), r.ID, 5*time.Second)
	if err == nil || !strings.Contains(err.Error(), "WORKSHOP_KEY_BMO") {
		t.Fatalf("wrong key: %v", err)
	}
}

func TestLab_WorkshopSweepsLeftOverRuns(t *testing.T) {
	f := newFakeWorkshop(t)
	f.leftOver = "old1"
	m, _ := workshopSetup(t, f)
	m.Recover(t.Context())
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cancelled) != 1 || f.cancelled[0] != "old1" {
		t.Fatalf("cancelled %v, want the left-over workspace only", f.cancelled)
	}
}

func TestLab_NoSweepLeavesRunsAlone(t *testing.T) {
	f := newFakeWorkshop(t)
	f.leftOver = "old1"
	m, _ := workshopSetup(t, f)
	m.cfg.NoSweep = true
	m.Recover(t.Context())
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cancelled) != 0 {
		t.Fatalf("cancelled %v, want nothing", f.cancelled)
	}
}

func TestLab_WorkshopCopiesProjectInPieces(t *testing.T) {
	f := newFakeWorkshop(t)
	f.state = "ready"
	m, _ := workshopSetup(t, f)
	old := projectChunk
	projectChunk = 1000
	defer func() { projectChunk = old }()

	src := filepath.Join(t.TempDir(), "src")
	big := bytes.Repeat([]byte("level data that doesn't pack small "), 1)
	noise := make([]byte, 5000)
	_, _ = rand.Read(noise) // doesn't pack small
	_ = os.MkdirAll(filepath.Join(src, ".git"), 0o755)
	_ = os.WriteFile(filepath.Join(src, "project.godot"), big, 0o644)
	_ = os.WriteFile(filepath.Join(src, "noise.bin"), noise, 0o644)
	_ = os.WriteFile(filepath.Join(src, ".git", "HEAD"), []byte("x"), 0o644)
	h := m.host.(*workshopHost)
	var made string
	p, err := h.Place(t.Context(), PlaceRequest{Run: store.Run{ID: "r1", Label: "game", CPUs: 1, MemoryMB: 1024}, Src: src, Made: func(s string) { made = s }, Phase: func(string) {}})
	if err != nil {
		t.Fatal(err)
	}
	if made != "w1" || p.RunnerURL != f.srv.URL+"/api/runs/w1/port/7070" || p.VNCURL != f.srv.URL+"/api/runs/w1/port/6080" {
		t.Fatalf("placed %+v made %q", p, made)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var names []string
	for k := range f.files {
		names = append(names, k)
	}
	sort.Strings(names)
	if len(names) < 3 || names[0] != ".bmo/project.tgz.000" {
		t.Fatalf("pieces %v", names)
	}
	var all bytes.Buffer
	for _, n := range names {
		all.Write(f.files[n])
	}
	zr, err := gzip.NewReader(&all)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(zr)
	got := map[string]int64{}
	for {
		hd, err := tr.Next()
		if err != nil {
			break
		}
		got[hd.Name] = hd.Size
	}
	if got["project/noise.bin"] != 5000 || got["project/project.godot"] != int64(len(big)) {
		t.Fatalf("project in the pieces: %v", got)
	}
	if _, ok := got["project/.git/HEAD"]; ok {
		t.Fatal(".git went to Workshop")
	}
	if len(f.execs) != 1 || !strings.Contains(f.execs[0], "cat /work/.bmo/project.tgz.* | tar -xzf - -C /work") || !strings.HasSuffix(f.execs[0], "touch /work/.bmo-go") {
		t.Fatalf("unpack command %v", f.execs)
	}
}
