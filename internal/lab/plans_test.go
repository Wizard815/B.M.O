package lab

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// fakeChat is a chat model server; answer gets the model, the system
// prompt and the user text.
func fakeChat(t *testing.T, answer func(model, system, text string) string) (*httptest.Server, *[]string) {
	var mu sync.Mutex
	var asked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Model    string `json:"model"`
			Messages []struct {
				Content json.RawMessage `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &body)
		var system string
		_ = json.Unmarshal(body.Messages[0].Content, &system)
		var parts []map[string]any
		_ = json.Unmarshal(body.Messages[1].Content, &parts)
		text, _ := parts[0]["text"].(string)
		mu.Lock()
		asked = append(asked, body.Model)
		mu.Unlock()
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": answer(body.Model, system, text)}}}})
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, &asked
}

func TestLab_WriteUpCoversTodoPlaytestsAndSaysWhichStepsAreWrong(t *testing.T) {
	var got string
	srv, _ := fakeChat(t, func(model, system, text string) string {
		got = system + "\n---\n" + text
		return `{"summary":"Start worked; Nope isn't a button.","worked":["the Start button"],` +
			`"test_fixes":["step 2: there is no Nope button; click Spawn instead"],` +
			`"notes":[{"kind":"control","severity":"minor","text":"The Shop button does nothing."}]}`
	})
	m, _, _ := setup(t, Config{ModelURL: srv.URL + "/v1", ReportModel: "rep", Record: true})
	id := startRun(t, m)
	p := waitPlaytest(t, m, id, PlaytestRequest{Todo: "click Start\nclick Nope\nshot"})
	if !strings.Contains(got, "a to-do list") || !strings.Contains(got, "click Nope") {
		t.Fatalf("the write-up should get the level and the steps:\n%s", got)
	}
	did := strings.Join(p.Did, "\n")
	for _, want := range []string{"📝 Start worked", "🔧 test: step 2: there is no Nope button", "🎬 Video of this playtest: /api/runs/" + id + "/videos/1"} {
		if !strings.Contains(did, want) {
			t.Fatalf("did lacks %q:\n%s", want, did)
		}
	}
	if b, err := os.ReadFile(m.VideoPath(id, 1)); err != nil || string(b) != "fake mp4 bytes" {
		t.Fatalf("video not copied out: %q %v", b, err)
	}
	notes, _ := m.db.Notes(id)
	found := false
	for _, n := range notes {
		if n.Source == "model" {
			found = true
			if n.Verified || n.Kind != "control" {
				t.Fatalf("model note: %+v", n)
			}
		}
	}
	if !found {
		t.Fatal("no model note")
	}
	if list := m.Playtests(id); len(list) != 1 || list[0].Video == "" || list[0].Level != "todo" {
		t.Fatalf("playtest history: %+v", list)
	}
}

func TestLab_TodoHelperKeepsOnlyLinesThatParse(t *testing.T) {
	var sawScan bool
	srv, _ := fakeChat(t, func(model, system, text string) string {
		sawScan = strings.Contains(text, "Spawn") && strings.Contains(system, "check <node>:<property>")
		return "Sure!\n" + `{"todo":["click Spawn","wait 0.5","check Main:health == 100","os.execute(\"rm -rf /\")","click Settings","hold Right","check Main:score <=|> 0"],"why":"Spawn then check health."}`
	})
	m, _, _ := setup(t, Config{ModelURL: srv.URL + "/v1", HelperModel: "helper"})
	id := startRun(t, m)
	res, err := m.TodoHelp(t.Context(), id, "spawn and check health", "")
	if err != nil {
		t.Fatal(err)
	}
	if !sawScan {
		t.Fatal("the helper should see the scan and the step list")
	}
	if res.Todo != "click Spawn\nwait 0.5\ncheck Main:health == 100\nclick Settings" {
		t.Fatalf("kept: %q", res.Todo)
	}
	if len(res.Dropped) != 3 || !strings.Contains(res.Dropped[0].Line, "os.execute") {
		t.Fatalf("dropped: %+v", res.Dropped)
	}
	if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "Settings") {
		t.Fatalf("warnings: %+v", res.Warnings)
	}
	if _, err := parseTodo(res.Todo); err != nil {
		t.Fatalf("kept lines must parse: %v", err)
	}
}

func TestLab_PlanChecks(t *testing.T) {
	m, _, _ := setup(t, Config{})
	bad := []Plan{
		{Name: "upload", Build: "upload:0123456789abcdef"},
		{Name: "bad level", Tests: []PlaytestRequest{{Level: "hack"}}},
		{Name: "bad ref", Ref: "--upload-pack=x"},
		{Name: "too many", Tests: make([]PlaytestRequest, 7)},
		{Name: "build todo", Build: "https://example.com/game.zip", Tests: []PlaytestRequest{{Level: "todo", Todo: "click Start"}}},
		{Name: "send nowhere", SendTo: []string{"nowhere"}},
	}
	for _, p := range bad {
		if _, err := m.SavePlan(p); err == nil {
			t.Fatalf("%s: should be refused", p.Name)
		}
	}
	p, err := m.SavePlan(Plan{Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if p.Retries != 1 || len(p.Tests) != 1 || p.Tests[0].Level != "basic" {
		t.Fatalf("defaults: %+v", p)
	}
	if _, err := m.SavePlan(Plan{Name: "Demo"}); err == nil {
		t.Fatal("two plans with one name")
	}
	if _, err := m.RunPlan("demo", RunOptions{Ref: "a b"}); err == nil {
		t.Fatal("a ref with a space should be refused")
	}
	for e, want := range map[string]bool{"": false, "the game keeps closing; stopped the playtest": false, "the game didn't start: x": false,
		"the bot couldn't look at the game: timeout": true, "the model server didn't answer": true} {
		if labFault(e) != want {
			t.Fatalf("labFault(%q) != %v", e, want)
		}
	}
}

// waitPlanRun waits until the plan run is over.
func waitPlanRun(t *testing.T, m *Manager, id string) PlanRun {
	t.Helper()
	for i := 0; i < 300; i++ {
		if f, ok := m.PlanRunOf(id); ok && f.Result != "queued" && f.Result != "running" {
			return f
		}
		time.Sleep(50 * time.Millisecond)
	}
	f, _ := m.PlanRunOf(id)
	t.Fatalf("plan run didn't finish: %+v", f)
	return f
}

func TestLab_PlanRunWaitsWhileTheServerIsBusy(t *testing.T) {
	old := planBusyWait
	planBusyWait = 20 * time.Millisecond
	defer func() { planBusyWait = old }()
	m, _, _ := setup(t, Config{BusyLoad: 0.8})
	var mu sync.Mutex
	load := 0.95
	m.load = func() (float64, bool) { mu.Lock(); defer mu.Unlock(); return load, true }
	if _, err := m.SavePlan(Plan{Name: "quick", Tests: []PlaytestRequest{{Level: "basic", Seconds: 3}}}); err != nil {
		t.Fatal(err)
	}
	go m.RunPlans(t.Context())
	f, err := m.RunPlan("quick", RunOptions{By: "ci"})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(150 * time.Millisecond)
	got, _ := m.PlanRunOf(f.ID)
	if !strings.Contains(got.Waiting, "busy") || len(got.Runs) != 0 || len(m.ActiveIDs()) != 0 {
		t.Fatalf("should wait: %+v", got)
	}
	mu.Lock()
	load = 0.1
	mu.Unlock()
	got = waitPlanRun(t, m, f.ID)
	if got.Result != "found" || got.By != "ci" || len(got.Runs) != 1 || got.Waiting != "" {
		t.Fatalf("after waiting: %+v", got)
	}
	if p, _ := m.plan("quick"); p.Last != "found" || p.LastAt.IsZero() {
		t.Fatalf("plan's last result: %+v", p)
	}
}

func TestLab_PlanRunsTestsAndTheWatcherQueuesOneFollowUp(t *testing.T) {
	var mu sync.Mutex
	picks := []string{`{"pick":"rerun","why":"the Shop note looks new"}`}
	srv, asked := fakeChat(t, func(model, system, text string) string {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(system, "Decide what B.M.O should do next") {
			if !strings.Contains(text, "Offered: done, rerun, more_rounds, advanced, todo") {
				return `{"pick":"done","why":"bad offer list"}`
			}
			return picks[0]
		}
		return `{"summary":"ok"}`
	})
	m, _, _ := setup(t, Config{ModelURL: srv.URL + "/v1", WatchModel: "watcher"})
	if _, err := m.SavePlan(Plan{Name: "demo", Watch: true,
		Tests: []PlaytestRequest{{Level: "basic", Seconds: 3}, {Level: "todo", Todo: "click Start\nclick Nope"}}}); err != nil {
		t.Fatal(err)
	}
	go m.RunPlans(t.Context())
	f, err := m.RunPlan("demo", RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	first := waitPlanRun(t, m, f.ID)
	if first.Result != "found" || len(first.Tests) != 2 || first.Watch == nil || first.Watch.Pick != "rerun" || first.FollowUp == "" {
		t.Fatalf("first: %+v", first)
	}
	if steps := strings.Join(first.Tests[1].Steps, "|"); !strings.Contains(steps, "click Start") {
		t.Fatalf("to-do checklist missing: %+v", first.Tests[1])
	}
	if fb := first.Tests[1].Feedback; len(fb) == 0 || !strings.Contains(fb[0].Text+fb[len(fb)-1].Text, "Nope") || fb[0].Repro != "" {
		t.Fatalf("the plan run should carry the to-do test's notes: %+v", first.Tests[1])
	}
	follow := waitPlanRun(t, m, first.FollowUp)
	if follow.Why != "follow-up: rerun" || follow.Watch != nil || follow.By != "watcher" || len(follow.Tests) != 2 {
		t.Fatalf("follow-up (one at most, no watch of its own): %+v", follow)
	}
	if n := len(*asked); n != 1 {
		t.Fatalf("the watcher should be asked once per chain, asked %d", n)
	}
	for i := 0; i < 100 && len(m.ActiveIDs()) > 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if len(m.ActiveIDs()) != 0 {
		t.Fatal("plan runs must stop their runs afterwards")
	}

	// A pick off the list is done.
	mu.Lock()
	picks = []string{`{"pick":"rm -rf","why":"chaos"}`}
	mu.Unlock()
	f, _ = m.RunPlan("demo", RunOptions{})
	got := waitPlanRun(t, m, f.ID)
	if got.Watch == nil || got.Watch.Pick != "done" || !strings.Contains(got.Watch.Why, "isn't on the list") || got.FollowUp != "" {
		t.Fatalf("off-list pick: %+v", got)
	}
}

func TestLab_PlanIsAPresetAndRunPicksTheGame(t *testing.T) {
	m, _, _ := setup(t, Config{RepoHosts: []string{"forge.example"}})
	starters := m.Plans()
	if len(starters) != len(StarterPlans()) {
		t.Fatalf("a new lab starts with the starter presets: %+v", starters)
	}
	for _, p := range starters {
		m.DeletePlan(p.ID)
	}
	if len(m.Plans()) != 0 {
		t.Fatal("deleted starters must not come back")
	}
	if _, err := m.SavePlan(Plan{Name: "steps", Profile: "laptop",
		Tests: []PlaytestRequest{{Level: "basic", Seconds: 5}, {Level: "todo"}}}); err != nil {
		t.Fatalf("a preset may leave the to-do steps for Run: %v", err)
	}
	if _, err := m.RunPlan("steps", RunOptions{Repo: "https://forge.example/me/game.git"}); err == nil || !strings.Contains(err.Error(), "no steps") {
		t.Fatalf("a to-do test with no steps and no helper goal needs steps on Run: %v", err)
	}
	if _, err := m.RunPlan("steps", RunOptions{Repo: "https://elsewhere.example/me/game.git", Todo: "click Start"}); err == nil {
		t.Fatal("Run's repo must pass BMO_REPO_HOSTS too")
	}
	if _, err := m.RunPlan("steps", RunOptions{Repo: "https://forge.example/me/game.git", Todo: "rm -rf /"}); err == nil {
		t.Fatal("Run's steps must parse like any to-do list")
	}
	f, err := m.RunPlan("steps", RunOptions{Repo: "https://forge.example/me/game.git", Ref: "dev", Path: "game", Todo: "click Start"})
	if err != nil {
		t.Fatal(err)
	}
	if f.Game != "https://forge.example/me/game.git @ dev / game" || f.tests[1].Todo != "click Start" {
		t.Fatalf("run: %+v %+v", f, f.tests)
	}
	p, _ := m.plan("steps")
	if p.Tests[1].Todo != "" {
		t.Fatal("Run's steps must not change the saved preset")
	}
	req := p.start("x", RunOptions{Repo: f.Repo, Ref: "dev", Path: "game"})
	if req.Repo != f.Repo || req.Ref != "dev" || req.Path != "game" || req.Profile != "laptop" {
		t.Fatalf("start: %+v", req)
	}
	if req := p.start("x", RunOptions{Build: "https://forge.example/g.zip"}); req.Repo != "" || req.Build == "" {
		t.Fatalf("a build replaces the repo: %+v", req)
	}
	if _, err := m.RunPlan("steps", RunOptions{Build: "https://forge.example/g.zip", Todo: "click Start"}); err == nil {
		t.Fatal("a to-do test needs a Godot project, not a build")
	}
	if _, err := m.SavePlan(Plan{Name: "helper", Tests: []PlaytestRequest{{Level: "todo", HelperGoal: "open every menu"}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.RunPlan("helper", RunOptions{}); err != nil {
		t.Fatalf("a helper goal stands in for steps: %v", err)
	}
}

func TestLab_NoteTaggedOnAVideoKeepsTheTimeAndFrame(t *testing.T) {
	m, _, h := setup(t, Config{})
	id := startRun(t, m)
	_ = os.MkdirAll(filepath.Dir(m.VideoPath(id, 1)), 0o755)
	if err := os.WriteFile(m.VideoPath(id, 1), []byte("mp4"), 0o644); err != nil {
		t.Fatal(err)
	}
	do := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/runs/"+id+"/notes", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	png := base64.StdEncoding.EncodeToString(append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 64)...))
	if rec := do(`{"kind":"glitch","text":"x","video":9,"video_at":3}`); rec.Code != 400 {
		t.Fatalf("a video the run doesn't have: %d", rec.Code)
	}
	if rec := do(`{"kind":"glitch","text":"x","video":1,"video_at":3,"frame":"` + base64.StdEncoding.EncodeToString([]byte("<svg/>")) + `"}`); rec.Code != 400 {
		t.Fatalf("a frame that isn't a PNG: %d", rec.Code)
	}
	rec := do(`{"kind":"glitch","text":"fell through the floor","video":1,"video_at":32.04,"frame":"data:image/png;base64,` + png + `"}`)
	var kept store.Note
	_ = json.Unmarshal(rec.Body.Bytes(), &kept)
	if rec.Code != 200 || kept.Video != 1 || kept.VideoAt != 32 || kept.Shot == 0 {
		t.Fatalf("note: %d %s", rec.Code, rec.Body.String())
	}
	if b, _ := os.ReadFile(m.ShotPath(id, kept.Shot)); !strings.HasPrefix(string(b), "\x89PNG") {
		t.Fatal("the frame should be kept as the note's screenshot")
	}
	notes, _ := m.db.Notes(id)
	if len(notes) != 1 || notes[0].VideoAt != 32 || notes[0].Video != 1 {
		t.Fatalf("stored: %+v", notes)
	}
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{"clientInfo": map[string]string{"name": "hermes"}})
	if r := c.call("bmo_feedback", map[string]any{"run_id": id}); !strings.Contains(r.Content[0].Text, "tagged at 0:32 in video") || !strings.Contains(r.Content[0].Text, "/shots/") {
		t.Fatalf("agents should see the time and the frame: %s", r.Content[0].Text)
	}
}
