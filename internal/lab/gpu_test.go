package lab

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// every makes readings of v every step from start to end.
func every(start, end time.Time, step time.Duration, v float64) []reading {
	var out []reading
	for t := start; !t.After(end); t = t.Add(step) {
		out = append(out, reading{t, v})
	}
	return out
}

func TestLab_GPUVerdict(t *testing.T) {
	g := DefaultGPURule()
	now := time.Unix(10000, 0)
	game := now.Add(-60 * time.Second)
	busy := every(game, now, 2*time.Second, 1.9)
	calm := every(game, now, 2*time.Second, 0.6)
	fast := every(game, now, time.Second/2, 58)
	slow := every(game, now, time.Second/2, 12)

	cases := []struct {
		name      string
		since     time.Time
		cap       int
		compat    bool
		cores     []reading
		fps       []reading
		move      bool
		why       string
		notReason string
	}{
		{"calm and fast", game, 60, false, calm, fast, false, "", ""},
		{"maxed", game, 60, false, busy, fast, true, "CPU maxed (1.9/2 cores)", "fps"},
		{"slow", game, 60, false, calm, slow, true, "fps 12 < 30", "CPU"},
		{"both", game, 60, false, busy, slow, true, "CPU maxed (1.9/2 cores) / fps 12 < 30", ""},
		{"still settling", now.Add(-40 * time.Second), 60, false, busy, slow, false, "", ""},
		{"game not running", time.Time{}, 60, false, busy, slow, false, "", ""},
		{"capped below the minimum", game, 20, false, calm, slow, false, "", ""},
		{"no cap", game, 0, false, calm, slow, true, "fps 12", ""},
		{"compatibility: fps alone doesn't move it", game, 60, true, calm, slow, false, "", ""},
		{"compatibility: maxed still does", game, 60, true, busy, slow, true, "CPU maxed", "fps"},
		{"zero fps ignored", game, 60, false, calm, append(every(game, now, time.Second, 0), every(now.Add(-3*time.Second), now, time.Second/2, 50)...), false, "", ""},
		{"no samples in the window", game, 60, false, calm, every(game, now.Add(-40*time.Second), time.Second, 5), false, "", ""},
		{"old maxed readings don't count", game, 60, false, append(every(game, now.Add(-31*time.Second), 2*time.Second, 2), every(now.Add(-29*time.Second), now, 2*time.Second, 0.5)...), fast, false, "", ""},
	}
	for _, c := range cases {
		move, why := g.verdict(now, c.since, 2, c.cap, c.compat, c.cores, c.fps)
		if move != c.move || !strings.Contains(why, c.why) || (c.notReason != "" && strings.Contains(why, c.notReason)) {
			t.Errorf("%s: move %v why %q", c.name, move, why)
		}
	}
}

func TestLab_ParseRendererAndChoices(t *testing.T) {
	for line, want := range map[string]string{
		"Vulkan 1.3.255 - Forward+ - Using Device #0: AMD - AMD Radeon Graphics (RADV VEGA20)":                                 "Vulkan Forward+ on AMD Radeon Graphics (RADV VEGA20)",
		"OpenGL API 3.3.0 Core Profile Context 23.0.4 - Compatibility - Using Device: Mesa - llvmpipe (LLVM 15.0.7, 256 bits)": "OpenGL Compatibility on llvmpipe (LLVM 15.0.7, 256 bits)",
		"Vulkan 1.3.277 - Forward+ - Using Device #0: NVIDIA - Tesla P4":                                                       "Vulkan Forward+ on Tesla P4",
	} {
		got, ok := parseRenderer(line)
		if !ok || got != want {
			t.Errorf("%q: got %q", line, got)
		}
	}
	if _, ok := parseRenderer("Godot Engine v4.7.2.stable"); ok {
		t.Error("not a device line")
	}
	if !isCompat("OpenGL Compatibility on llvmpipe") || isCompat("Vulkan Forward+ on Tesla P4") || !isSoftware("Vulkan Mobile on llvmpipe (LLVM)") {
		t.Error("compat/software")
	}
	if gpuVendor("mi50") != "amd" || gpuVendor("codebox/mi50") != "amd" || gpuVendor("p4") != "nvidia" || gpuVendor("cpu") != "" {
		t.Error("vendors")
	}
	order, err := ParseOrder(" P4, codebox/mi50 ")
	if err != nil || strings.Join(order, ",") != "p4,codebox/mi50" {
		t.Fatalf("order %v %v", order, err)
	}
	if o, err := ParseOrder("none"); err != nil || o != nil {
		t.Fatalf("none: %v %v", o, err)
	}
	for _, bad := range []string{"a/b/c", "p4; rm -rf /", "../x", "codebox/", "cpu"} {
		if _, err := ParseOrder(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	if e := requestEnv("p4", nil); len(e) != 2 || e[0] != "NVIDIA_DRIVER_CAPABILITIES=graphics,compute,utility" || e[1] != "NVIDIA_VISIBLE_DEVICES=all" {
		t.Errorf("p4 env %v", e)
	}
	if e := requestEnv("mi50", nil); len(e) != 1 || e[0] != "MESA_VK_WSI_DEBUG=sw" {
		t.Errorf("mi50 env %v", e)
	}
	if e := requestEnv("auto", []string{"mi50", "p4"}); len(e) != 1 || !strings.HasPrefix(e[0], "NVIDIA_DRIVER_CAPABILITIES=") {
		t.Errorf("auto env %v", e)
	}
	if e := requestEnv("", nil); e != nil {
		t.Errorf("cpu env %v", e)
	}
}

func TestLab_GPUChoices(t *testing.T) {
	f := newFakeWorkshop(t)
	m, _ := workshopSetup(t, f)
	m.cfg.GPUOrder = []string{"p4", "mi50"}
	m.cfg.CPUNode = "unraid"
	cases := []struct {
		req              StartRequest
		mode, order, cpu string
		err              string
	}{
		{StartRequest{}, "", "p4,mi50", "unraid", ""},
		{StartRequest{GPU: "cpu"}, "cpu", "", "unraid", ""},
		{StartRequest{GPU: "gpu"}, "auto", "p4,mi50", "unraid", ""},
		{StartRequest{GPU: "auto", GPUOrder: []string{"codebox/mi50", "p4"}, CPUNode: "codebox"}, "auto", "codebox/mi50,p4", "codebox", ""},
		{StartRequest{GPU: "Codebox/MI50"}, "codebox/mi50", "", "unraid", ""},
		{StartRequest{GPU: "codebox/cpu"}, "cpu", "", "codebox", ""},
		{StartRequest{GPU: "amd"}, "mi50", "", "unraid", ""},
		{StartRequest{GPU: "nvidia"}, "p4", "", "unraid", ""},
		{StartRequest{GPU: "x/y/z"}, "", "", "", "not a GPU choice"},
		{StartRequest{GPU: "gpu", GPUOrder: []string{"none"}}, "", "", "", "GPU runs are off"},
		{StartRequest{CPUNode: "bad node"}, "", "", "", "cpu_node"},
	}
	for _, c := range cases {
		mode, order, cpu, err := m.resolveGPU(c.req)
		if c.err != "" {
			if err == nil || !strings.Contains(err.Error(), c.err) {
				t.Errorf("%+v: err %v", c.req, err)
			}
			continue
		}
		if err != nil || mode != c.mode || strings.Join(order, ",") != c.order || cpu != c.cpu {
			t.Errorf("%+v: %q %v %q %v", c.req, mode, order, cpu, err)
		}
	}
}

func TestLab_GPURunOnWorkshop(t *testing.T) {
	f := newFakeWorkshop(t)
	f.picks = []string{"mi50"}
	m, h := workshopSetup(t, f)
	m.cfg.GPUOrder = []string{"p4", "mi50"}
	r, err := m.Start(StartRequest{GPU: "gpu", CPUNode: "codebox"})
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
	order, _ := json.Marshal(req["gpu_order"])
	env, _ := req["env"].(map[string]any)
	if req["gpu"] != "auto" || string(order) != `["p4","mi50"]` || req["cpu_node"] != "codebox" || env["NVIDIA_DRIVER_CAPABILITIES"] != "graphics,compute,utility" {
		t.Fatalf("request %v", req)
	}
	if env["NVIDIA_VISIBLE_DEVICES"] != nil {
		t.Fatal("auto must not ask for every NVIDIA card")
	}
	// Workshop picked the MI50: the go-ahead file tells the runner to
	// present through Mesa's CPU copy.
	if len(execs) != 1 || !strings.Contains(execs[0], "'MESA_VK_WSI_DEBUG=sw'") || !strings.Contains(execs[0], "'BMO_GPU_KIND=mi50'") || !strings.HasSuffix(execs[0], "> /work/.bmo-go") {
		t.Fatalf("go-ahead %v", execs)
	}
	if r.GPU != "mi50" || !strings.Contains(r.GPUReason, "mi50 free") {
		t.Fatalf("run %+v", r)
	}
	// The renderer comes from Godot's log.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ = m.db.GetRun(r.ID); r.Renderer != "" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !strings.HasPrefix(r.Renderer, "Vulkan Forward+ on llvmpipe") {
		t.Fatalf("renderer %q", r.Renderer)
	}
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{})
	res := c.call("bmo_run_report", map[string]any{"run_id": r.ID})
	txt := res.Content[0].Text
	if !strings.Contains(txt, `"gpu": "mi50"`) || !strings.Contains(txt, "mi50 free") || !strings.Contains(txt, "the card isn't reaching the run") {
		t.Fatalf("report %s", txt)
	}
}

// liveOf is a run's live state, for tests.
func liveOf(m *Manager, id string) *live {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active[id]
}

// pretendBusy fills a live run with a minute of maxed readings.
func pretendBusy(l *live) {
	now := time.Now()
	l.mu.Lock()
	l.gameSince, l.lastFPS = now.Add(-time.Minute), now
	l.cores = every(now.Add(-time.Minute), now, 2*time.Second, 0.5)
	l.fps = every(now.Add(-time.Minute), now, time.Second/2, 50)
	l.mu.Unlock()
}

func TestLab_CPURunMovesToAFreeGPU(t *testing.T) {
	f := newFakeWorkshop(t)
	f.picks = []string{"", "mi50"}
	m, h := workshopSetup(t, f)
	m.cfg.GPUOrder = []string{"p4", "mi50"}
	m.cfg.GPURule = DefaultGPURule()
	r, _ := m.Start(StartRequest{Profile: "potato"}) // half a core: Workshop's 0.5 cores is maxed
	r, err := m.WaitReady(t.Context(), r.ID, 10*time.Second)
	if err != nil || r.GPU != "" || r.GPUOrder != "p4,mi50" {
		t.Fatalf("%v %+v", err, r)
	}
	// An agent started the game.
	if _, err := m.Call(t.Context(), r.ID, "run_project", json.RawMessage(`{"profiling":true}`), "hermes"); err != nil {
		t.Fatal(err)
	}
	l := liveOf(m, r.ID)
	pretendBusy(l)
	m.checkEscalate(t.Context(), r, l)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ = m.db.GetRun(r.ID); r.Moved != "" && strings.Contains(r.GPUNote, "started again") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if r.GPU != "mi50" || r.Container != "w2" || !strings.HasPrefix(r.Moved, "moved to mi50: CPU maxed (0.5/0.5 cores)") || !r.Active() {
		t.Fatalf("not moved: %+v", r)
	}
	f.mu.Lock()
	cancelled := append([]string{}, f.cancelled...)
	second := f.requests[1]
	f.mu.Unlock()
	if len(cancelled) != 1 || cancelled[0] != "w1" {
		t.Fatalf("the old workspace should close: %v", cancelled)
	}
	if second["gpu"] != "auto" || second["cpus"] != 0.5 {
		t.Fatalf("second request %v", second)
	}
	steps, _ := m.db.Steps(r.ID)
	if len(steps) != 2 || steps[1].Tool != "run_project" || steps[1].By != "bmo" || steps[1].Args != `{"profiling":true}` {
		t.Fatalf("game not started again: %+v", steps)
	}
	// Same run id: agents' calls go to the new workspace.
	if _, err := m.Call(t.Context(), r.ID, "take_screenshot", json.RawMessage(`{}`), "hermes"); err != nil {
		t.Fatal(err)
	}
	// Once per run.
	pretendBusy(l)
	m.checkEscalate(t.Context(), r, l)
	time.Sleep(200 * time.Millisecond)
	f.mu.Lock()
	n := len(f.requests)
	f.mu.Unlock()
	if n != 2 {
		t.Fatalf("moved twice: %d requests", n)
	}
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{})
	txt := c.call("bmo_run_report", map[string]any{"run_id": r.ID}).Content[0].Text
	if !strings.Contains(txt, `"moved": "moved to mi50: CPU maxed`) {
		t.Fatalf("report %s", txt)
	}
}

func TestLab_NoFreeGPUStaysOnCPU(t *testing.T) {
	f := newFakeWorkshop(t)
	f.picks = []string{"", ""}
	m, _ := workshopSetup(t, f)
	m.cfg.GPUOrder = []string{"p4"}
	m.cfg.GPURule = DefaultGPURule()
	r, _ := m.Start(StartRequest{Profile: "potato"})
	r, _ = m.WaitReady(t.Context(), r.ID, 10*time.Second)
	l := liveOf(m, r.ID)
	pretendBusy(l)
	m.checkEscalate(t.Context(), r, l)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ = m.db.GetRun(r.ID); strings.Contains(r.GPUNote, "no free GPU") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if r.GPU != "" || r.Container != "w1" || !strings.Contains(r.GPUNote, "no free GPU: auto: no GPU free (p4 busy), running on CPU; staying on the CPU") {
		t.Fatalf("%+v", r)
	}
	f.mu.Lock()
	cancelled := append([]string{}, f.cancelled...)
	f.mu.Unlock()
	if len(cancelled) != 1 || cancelled[0] != "w2" {
		t.Fatalf("the CPU workspace from the try should close: %v", cancelled)
	}
	// Not again before BMO_GPU_RETRY.
	pretendBusy(l)
	m.checkEscalate(t.Context(), r, l)
	time.Sleep(200 * time.Millisecond)
	f.mu.Lock()
	n := len(f.requests)
	f.mu.Unlock()
	if n != 2 {
		t.Fatalf("asked again too soon: %d", n)
	}

	// With Workshop's GPU list saying all busy, B.M.O doesn't even ask.
	f.mu.Lock()
	f.gpuList = `{"gpus":[{"kind":"p4","where":"local","free":false,"why":"Plex is transcoding"}]}`
	f.mu.Unlock()
	l.mu.Lock()
	l.nextTry = time.Time{}
	l.mu.Unlock()
	pretendBusy(l)
	m.checkEscalate(t.Context(), r, l)
	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r, _ = m.db.GetRun(r.ID); strings.Contains(r.GPUNote, "Plex") {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	f.mu.Lock()
	n = len(f.requests)
	f.mu.Unlock()
	if n != 2 || !strings.Contains(r.GPUNote, "no free GPU: p4: Plex is transcoding") {
		t.Fatalf("%d requests, note %q", n, r.GPUNote)
	}
}
