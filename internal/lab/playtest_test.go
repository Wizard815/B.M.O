package lab

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/store"
)

var jobRe = regexp.MustCompile(`const JOB := "(\w+)"`)
var cfgRe = regexp.MustCompile(`const CONFIG_JSON := (".*")\n`)
var srcRe = regexp.MustCompile(`const SOURCE := (".*")\n`)

// fakeBot answers run_script the way playtest_bot.gd does in the demo game.
func fakeBot(raw json.RawMessage) mcp.CallResult {
	var args struct{ Script string }
	_ = json.Unmarshal(raw, &args)
	job := ""
	if m := jobRe.FindStringSubmatch(args.Script); m != nil {
		job = m[1]
	}
	var cfgText, src string
	if m := cfgRe.FindStringSubmatch(args.Script); m != nil {
		_ = json.Unmarshal([]byte(m[1]), &cfgText)
	}
	if m := srcRe.FindStringSubmatch(args.Script); m != nil {
		_ = json.Unmarshal([]byte(m[1]), &src)
	}
	cfg := map[string]any{}
	_ = json.Unmarshal([]byte(cfgText), &cfg)
	var out any
	switch job {
	case "scan":
		scan := map[string]any{
			"buttons": []any{
				map[string]any{"path": "/root/Main/UI/Spawn", "name": "UI/Spawn", "text": "Spawn", "wired": true},
				map[string]any{"path": "/root/Main/UI/Shop", "name": "UI/Shop", "text": "Shop", "wired": false},
				map[string]any{"path": "/root/Main/UI/Quit", "name": "UI/Quit", "text": "Quit", "wired": true},
				map[string]any{"path": "/root/Main/UI/Buy", "name": "UI/Buy", "text": "Buy", "wired": true},
			},
			"player": map[string]any{"path": "/root/Main/Player", "name": "Player", "dim": 2},
			"health": []any{map[string]any{"path": "/root/Main", "name": "Main", "prop": "health", "value": 100, "max": 100}},
			"issues": []any{},
			"tests":  []any{"res://bmo/tests/shop.gd"},
		}
		if cfg["deep"] == true {
			scan["issues"] = []any{map[string]any{"kind": "animation", "text": "animation \"wave\" (Hands/AnimationPlayer) moves Finger, which doesn't exist", "where": "/root/Main/Hands/AnimationPlayer"}}
		}
		out = scan
	case "click":
		switch cfg["button"] {
		case "/root/Main/UI/Quit":
			panic("the bot must never press Quit")
		case "/root/Main/UI/Shop":
			out = map[string]any{"found": true, "pressed": true, "wired": false}
		case "/root/Main/UI/Buy":
			out = map[string]any{"found": true, "pressed": false, "wired": true, "covered_by": "UI/Banner"}
		default:
			out = map[string]any{"found": true, "pressed": true, "wired": true}
		}
	case "move":
		out = map[string]any{"player": "/root/Main/Player", "name": "Player", "dim": 2, "moves": map[string]any{
			"left": map[string]any{"dist": 30}, "right": map[string]any{"dist": 190}, "up": map[string]any{"dist": 190}, "down": map[string]any{"dist": 190}}}
	case "mash":
		out = map[string]any{"inputs": 12, "seconds": cfg["seconds"], "deaths": []any{map[string]any{"t": 2, "how": "health reached 0"}},
			"issues": []any{map[string]any{"kind": "glitch", "text": "the player went far off the map (y = 30000) while pressing Down", "where": "/root/Main/Player",
				"trace": []any{map[string]any{"t": 1.5, "key": "Down", "down": true}, map[string]any{"t": 1.9, "click_at": []any{10, 20}}, map[string]any{"t": 2.5, "key": "Down", "down": false}}}}}
	case "user":
		notes := []any{}
		if strings.Contains(src, "Nope") {
			notes = append(notes, map[string]any{"kind": "control", "text": "step 2 (click Nope): there is no button called \"Nope\" on screen"})
		}
		if cfg["file"] == "res://bmo/tests/shop.gd" {
			notes = append(notes, map[string]any{"kind": "numbers", "text": "the shop took 60 gold for a 50 gold sword"})
		}
		if strings.Contains(src, "Preset: top-down") {
			notes = append(notes, map[string]any{"kind": "glitch", "text": "walking a square ended 300 px from the start"})
		}
		if cfg["optional"] == true && src == "" && cfg["file"] != "res://bmo/tests/shop.gd" {
			out = map[string]any{"skipped": true, "notes": notes}
		} else {
			out = map[string]any{"done": true, "notes": notes}
		}
	case "vstart":
		out = map[string]any{"game": "BMO Demo", "buttons": 2, "frame": "ZnJhbWUw", "controls": []any{
			map[string]any{"action": "jump", "keys": []any{"Space", "W"}}, map[string]any{"action": "ui_cancel", "keys": []any{"Escape"}}}}
	case "vstep":
		visionSteps.Lock()
		visionSteps.got = append(visionSteps.got, cfg)
		n := len(visionSteps.got)
		visionSteps.Unlock()
		issues := []any{}
		if n == 3 {
			issues = append(issues, map[string]any{"kind": "glitch", "text": "the player went through Wall (clipped through a wall) while pressing Right", "where": "Wall"})
		}
		out = map[string]any{"frame": "ZnJhbWU" + itoa(n), "issues": issues, "deaths": 0}
	case "vstop":
		out = map[string]any{"ok": true}
	default:
		return mcp.ErrorResult("unknown job")
	}
	b, _ := json.Marshal(map[string]any{"result": out})
	return mcp.TextResult(string(b))
}

func init() { pause = 50 * time.Millisecond }

var visionSteps struct {
	sync.Mutex
	got []map[string]any
}

func startRun(t *testing.T, m *Manager) string {
	t.Helper()
	r, err := m.Start(StartRequest{Label: "playtest"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.WaitReady(t.Context(), r.ID, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	return r.ID
}

func waitPlaytest(t *testing.T, m *Manager, id string, req PlaytestRequest) PlaytestStatus {
	t.Helper()
	done, err := m.StartPlaytest(id, req, "test")
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("playtest did not finish")
	}
	p, _ := m.PlaytestOf(id)
	if p.State != "done" {
		t.Fatalf("playtest %s: %s %v", p.State, p.Error, p.Did)
	}
	return p
}

func noteKinds(t *testing.T, m *Manager, id string) map[string][]store.Note {
	notes, err := m.db.Notes(id)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]store.Note{}
	for _, n := range notes {
		out[n.Kind] = append(out[n.Kind], n)
	}
	return out
}

func TestLab_PlaytestBasicPressesButtonsAndMashes(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	p := waitPlaytest(t, m, id, PlaytestRequest{Level: "basic", Seconds: 3})
	k := noteKinds(t, m, id)
	if len(k["control"]) != 2 || !strings.Contains(k["control"][0].Text+k["control"][1].Text, "Shop") || !strings.Contains(k["control"][0].Text+k["control"][1].Text, "UI/Banner is on top of it") {
		t.Fatalf("dead and covered buttons should be noted: %+v", k["control"])
	}
	if len(k["too_hard"]) != 1 || !strings.Contains(k["too_hard"][0].Text, "died after 2 s") {
		t.Fatalf("an early death should be noted: %+v", k["too_hard"])
	}
	if len(k["glitch"]) != 1 || k["glitch"][0].Shot == 0 {
		t.Fatalf("a glitch while mashing should be noted with a screenshot: %+v", k["glitch"])
	}
	if len(k["animation"]) != 0 || len(k["cramped"]) != 0 {
		t.Fatal("deep checks are for the advanced level")
	}
	if p.Found < 4 || len(p.Did) == 0 {
		t.Fatalf("status: %+v", p)
	}
	steps, _ := m.db.Steps(id)
	if steps[0].Tool != "stop_project" || steps[1].Tool != "run_project" || steps[1].By != "bmo-bot basic" {
		t.Fatalf("the bot should restart the game first, as itself: %+v", steps[:2])
	}
	// The same bugs found again are not filed twice.
	before, _ := m.db.Notes(id)
	waitPlaytest(t, m, id, PlaytestRequest{Level: "basic", Seconds: 3})
	after, _ := m.db.Notes(id)
	if len(after) != len(before) {
		t.Fatalf("a second playtest filed the same notes again: %d then %d", len(before), len(after))
	}
	r, _ := m.db.GetRun(id)
	if r.Notes != len(after) {
		t.Fatalf("run note count %d, notes %d", r.Notes, len(after))
	}
}

func TestLab_PlaytestAdvancedFindsAnimationsAndCrampedSpots(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	waitPlaytest(t, m, id, PlaytestRequest{Level: "advanced", Seconds: 3})
	k := noteKinds(t, m, id)
	if len(k["animation"]) != 1 || !strings.Contains(k["animation"][0].Text, "Finger") {
		t.Fatalf("broken animation track not noted: %+v", k["animation"])
	}
	if len(k["cramped"]) != 1 || !strings.Contains(k["cramped"][0].Text, "only 30 px left") {
		t.Fatalf("cramped start not noted: %+v", k["cramped"])
	}
}

func TestLab_PlaytestOneAtATimeAndOnlyLiveRuns(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	if _, err := m.StartPlaytest(id, PlaytestRequest{Level: "jump"}, "t"); err == nil {
		t.Fatal("unknown level accepted")
	}
	if _, err := m.StartPlaytest(id, PlaytestRequest{Seconds: 1000}, "t"); err == nil {
		t.Fatal("too long a mash accepted")
	}
	done, err := m.StartPlaytest(id, PlaytestRequest{Seconds: 3}, "t")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.StartPlaytest(id, PlaytestRequest{Seconds: 3}, "t"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("two playtests at once: %v", err)
	}
	<-done
	_, _ = m.Stop(id, "over")
	if _, err := m.StartPlaytest(id, PlaytestRequest{}, "t"); err == nil {
		t.Fatal("playtest on an ended run accepted")
	}
}

func TestLab_TodoListParses(t *testing.T) {
	steps, err := parseTodo("# warm up\n- [ ] click Start\n2. hold Right 2s\n* press \"jump\"\nsee \"Level 1\"\ncheck Player:health == 100\ncheck HUD/Ammo:text = \"12\"\nclick at 10 20\nmash 5\nshot\n")
	if err != nil {
		t.Fatal(err)
	}
	if len(steps) != 9 {
		t.Fatalf("got %d steps", len(steps))
	}
	if !strings.Contains(steps[0].Src, `await bot.click("Start")`) || !strings.Contains(steps[0].Src, `bot.step("step 1 (click Start)")`) {
		t.Fatalf("click: %s", steps[0].Src)
	}
	if !strings.Contains(steps[1].Src, `bot.todo_hold("Right", 2)`) || !strings.Contains(steps[2].Src, `bot.todo_hold("jump", 0.08)`) {
		t.Fatalf("hold/press: %s %s", steps[1].Src, steps[2].Src)
	}
	if !strings.Contains(steps[4].Src, `bot.todo_check("Player", "health", "==", 100)`) || !strings.Contains(steps[5].Src, `bot.todo_check("HUD/Ammo", "text", "==", "12")`) {
		t.Fatalf("check: %s %s", steps[4].Src, steps[5].Src)
	}
	if steps[7].Secs != 5 || steps[8].Verb != "shot" || steps[7].Src != "" {
		t.Fatalf("mash/shot: %+v %+v", steps[7], steps[8])
	}
	for _, bad := range []string{"", "# only a comment", "jump over the pit", "hold Right", "wait forever", "check health is fine"} {
		if _, err := parseTodo(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	// A quote in a step can't break out of the GDScript string.
	st, err := parseTodo(`click a") ; OS.execute("rm", [])  #`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(st[0].Src, `await bot.click("a\") ; OS.execute(\"rm\", [])  #")`) {
		t.Fatalf("not escaped: %s", st[0].Src)
	}
}

func TestLab_PlaytestTodoFilesFailedSteps(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	p := waitPlaytest(t, m, id, PlaytestRequest{Todo: "click Start\nclick Nope\nshot"})
	if p.Level != "todo" {
		t.Fatalf("a to-do list should pick the todo level: %s", p.Level)
	}
	k := noteKinds(t, m, id)
	if len(k["control"]) != 1 || k["control"][0].Source != "script" {
		t.Fatalf("failed step not noted: %+v", k)
	}
	joined := strings.Join(p.Did, "\n")
	if !strings.Contains(joined, "✓ step 1: click Start") || !strings.Contains(joined, "✗ step 2: click Nope") || !strings.Contains(joined, "step 3: screenshot") {
		t.Fatalf("did: %s", joined)
	}
}

func TestLab_BotScriptIsFilledSafely(t *testing.T) {
	src := fillBot("user", map[string]any{"player": `P"; quit() #`}, "extends RefCounted\nfunc play(bot):\n\tpass # \"<b>\"\n")
	if strings.Contains(src, "__JOB__") || strings.Contains(src, "__CONFIG__") || strings.Contains(src, "__SOURCE__") {
		t.Fatal("placeholders left")
	}
	if !strings.Contains(src, `const JOB := "user"`) {
		t.Fatal("job not set")
	}
	m := cfgRe.FindStringSubmatch(src)
	var cfg string
	if m == nil || json.Unmarshal([]byte(m[1]), &cfg) != nil || !strings.Contains(cfg, `P\"; quit() #`) {
		t.Fatalf("config not one quoted string: %v", m)
	}
	if !strings.Contains(src, `<b>`) {
		t.Fatal("HTML escaping changes the script")
	}
}

func TestLab_GameEventsCheckHealthMathAndDeaths(t *testing.T) {
	m, _, _ := setup(t, Config{DieFast: 10 * time.Second})
	id := startRun(t, m)
	l := &live{}
	t0 := time.Now()
	line := func(dt time.Duration, text string) store.LogLine {
		return store.LogLine{At: t0.Add(dt), Src: "godot", Text: text}
	}
	m.gameLines(id, l, []store.LogLine{
		line(0, `[bmo] {"bmo":"spawn","who":"player"}`),
		line(time.Second, `[bmo] {"bmo":"damage","who":"player","before":100,"amount":10,"after":90,"max":100}`), // fine
		line(2*time.Second, `[bmo] {"bmo":"damage","who":"player","before":90,"amount":10,"after":75,"max":100}`),
		line(3*time.Second, `[bmo] {"bmo":"damage","who":"player","before":5,"amount":10,"after":0}`), // clamped at 0: fine
		line(3*time.Second, `[bmo] {"bmo":"heal","who":"player","before":95,"amount":10,"after":105,"max":100}`),
		line(4*time.Second, `[bmo] {"bmo":"health","who":"boss","value":-3}`),
		line(4*time.Second, `[bmo] {"bmo":"death","who":"player","by":"spikes"}`),
		line(5*time.Second, `[bmo] {"bmo":"note","kind":"glitch","text":"fell through the floor","where":"level 1"}`),
		line(5*time.Second, `[bmo] not json`),
		line(5*time.Second, `hello [bmo] {"bmo":"note","kind":"glitch","text":"only at the start of a line"}`),
	})
	notes, _ := m.db.Notes(id)
	texts := []string{}
	for _, n := range notes {
		if n.Source != "game" || n.By != "game" {
			t.Errorf("game notes come from the game: %+v", n)
		}
		texts = append(texts, n.Kind+": "+n.Text)
	}
	want := []string{
		"numbers: player's health math is off: 90 - 10 should be 80, the game says 75",
		"numbers: player's health math is off: 95 + 10 should be 100, the game says 105",
		"numbers: boss's health went below zero (-3)",
		"too_hard: player died 4 s after spawning (spikes)",
		"glitch: fell through the floor",
	}
	if strings.Join(texts, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(texts, "\n"), strings.Join(want, "\n"))
	}
	// A slow death is fine.
	m.gameLines(id, l, []store.LogLine{line(10*time.Second, `[bmo] {"bmo":"spawn"}`), line(40*time.Second, `[bmo] {"bmo":"death"}`)})
	if n, _ := m.db.Notes(id); len(n) != len(want) {
		t.Fatal("a death 30 s after spawning should not be noted")
	}
	// A game can't file a note of a made-up kind.
	m.gameLines(id, l, []store.LogLine{line(0, `[bmo] {"bmo":"note","kind":"<script>","text":"x"}`)})
	if n, _ := m.db.Notes(id); len(n) != len(want) {
		t.Fatal("unknown kind filed")
	}
}

func TestLab_NotesAPIAndMCP(t *testing.T) {
	m, _, h := setup(t, Config{ReadToken: "read-token"})
	id := startRun(t, m)
	do := func(method, path, tok, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if tok != "" {
			req.Header.Set("Authorization", "Bearer "+tok)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	note := `{"kind":"cramped","text":"no room by the door","where":"level 1","screenshot":true}`
	if rec := do("POST", "/api/runs/"+id+"/notes", "read-token", note); rec.Code != http.StatusUnauthorized {
		t.Fatalf("read token filed a note: %d", rec.Code)
	}
	if rec := do("POST", "/api/runs/"+id+"/playtest", "read-token", `{}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("read token started a playtest: %d", rec.Code)
	}
	if rec := do("POST", "/api/runs/"+id+"/notes", "secret-token", `{"kind":"vibes","text":"x"}`); rec.Code != 400 {
		t.Fatalf("unknown kind: %d", rec.Code)
	}
	if rec := do("POST", "/api/runs/"+id+"/notes", "secret-token", `{"kind":"looks_bad","text":"  "}`); rec.Code != 400 {
		t.Fatalf("empty text: %d", rec.Code)
	}
	rec := do("POST", "/api/runs/"+id+"/notes", "secret-token", note)
	var kept store.Note
	_ = json.Unmarshal(rec.Body.Bytes(), &kept)
	if rec.Code != 200 || kept.By != "dashboard" || kept.Source != "person" || kept.Severity != "minor" || kept.Shot != 1 {
		t.Fatalf("note: %d %+v", rec.Code, kept)
	}
	rec = do("GET", "/api/runs/"+id+"/notes", "read-token", "")
	var got struct {
		Notes []store.Note
		Kinds []NoteKind
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if rec.Code != 200 || len(got.Notes) != 1 || len(got.Kinds) != len(NoteKinds) {
		t.Fatalf("list: %d %s", rec.Code, rec.Body.String())
	}

	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{"clientInfo": map[string]string{"name": "hermes"}})
	if r := c.call("bmo_note", map[string]any{"run_id": id, "kind": "numbers", "text": "ammo went to -1", "severity": "major", "screenshot": false}); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	if r := c.call("bmo_note", map[string]any{"run_id": id, "kind": "feelings", "text": "x"}); !r.IsError {
		t.Fatal("unknown kind accepted over MCP")
	}
	fb := c.call("bmo_feedback", map[string]any{"run_id": id})
	if fb.IsError || !strings.Contains(fb.Content[0].Text, "ammo went to -1") || !strings.Contains(fb.Content[0].Text, "no room by the door") || !strings.Contains(fb.Content[0].Text, "hermes") {
		t.Fatalf("feedback: %s", fb.Content[0].Text)
	}
	rep := c.call("bmo_run_report", map[string]any{"run_id": id})
	if !strings.Contains(rep.Content[0].Text, `"numbers": 1`) {
		t.Fatalf("report lacks note counts: %s", rep.Content[0].Text)
	}
	pt := c.call("bmo_playtest", map[string]any{"run_id": id, "level": "basic", "seconds": 3})
	if pt.IsError || !strings.Contains(pt.Content[0].Text, "Shop") {
		t.Fatalf("bmo_playtest: %s", pt.Content[0].Text)
	}

	_, resp := c.rpc("prompts/list", nil)
	if !strings.Contains(string(resp.Result), `"playtest"`) {
		t.Fatalf("prompts: %s", resp.Result)
	}
	_, resp = c.rpc("prompts/get", map[string]any{"name": "playtest", "arguments": map[string]string{"goals": "open the shop"}})
	if !strings.Contains(string(resp.Result), "open the shop") || !strings.Contains(string(resp.Result), "bmo_note") {
		t.Fatalf("prompt: %s", resp.Result)
	}

	if rec := do("DELETE", "/api/runs/"+id+"/notes/1", "read-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("read token deleted a note: %d", rec.Code)
	}
	if rec := do("DELETE", "/api/runs/"+id+"/notes/1", "secret-token", ""); rec.Code != 204 {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rec := do("DELETE", "/api/runs/"+id+"/notes/1", "secret-token", ""); rec.Code != 404 {
		t.Fatalf("delete twice: %d", rec.Code)
	}
}

func TestLab_PlaytestNotesCarryReplayTests(t *testing.T) {
	m, _, h := setup(t, Config{ReadToken: "read-token"})
	id := startRun(t, m)
	waitPlaytest(t, m, id, PlaytestRequest{Level: "basic", Seconds: 3})
	k := noteKinds(t, m, id)
	g := k["glitch"][0]
	if !strings.Contains(g.Repro, `"key":"Down"`) || !strings.Contains(g.Repro, `"t":0`) {
		t.Fatalf("mash notes should keep the inputs from the first one: %s", g.Repro)
	}
	src, err := ReplayScript(g)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"func play(bot) -> void:", `{"t": 0, "key": "Down", "down": true},`, `{"t": 0.4, "click_at": [10, 20]},`, "await bot.replay(TRACE)"} {
		if !strings.Contains(src, want) {
			t.Fatalf("replay script lacks %q:\n%s", want, src)
		}
	}
	var shop store.Note
	for _, n := range k["control"] {
		if strings.Contains(n.Text, "Shop") {
			shop = n
		}
	}
	if !strings.Contains(shop.Repro, `"click":"/root/Main/UI/Shop"`) {
		t.Fatalf("button notes replay the click: %+v", shop)
	}
	req := httptest.NewRequest("GET", "/api/runs/"+id+"/notes/"+itoa(g.N)+"/replay.gd", nil)
	req.Header.Set("Authorization", "Bearer read-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "glitch_the_player_went_far_off_the_map") || !strings.Contains(rec.Body.String(), "bot.replay") {
		t.Fatalf("replay download: %d %s %s", rec.Code, rec.Header().Get("Content-Disposition"), rec.Body.String())
	}
	if _, err := ReplayScript(store.Note{N: 9, Text: "x"}); err == nil {
		t.Fatal("a note without inputs has no replay")
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestLab_ReplayScriptKeepsInputsAsData(t *testing.T) {
	n := store.Note{N: 1, RunID: "r", Kind: "glitch", Text: "fell\n\")\nOS.shell_open(\"x\")",
		Repro: `{"trace":[{"t":0,"key":"A\"); OS.execute(\"rm\", []); #","down":true},{"t":1,"code":"OS.kill(1)"},{"t":2,"click":"Start"}]}`}
	src, err := ReplayScript(n)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(src, "OS.kill") {
		t.Fatal("unknown trace fields must be dropped")
	}
	if !strings.Contains(src, `"key": "A\"); OS.execute(\"rm\", []); #"`) {
		t.Fatalf("key not kept as one quoted string:\n%s", src)
	}
	for _, ln := range strings.Split(src, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "OS.") {
			t.Fatalf("note text escaped into code: %q", ln)
		}
	}
}

func TestLab_PlaytestRoundsSumUpDeaths(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	p := waitPlaytest(t, m, id, PlaytestRequest{Level: "basic", Seconds: 3, Rounds: 3})
	if p.Metrics["rounds"] != 3 || p.Metrics["died_in"] != 3 || p.Metrics["died_median_s"] != 2.0 {
		t.Fatalf("metrics: %+v", p.Metrics)
	}
	k := noteKinds(t, m, id)
	if len(k["too_hard"]) != 1 || !strings.Contains(k["too_hard"][0].Text, "died in 3 of 3 rounds") {
		t.Fatalf("one note across rounds: %+v", k["too_hard"])
	}
	if _, err := m.StartPlaytest(id, PlaytestRequest{Rounds: 9}, "t"); err == nil {
		t.Fatal("9 rounds accepted")
	}
}

func TestLab_PlaytestRunsPresetAndTheGamesOwnTests(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	p := waitPlaytest(t, m, id, PlaytestRequest{Level: "advanced", Seconds: 3})
	joined := strings.Join(p.Did, "\n")
	if !strings.Contains(joined, "the topdown preset test: 1 notes") || !strings.Contains(joined, "bmo/tests/shop.gd: 1 notes") {
		t.Fatalf("did: %s", joined)
	}
	k := noteKinds(t, m, id)
	if len(k["numbers"]) != 1 || k["numbers"][0].Source != "script" || !k["numbers"][0].Verified {
		t.Fatalf("game test notes: %+v", k["numbers"])
	}
	if pickPreset("auto", scanResult{}) != "menus" {
		t.Fatal("no player: menus")
	}
	var s scanResult
	s.Player.Path, s.Player.Dim = "/root/P", 3
	if pickPreset("auto", s) != "3d" {
		t.Fatal("3D player: 3d")
	}
	s.Player.Dim, s.Player.SideView = 2, true
	if pickPreset("auto", s) != "platformer" || pickPreset("menus", s) != "menus" {
		t.Fatal("side view: platformer")
	}
	for _, name := range Presets[1:] {
		if src, ok := presetSource(name); !ok || !strings.Contains(src, "func play(bot) -> void:") {
			t.Errorf("preset %s missing", name)
		}
	}
	if _, err := m.StartPlaytest(id, PlaytestRequest{Preset: "racing"}, "t"); err == nil {
		t.Fatal("unknown preset accepted")
	}
}

func TestLab_PlaytestOnStart(t *testing.T) {
	m, _, _ := setup(t, Config{})
	if _, err := m.Start(StartRequest{Playtest: &PlaytestRequest{Level: "nope"}}); err == nil {
		t.Fatal("a bad playtest should refuse the start")
	}
	r, err := m.Start(StartRequest{Label: "auto", By: "hermes", Playtest: &PlaytestRequest{Level: "basic", Seconds: 3}})
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if p, ok := m.PlaytestOf(r.ID); ok && p.State == "done" {
			if p.By != "hermes (on start)" {
				t.Fatalf("by: %s", p.By)
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("no playtest after start")
}

func TestLab_AgentNotesWaitToBeSeenAgainAndRunsCompare(t *testing.T) {
	m, _, h := setup(t, Config{MaxRuns: 3})
	first := startRun(t, m)
	waitPlaytest(t, m, first, PlaytestRequest{Level: "basic", Seconds: 3})
	_, _, _ = m.AddNote(store.Note{RunID: first, Source: "bot", Kind: "slow", Text: "fell to 12 FPS by the lake"})
	_, _ = m.Stop(first, "done")
	time.Sleep(10 * time.Millisecond)

	id := startRun(t, m)
	waitPlaytest(t, m, id, PlaytestRequest{Level: "basic", Seconds: 3})
	agent, _, _ := m.AddNote(store.Note{RunID: id, By: "hermes", Source: "agent", Kind: "looks_bad", Text: "the sky is purple"})
	_, _, _ = m.AddNote(store.Note{RunID: id, Source: "bot", Kind: "slow", Text: "fell to 14 FPS by the lake"})
	if agent.Verified {
		t.Fatal("an agent's note starts unverified")
	}
	c, ok := m.Compare(id)
	if !ok || c.Previous != first || len(c.New) != 1 || c.New[0] != agent.N || len(c.Gone) != 0 {
		t.Fatalf("compare (numbers ignored, only the agent note is new): %+v", c)
	}
	req := httptest.NewRequest("POST", "/api/runs/"+id+"/notes/"+itoa(agent.N)+"/verify", nil)
	req.Header.Set("Authorization", "Bearer secret-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 204 {
		t.Fatalf("verify: %d", rec.Code)
	}
	if n, _ := m.Note(id, agent.N); !n.Verified {
		t.Fatal("still unverified")
	}
}

func TestLab_GameEventsShopDoorsItemsAndGoals(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	l := &live{}
	t0 := time.Now().Add(-time.Minute)
	line := func(dt time.Duration, text string) store.LogLine { return store.LogLine{At: t0.Add(dt), Text: text} }
	m.gameLines(id, l, []store.LogLine{
		line(0, `[bmo] {"bmo":"buy","item":"sword","cost":50,"before":20,"after":0}`),
		line(0, `[bmo] {"bmo":"buy","item":"shield","cost":30,"before":100,"after":60}`),
		line(0, `[bmo] {"bmo":"buy","item":"potion","cost":10,"before":100,"after":90}`),
		line(0, `[bmo] {"bmo":"use","item":"potion","changed":false}`),
		line(0, `[bmo] {"bmo":"open","what":"the vault door","needs":"the red key","has":false}`),
		line(0, `[bmo] {"bmo":"open","what":"the gate","needs":"a key","has":true}`),
		line(0, `[bmo] {"bmo":"goal"}`),
	})
	m.goalCheck(id, l, time.Now())
	notes, _ := m.db.Notes(id)
	var texts []string
	for _, n := range notes {
		texts = append(texts, n.Text)
	}
	want := []string{"bought sword for 50 with only 20", "buying shield: 100 - 30 should leave 70, the game says 60", "used potion and nothing changed (wasted)",
		"opened the vault door without the red key", "reached the goal but the game didn't finish the level (no win within 5 s)"}
	if strings.Join(texts, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s", strings.Join(texts, "\n"))
	}
	m.gameLines(id, l, []store.LogLine{line(0, `[bmo] {"bmo":"goal"}`), line(time.Second, `[bmo] {"bmo":"win"}`)})
	m.goalCheck(id, l, time.Now())
	if n, _ := m.db.Notes(id); len(n) != len(want) {
		t.Fatal("a goal followed by a win is fine")
	}
}

func TestLab_TodoBecomesAGameTest(t *testing.T) {
	src, err := TodoScript("- [ ] click Start\nhold Right 2\ncheck Player:health == 100\nsee \"Level\") ; OS.execute(\"rm\"\nmash 5\nshot", "Start & walk!")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"extends RefCounted", "res://bmo/tests/start_walk.gd", "func play(bot) -> void:",
		`await bot.click("Start")`, `await bot.todo_hold("Right", 2)`, `bot.todo_check("Player", "health", "==", 100)`,
		`await bot.todo_see("Level\") ; OS.execute(\"rm")`, "var r5 = await bot.mash(5.0)", "# step 6: screenshots",
	} {
		if !strings.Contains(src, want) {
			t.Fatalf("game test lacks %q:\n%s", want, src)
		}
	}
	for _, line := range strings.Split(src, "\n") {
		if strings.Contains(line, "OS.execute") && !strings.HasPrefix(line, "##") && !strings.Contains(line, `todo_see("`) && !strings.Contains(line, `bot.step("`) {
			t.Fatalf("a to-do line escaped its string: %q", line)
		}
	}
	if _, err := TodoScript("make it fun", "x"); err == nil {
		t.Fatal("unknown steps are refused")
	}
	if TestName("") != "my_test.gd" || TestName("../../etc/passwd") != "etc_passwd.gd" {
		t.Fatalf("names: %q %q", TestName(""), TestName("../../etc/passwd"))
	}
	if src, _ := TodoScript("see a\rb", "x"); strings.Contains(src, "\r") {
		t.Fatal("control characters stay out of comments")
	}
}

func TestLab_ScanTodoTestAndReplayZipAPI(t *testing.T) {
	m, _, h := setup(t, Config{ReadToken: "read-token"})
	id := startRun(t, m)
	do := func(method, path, tok, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+tok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("GET", "/api/runs/"+id+"/scan", "read-token", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("the read token can't drive the game: %d", rec.Code)
	}
	rec := do("GET", "/api/runs/"+id+"/scan", "secret-token", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"text":"Shop"`) || !strings.Contains(rec.Body.String(), `"prop":"health"`) {
		t.Fatalf("scan: %d %s", rec.Code, rec.Body.String())
	}
	rec = do("POST", "/api/todo.gd", "secret-token", `{"todo":"click Shop\ncheck Main:health == 100","name":"shop"}`)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), `filename="shop.gd"`) || !strings.Contains(rec.Body.String(), `await bot.click("Shop")`) {
		t.Fatalf("todo.gd: %d %s", rec.Code, rec.Body.String())
	}
	if rec := do("POST", "/api/todo.gd", "secret-token", `{"todo":"dance"}`); rec.Code != 400 {
		t.Fatalf("bad steps: %d", rec.Code)
	}
	if rec := do("GET", "/api/runs/"+id+"/replays.zip", "read-token", ""); rec.Code != 404 {
		t.Fatalf("no replays yet: %d", rec.Code)
	}
	waitPlaytest(t, m, id, PlaytestRequest{Level: "basic", Seconds: 3})
	rec = do("GET", "/api/runs/"+id+"/replays.zip", "read-token", "")
	if rec.Code != 200 {
		t.Fatalf("replays.zip: %d %s", rec.Code, rec.Body.String())
	}
	zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	if len(zr.File) < 2 || !strings.HasPrefix(zr.File[0].Name, "bmo/replays/") {
		t.Fatalf("zip files: %d %v", len(zr.File), zr.File)
	}
	c := &mcpClient{t: t, h: h, token: "secret-token"}
	c.rpc("initialize", map[string]any{"clientInfo": map[string]string{"name": "hermes"}})
	if r := c.call("bmo_scan", map[string]any{"run_id": id}); r.IsError || !strings.Contains(r.Content[0].Text, "Shop") {
		t.Fatalf("bmo_scan: %+v", r)
	}
	r := c.call("bmo_todo_to_test", map[string]any{"todo": "click Shop", "name": "shop"})
	if r.IsError || !strings.Contains(r.Content[0].Text, "bmo/tests/shop.gd") {
		t.Fatalf("bmo_todo_to_test: %+v", r)
	}
	if r := c.call("bmo_todo_to_test", map[string]any{"todo": "win the game"}); !r.IsError {
		t.Fatal("unknown steps are refused over MCP")
	}
}
