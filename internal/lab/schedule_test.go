package lab

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestLab_ScheduleChecksAndTimes(t *testing.T) {
	m, _, _ := setup(t, Config{})
	bad := []Schedule{
		{Name: "two whens", Every: "6h", Daily: "03:00"},
		{Name: "none"},
		{Name: "too often", Every: "1m"},
		{Name: "upload", Build: "upload:0123456789abcdef", Every: "6h"},
		{Name: "push without repo", OnPush: true},
		{Name: "bad level", Every: "6h", Tests: []PlaytestRequest{{Level: "hack"}}},
		{Name: "half window", Every: "6h", From: "01:00"},
	}
	for _, s := range bad {
		if _, err := m.SaveSchedule(s); err == nil {
			t.Fatalf("%s: should be refused", s.Name)
		}
	}
	s, err := m.SaveSchedule(Schedule{Name: "nightly", Daily: "03:00", From: "22:00", To: "06:00", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.Retries != 1 || len(s.Tests) != 1 || s.Tests[0].Level != "basic" {
		t.Fatalf("defaults: %+v", s)
	}
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.Local)
	if n := s.next(at); n.Day() != 19 || n.Hour() != 3 {
		t.Fatalf("next daily: %v", n)
	}
	if !s.inWindow(time.Date(2026, 12, 18, 23, 0, 0, 0, time.Local)) || !s.inWindow(time.Date(2026, 12, 18, 2, 0, 0, 0, time.Local)) || s.inWindow(at) {
		t.Fatal("window over midnight")
	}
	for e, want := range map[string]bool{"": false, "the game keeps closing; stopped the playtest": false, "the game didn't start: x": false,
		"the bot couldn't look at the game: timeout": true, "the model server didn't answer": true} {
		if labFault(e) != want {
			t.Fatalf("labFault(%q) != %v", e, want)
		}
	}
}

func TestLab_ScheduleWaitsWhileTheServerIsBusy(t *testing.T) {
	m, _, _ := setup(t, Config{BusyLoad: 0.8})
	m.load = func() (float64, bool) { return 0.95, true }
	s, err := m.SaveSchedule(Schedule{Name: "often", Every: "1h", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	m.setSchedule(s.ID, func(x *Schedule) { x.NextAt = time.Now().Add(-time.Minute) })
	m.scheduleTick(t.Context(), time.Now())
	got := m.Schedules()[0]
	if !strings.Contains(got.Waiting, "busy") || len(m.ActiveIDs()) != 0 || len(m.Fires(10)) != 0 {
		t.Fatalf("should wait: %+v", got)
	}
}

func TestLab_ScheduleRunsTestsAndTheWatcherPicksFromTheList(t *testing.T) {
	var mu sync.Mutex
	picks := []string{`{"pick":"rerun","why":"the Shop note looks new"}`}
	srv, asked := fakeChat(t, func(model, system, text string) string {
		mu.Lock()
		defer mu.Unlock()
		if strings.Contains(system, "Decide what B.M.O should do next") {
			if !strings.Contains(text, "Offered: done, rerun, more_rounds, advanced, todo") {
				return `{"pick":"done","why":"bad offer list"}`
			}
			p := picks[0]
			if len(picks) > 1 {
				picks = picks[1:]
			}
			return p
		}
		return `{"summary":"ok"}`
	})
	m, _, _ := setup(t, Config{ModelURL: srv.URL + "/v1", WatchModel: "watcher"})
	s, err := m.SaveSchedule(Schedule{Name: "demo", Every: "6h", Enabled: true, Watch: true,
		Tests: []PlaytestRequest{{Level: "basic", Seconds: 3}, {Level: "todo", Todo: "click Start\nclick Nope"}}})
	if err != nil {
		t.Fatal(err)
	}
	m.setSchedule(s.ID, func(x *Schedule) { x.NextAt = time.Now().Add(-time.Minute) })
	m.scheduleTick(t.Context(), time.Now())
	fires := m.Fires(10)
	if len(fires) != 2 {
		t.Fatalf("want the fire and one follow-up, got %d: %+v", len(fires), fires)
	}
	follow, first := fires[0], fires[1]
	if first.Result != "found" || len(first.Tests) != 2 || first.Watch == nil || first.Watch.Pick != "rerun" {
		t.Fatalf("first: %+v", first)
	}
	if steps := strings.Join(first.Tests[1].Steps, "|"); !strings.Contains(steps, "click Start") {
		t.Fatalf("to-do checklist missing: %+v", first.Tests[1])
	}
	if follow.Why != "follow-up: rerun" || follow.Watch != nil {
		t.Fatalf("follow-up (one at most, no watch of its own): %+v", follow)
	}
	if n := len(*asked); n != 1 {
		t.Fatalf("the watcher should be asked once per fire chain, asked %d", n)
	}
	if got := m.Schedules()[0]; got.LastAt.IsZero() || !got.NextAt.After(time.Now().Add(5*time.Hour)) {
		t.Fatalf("schedule times: %+v", got)
	}
	if len(m.ActiveIDs()) != 0 {
		t.Fatal("scheduled runs must be stopped afterwards")
	}

	// A pick off the list is done.
	mu.Lock()
	picks = []string{`{"pick":"rm -rf","why":"chaos"}`}
	mu.Unlock()
	if err := m.FireNow(s.ID); err != nil {
		t.Fatal(err)
	}
	m.scheduleTick(t.Context(), time.Now())
	f := m.Fires(1)[0]
	if f.Why != "by hand" || f.Watch == nil || f.Watch.Pick != "done" || !strings.Contains(f.Watch.Why, "isn't on the list") {
		t.Fatalf("off-list pick: %+v", f)
	}
}
