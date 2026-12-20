package lab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/docker"
	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/store"
)

// fakeRunner stands in for bmo-runner inside a run container.
func fakeRunner(t *testing.T) *httptest.Server {
	png := base64.StdEncoding.EncodeToString([]byte("\x89PNG fake"))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"state":"ready","tools":2}`))
	})
	mux.HandleFunc("GET /tools", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"tools":[{"name":"run_project","description":"run","inputSchema":{"type":"object","properties":{"projectPath":{"type":"string"},"profiling":{"type":"boolean"}},"required":["projectPath"]}},{"name":"take_screenshot","description":"shot","inputSchema":{"type":"object","properties":{}}}]}`))
	})
	mux.HandleFunc("POST /call", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name      string
			Arguments json.RawMessage
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req.Name == "run_script" {
			_ = json.NewEncoder(w).Encode(fakeBot(req.Arguments))
			return
		}
		res := mcp.TextResult(`{"ok":true}`)
		if req.Name == "take_screenshot" {
			res.Content = append(res.Content, mcp.Content{Type: "image", Data: png, MimeType: "image/png"})
		}
		_ = json.NewEncoder(w).Encode(res)
	})
	mux.HandleFunc("POST /video/start", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"recording":true}`))
	})
	mux.HandleFunc("POST /video/stop", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"file":"1.mp4"}`))
	})
	mux.HandleFunc("GET /video/1.mp4", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("fake mp4 bytes"))
	})
	mux.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "0" {
			_, _ = w.Write([]byte(`{"lines":[{"at":1,"src":"godot","text":"SCRIPT ERROR: oops"},{"at":1,"src":"godot","text":"Vulkan 1.4.305 - Forward+ - Using Device #0: Mesa - llvmpipe (LLVM 19.1.7, 256 bits)"},{"at":1,"src":"godot","text":"MCP_ACTION_BOUNDARY 0"}],"next":2}`))
			return
		}
		_, _ = w.Write([]byte(`{"lines":[],"next":2}`))
	})
	mux.HandleFunc("GET /perf", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "0" {
			_, _ = w.Write([]byte(`{"samples":[{"t":0.5,"fps":2,"launch":1},{"t":1.5,"fps":60,"launch":1},{"t":2.0,"fps":40,"launch":1}],"next":3}`))
			return
		}
		_, _ = w.Write([]byte(`{"samples":[],"next":3}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

type fakeDocker struct {
	mu       sync.Mutex
	port     string
	created  []docker.Spec
	removed  []string
	archives [][]byte
	ticks    uint64
}

func (f *fakeDocker) Create(_ context.Context, s docker.Spec) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, s)
	return "c1", nil
}
func (f *fakeDocker) PutArchive(_ context.Context, _ string, _ string, r io.Reader) error {
	b, err := io.ReadAll(r)
	f.mu.Lock()
	f.archives = append(f.archives, b)
	f.mu.Unlock()
	return err
}
func (f *fakeDocker) Start(context.Context, string) error               { return nil }
func (f *fakeDocker) Stop(context.Context, string, time.Duration) error { return nil }
func (f *fakeDocker) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
	return nil
}
func (f *fakeDocker) Inspect(context.Context, string) (docker.State, error) {
	return docker.State{Running: true, Ports: map[string]string{"7070/tcp": f.port, "6080/tcp": f.port}}, nil
}
func (f *fakeDocker) ListByLabel(context.Context, string, string) ([]string, error) { return nil, nil }
func (f *fakeDocker) Stats(context.Context, string) (docker.Usage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ticks++
	// Each reading: half a core used since the last one, 300 MB in use.
	return docker.Usage{CPUTotal: f.ticks * 1e9, SystemCPU: f.ticks * 8e9, OnlineCPUs: 4, MemBytes: 300 << 20}, nil
}

func setup(t *testing.T, cfg Config) (*Manager, *fakeDocker, http.Handler) {
	t.Helper()
	runner := fakeRunner(t)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(runner.URL, "http://"))
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "bmo.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	cfg.DataDir, cfg.RunHost, cfg.RunnerImage = dir, "127.0.0.1", "bmo-runner:test"
	if cfg.MaxRuns == 0 {
		cfg.MaxRuns = 2
	}
	if cfg.Token == "" {
		cfg.Token = "secret-token"
	}
	if cfg.CPUs == 0 {
		cfg.CPUs, cfg.MemoryMB = 2, 4096
	}
	fd := &fakeDocker{port: port}
	m := NewManager(cfg, db, fd)
	t.Cleanup(func() {
		// End live runs before the temp folder goes, so nothing is still writing.
		for _, id := range m.ActiveIDs() {
			_, _ = m.Stop(id, "test over")
		}
		for i := 0; i < 100 && len(m.ActiveIDs()) > 0; i++ {
			time.Sleep(20 * time.Millisecond)
		}
	})
	w := &Web{M: m, MCP: &MCPServer{M: m, PublicURL: "http://bmo.test"}, Cfg: cfg}
	return m, fd, w.Handler()
}

type mcpClient struct {
	t     *testing.T
	h     http.Handler
	token string
	sid   string
	n     int
}

func (c *mcpClient) rpc(method string, params any) (*httptest.ResponseRecorder, mcp.Response) {
	c.n++
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": c.n, "method": method, "params": params})
	req := httptest.NewRequest(http.MethodPost, "/mcp", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.sid != "" {
		req.Header.Set("Mcp-Session-Id", c.sid)
	}
	rec := httptest.NewRecorder()
	c.h.ServeHTTP(rec, req)
	if s := rec.Header().Get("Mcp-Session-Id"); s != "" {
		c.sid = s
	}
	var resp mcp.Response
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec, resp
}

func (c *mcpClient) call(name string, args any) mcp.CallResult {
	_, resp := c.rpc("tools/call", map[string]any{"name": name, "arguments": args})
	if resp.Error != nil {
		c.t.Fatalf("%s: %v", name, resp.Error)
	}
	var res mcp.CallResult
	_ = json.Unmarshal(resp.Result, &res)
	return res
}

func TestLab_MCPNeedsToken(t *testing.T) {
	_, _, h := setup(t, Config{ReadToken: "read-token"})
	for _, tok := range []string{"", "wrong", "read-token"} {
		c := &mcpClient{t: t, h: h, token: tok}
		rec, _ := c.rpc("initialize", map[string]any{})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("token %q: got %d, want 401", tok, rec.Code)
		}
	}
	// The read-only token may list runs but not start one.
	req := httptest.NewRequest(http.MethodGet, "/api/runs", nil)
	req.Header.Set("Authorization", "Bearer read-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Errorf("read token on /api/runs: %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer read-token")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("read token starting a run: %d", rec.Code)
	}
}

func TestLab_ToolsHideProjectPathAndEditor(t *testing.T) {
	_, _, h := setup(t, Config{})
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{"clientInfo": map[string]string{"name": "hermes"}})
	_, resp := c.rpc("tools/list", nil)
	var out struct{ Tools []mcp.Tool }
	_ = json.Unmarshal(resp.Result, &out)
	seen := map[string]bool{}
	for _, tl := range out.Tools {
		seen[tl.Name] = true
		if strings.Contains(string(tl.InputSchema), "projectPath") {
			t.Errorf("%s still asks for projectPath", tl.Name)
		}
		if !strings.HasPrefix(tl.Name, "bmo_") && !strings.Contains(string(tl.InputSchema), "run_id") {
			t.Errorf("%s has no run_id", tl.Name)
		}
	}
	if seen["launch_editor"] || seen["switch_project"] {
		t.Error("editor and project switching should not be offered")
	}
	if !seen["bmo_start_run"] || !seen["run_project"] || !seen["profile_project"] {
		t.Error("missing tools")
	}
}

func TestLab_RunFlowRecordsStepsShotsLogsAndFPS(t *testing.T) {
	m, fd, h := setup(t, Config{})
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{"clientInfo": map[string]string{"name": "hermes"}})

	if res := c.call("take_screenshot", nil); !res.IsError || !strings.Contains(res.Content[0].Text, "bmo_start_run") {
		t.Fatalf("a call with no run should say to start one: %+v", res)
	}
	res := c.call("bmo_start_run", map[string]any{"label": "jump check"})
	if res.IsError {
		t.Fatalf("start: %s", res.Content[0].Text)
	}
	var started struct {
		Run runView `json:"run"`
	}
	_ = json.Unmarshal(res.StructuredContent, &started)
	if started.Run.State != "running" || started.Run.By != "hermes" || !strings.HasPrefix(started.Run.Dashboard, "http://bmo.test/#/runs/") {
		t.Fatalf("bad start: %+v", started.Run)
	}
	spec := fd.created[0]
	if spec.Image != "bmo-runner:test" || spec.Labels["bmo.run"] != started.Run.ID || spec.GPU != "" {
		t.Fatalf("bad container spec: %+v", spec)
	}

	if r := c.call("run_project", map[string]any{"profiling": true, "projectPath": "/etc"}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	if r := c.call("take_screenshot", map[string]any{}); r.IsError || len(r.Content) != 2 {
		t.Fatalf("screenshot not passed through: %+v", r)
	}
	id := started.Run.ID
	shot, err := os.ReadFile(m.ShotPath(id, 1))
	if err != nil || !bytes.HasPrefix(shot, []byte("\x89PNG")) {
		t.Fatalf("screenshot not saved: %v", err)
	}

	// Let the watcher copy logs and samples.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		r, _ := m.db.GetRun(id)
		if r.Samples == 3 && r.Errors == 1 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	r, _ := m.db.GetRun(id)
	if r.Errors != 1 || r.Samples != 3 || r.Steps != 2 || r.Shots != 1 {
		t.Fatalf("roll-up wrong: errors %d samples %d steps %d shots %d", r.Errors, r.Samples, r.Steps, r.Shots)
	}
	if r.AvgFPS != 50 || r.MinFPS != 40 {
		t.Fatalf("the first second should be left out: avg %v min %v", r.AvgFPS, r.MinFPS)
	}
	lines, _ := m.db.Logs(id, 0, "", 10)
	for _, l := range lines {
		if strings.HasPrefix(l.Text, "MCP_") {
			t.Error("bridge marker lines should be dropped")
		}
	}
	steps, _ := m.db.Steps(id)
	if steps[0].By != "hermes" || steps[0].Tool != "run_project" || steps[1].Shot != 1 {
		t.Fatalf("steps wrong: %+v", steps)
	}

	rep := c.call("bmo_run_report", nil)
	if !strings.Contains(rep.Content[0].Text, "SCRIPT ERROR: oops") {
		t.Fatalf("report lacks the error: %s", rep.Content[0].Text)
	}
	if r := c.call("bmo_stop_run", nil); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	r, _ = m.db.GetRun(id)
	if r.Status != "done" || len(fd.removed) == 0 {
		t.Fatalf("stop did not end the run: %s, removed %v", r.Status, fd.removed)
	}
	if res := c.call("take_screenshot", map[string]any{"run_id": id}); !res.IsError {
		t.Fatal("a call to an ended run should fail")
	}
}

func TestLab_RunSlotsAndGPUAreLimited(t *testing.T) {
	m, _, _ := setup(t, Config{MaxRuns: 1})
	if _, err := m.Start(StartRequest{GPU: "nvidia"}); err == nil || !strings.Contains(err.Error(), "BMO_GPU") {
		t.Fatalf("GPU run should need BMO_GPU, got %v", err)
	}
	if _, err := m.Start(StartRequest{}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Start(StartRequest{}); err == nil || !strings.Contains(err.Error(), "slots") {
		t.Fatalf("second run should find no slot, got %v", err)
	}
}

func TestLab_CheckRepo(t *testing.T) {
	m := &Manager{cfg: Config{RepoHosts: []string{"github.com", "forgejo:3000"}}}
	for repo, ok := range map[string]bool{
		"":                                   true,
		"https://github.com/me/game":         true,
		"http://forgejo:3000/me/game.git":    true,
		"https://evil.example/me/game":       false,
		"https://user:pw@github.com/me/game": false,
		"file:///etc":                        false,
		"git@github.com:me/game.git":         false,
		"--upload-pack=touch /tmp/x":         false,
	} {
		if err := m.CheckRepo(repo); (err == nil) != ok {
			t.Errorf("%q: got %v", repo, err)
		}
	}
	if _, err := (&Manager{cfg: Config{MaxRuns: 1}}).Start(StartRequest{Ref: "--upload-pack=x"}); err == nil {
		t.Error("an option-looking ref must be refused")
	}
}

func TestLab_TarDirSkipsGitAndCache(t *testing.T) {
	dir := t.TempDir()
	for _, p := range []string{"project.godot", "main.gd", ".git/config", ".godot/imported/x", "sub/a.tscn"} {
		_ = os.MkdirAll(filepath.Join(dir, filepath.Dir(p)), 0o755)
		_ = os.WriteFile(filepath.Join(dir, p), []byte("x"), 0o644)
	}
	_ = os.Symlink("/etc/passwd", filepath.Join(dir, "link"))
	var buf bytes.Buffer
	if err := tarDir(dir, "project", &buf); err != nil {
		t.Fatal(err)
	}
	s := buf.String()
	for _, want := range []string{"project/project.godot", "project/sub/a.tscn"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %s", want)
		}
	}
	for _, bad := range []string{".git/config", ".godot/imported", "project/link"} {
		if strings.Contains(s, bad) {
			t.Errorf("%s should be left out", bad)
		}
	}
}

func TestLab_HardwareProfilesLimitTheRun(t *testing.T) {
	m, fd, _ := setup(t, Config{CPUs: 2, MemoryMB: 4096, MaxCPUs: 4, MaxMemoryMB: 8192, MaxRuns: 5})
	r, err := m.Start(StartRequest{Profile: "potato", FPSCap: 30})
	if err != nil {
		t.Fatal(err)
	}
	if r.Profile != "potato" || r.CPUs != 0.5 || r.MemoryMB != 1024 || r.FPSCap != 30 {
		t.Fatalf("potato run: %+v", r)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		fd.mu.Lock()
		n := len(fd.created)
		fd.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	fd.mu.Lock()
	spec := fd.created[0]
	fd.mu.Unlock()
	if spec.CPUs != 0.5 || spec.MemoryMB != 1024 {
		t.Fatalf("container not limited: %+v", spec)
	}
	found := false
	for _, e := range spec.Env {
		found = found || e == "BMO_MAX_FPS=30"
	}
	if !found {
		t.Fatalf("frame cap not passed to the runner: %v", spec.Env)
	}
	r, err = m.Start(StartRequest{Profile: "laptop", CPUs: 1.5})
	if err != nil || r.Profile != "custom" || r.CPUs != 1.5 || r.MemoryMB != 4096 {
		t.Fatalf("override: %+v %v", r, err)
	}
	for _, bad := range []StartRequest{{Profile: "supercomputer"}, {CPUs: 16}, {CPUs: 0.1}, {MemoryMB: 100}, {MemoryMB: 99999}, {FPSCap: -2}, {FPSCap: 1001}} {
		if _, err := m.Start(bad); err == nil {
			t.Errorf("%+v should be refused", bad)
		}
	}
}

func TestLab_RunsGiveWayToTheServer(t *testing.T) {
	m, fd, _ := setup(t, Config{MaxRuns: 5, TotalCPUs: 3, TotalMemoryMB: 6144, FPSCap: 60})
	r, err := m.Start(StartRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if r.FPSCap != 60 {
		t.Fatalf("runs without fps_cap should get the lab's cap, got %d", r.FPSCap)
	}
	if _, err := m.Start(StartRequest{Profile: "laptop"}); err == nil || !strings.Contains(err.Error(), "BMO_TOTAL_CPUS") {
		t.Fatalf("2 more cores on a 3-core budget with 2 used should be refused, got %v", err)
	}
	if _, err := m.Start(StartRequest{CPUs: 1, MemoryMB: 4096}); err == nil || !strings.Contains(err.Error(), "BMO_TOTAL_MEMORY_MB") {
		t.Fatalf("memory over the budget should be refused, got %v", err)
	}
	r2, err := m.Start(StartRequest{Profile: "potato", FPSCap: -1})
	if err != nil {
		t.Fatalf("a potato run fits the budget: %v", err)
	}
	if r2.FPSCap != 0 {
		t.Fatalf("fps_cap -1 should mean no cap, got %d", r2.FPSCap)
	}
	b := m.Budget()
	if b["used_cpus"].(float64) != 2.5 || b["used_memory_mb"].(int64) != 5120 {
		t.Fatalf("budget: %v", b)
	}

	m.cfg.BusyLoad = 0.8
	m.load = func() (float64, bool) { return 1.3, true }
	if _, err := m.Start(StartRequest{Profile: "potato"}); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("a busy server should refuse new runs, got %v", err)
	}
	m.load = func() (float64, bool) { return 0.2, true }
	if _, err := m.Start(StartRequest{CPUs: 0.25, MemoryMB: 512}); err != nil {
		t.Fatalf("a quiet server should take the run: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		fd.mu.Lock()
		n := len(fd.created)
		fd.mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	fd.mu.Lock()
	defer fd.mu.Unlock()
	if len(fd.created) == 0 {
		t.Fatal("no run container created")
	}
	for _, s := range fd.created {
		if s.CPUShares == 0 || s.CPUShares >= 1024 || s.OOMScoreAdj <= 0 {
			t.Errorf("runs should have low CPU weight and be killed first: %+v", s)
		}
	}
}

func TestLab_UsageIsRecorded(t *testing.T) {
	m, _, h := setup(t, Config{CPUs: 2, MemoryMB: 4096})
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{})
	res := c.call("bmo_start_run", map[string]any{"profile": "laptop"})
	var started struct {
		Run runView `json:"run"`
	}
	_ = json.Unmarshal(res.StructuredContent, &started)
	if !strings.HasPrefix(started.Run.Hardware, "laptop: 2 cores, 4096 MB") {
		t.Fatalf("hardware: %q", started.Run.Hardware)
	}
	deadline := time.Now().Add(8 * time.Second)
	var r store.Run
	for time.Now().Before(deadline) {
		r, _ = m.db.GetRun(started.Run.ID)
		if r.MaxMemMB > 0 {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if r.MaxMemMB != 300 || r.MaxCores != 0.5 {
		t.Fatalf("usage roll-up: cores %v mem %v", r.MaxCores, r.MaxMemMB)
	}
	rep := c.call("bmo_run_report", nil)
	if !strings.Contains(rep.Content[0].Text, `"peak_mb": 300`) {
		t.Fatalf("report lacks memory: %s", rep.Content[0].Text)
	}
}
