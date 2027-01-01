package lab

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/store"
)

// playtest_bot.gd is the in-game half of the playtest bot, sent with
// run_script. It is tested against real Godot by hand (docs/playtest.md);
// the Go tests use a fake runner.
//
//go:embed playtest_bot.gd
var botSource string

// Preset tests B.M.O carries for any game: playtest scripts with
// func play(bot), like a game's own bmo/tests/*.gd.
//
//go:embed presets/*.gd
var presetFS embed.FS

// Presets are the preset test names; "auto" picks one by looking at the game.
var Presets = []string{"auto", "menus", "platformer", "topdown", "3d"}

func presetSource(name string) (string, bool) {
	b, err := presetFS.ReadFile("presets/" + name + ".gd")
	return string(b), err == nil
}

// pause is how long the bot lets the game settle after starting it or
// pressing a button (tests make it short).
var pause = time.Second

// Playtest levels, from simplest to most thorough. An agent playing the game
// over MCP is the fourth level; it files notes with bmo_note.
var PlaytestLevels = []string{"basic", "todo", "advanced", "vision"}

// PlaytestRequest says how to playtest a run.
type PlaytestRequest struct {
	Level    string `json:"level"`     // basic, todo, advanced
	Seconds  int    `json:"seconds"`   // how long to mash buttons (basic, advanced)
	Todo     string `json:"todo"`      // the to-do list, one step a line (todo)
	Script   string `json:"script"`    // a GDScript playtest with func play(bot) (advanced); default res://bmo/playtest.gd
	Player   string `json:"player"`    // the player node, when B.M.O can't find it
	Scene    string `json:"scene"`     // scene to launch, default the main scene
	KeepGame bool   `json:"keep_game"` // don't restart the game first
	Seed     int64  `json:"seed"`      // for the random button mashing
	Preset   string `json:"preset"`    // a preset test: auto, menus, platformer, topdown, 3d; "none" for none
	Rounds   int    `json:"rounds"`    // mash this many times with different seeds, 1 to 5

	// vision: a game-playing model plays by sight.
	Model string `json:"model"` // the model to ask, e.g. lumine2 (default: the first of BMO_VISION_MODELS)
	Goal  string `json:"goal"`  // what the model should try to do, in plain words
	// Mode: adaptive (thinks when it needs to, default) or instant (actions
	// only) for Lumine2 and GameScaling; plan (turns of clicks and waiting, for
	// a general vision model) or watch (nobody plays: the control).
	Mode string `json:"mode"`
	// Planner (adaptive and instant): a general vision model that looks every
	// few seconds of game time and tells the game-playing model what to do next.
	Planner string `json:"planner,omitempty"`
	// For plan and watch: the text the game shows when it is won or lost, how
	// fast the game may run while waiting (1 to 8), and whether to ignore
	// what the player learned in earlier tries.
	WinText  string `json:"win_text,omitempty"`
	LoseText string `json:"lose_text,omitempty"`
	Speed    int    `json:"speed,omitempty"`
	Fresh    bool   `json:"fresh,omitempty"`
	Game     string `json:"game"` // the game's name for the prompt (default: the project's name)
	// Start gets into the game first, one step a line: "wait 10",
	// "click 50 62" (percent), "press Enter".
	Start string `json:"start,omitempty"`
	// Controls, one "Jump: Space" a line, when B.M.O can't read the game's
	// input map (an exported build).
	Controls string `json:"controls,omitempty"`
	// NoReport skips the write-up by BMO_VISION_REPORT_MODEL after a vision playtest.
	NoReport bool `json:"no_report"`

	// HelperGoal (test plans only): when the to-do list is empty, the
	// helper model writes one for this goal on each plan run.
	HelperGoal string `json:"helper_goal,omitempty"`

	// helperGoal: a watcher follow-up whose to-do list the helper writes
	// first (never from a request).
	helperGoal string
}

// PlaytestStatus is a playtest in progress or finished.
type PlaytestStatus struct {
	Level   string    `json:"level"`
	By      string    `json:"by"`
	State   string    `json:"state"` // running, done, failed
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Did     []string  `json:"did"`   // what the bot did, in plain words
	Found   int       `json:"found"` // notes it filed that weren't there already
	Error   string    `json:"error,omitempty"`
	Video   string    `json:"video,omitempty"` // the recording's API path, when there is one
	// Numbers across rounds of mashing (playtest-lab style): rounds,
	// died_in, died_p10_s, died_median_s, died_p90_s, min_fps_median.
	Metrics map[string]any `json:"metrics,omitempty"`

	done chan struct{}
}

func (p *PlaytestStatus) copy() PlaytestStatus {
	c := *p
	c.Did = append([]string(nil), p.Did...)
	return c
}

// PlaytestOf returns the run's latest playtest, if it had one.
func (m *Manager) PlaytestOf(id string) (PlaytestStatus, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.tests[id]
	if p == nil {
		return PlaytestStatus{}, false
	}
	return p.copy(), true
}

// checkPlaytest fills in defaults and refuses a bad request.
func checkPlaytest(r *PlaytestRequest) ([]todoStep, error) {
	req := *r
	defer func() { *r = req }()
	req.Level = strings.ToLower(strings.TrimSpace(req.Level))
	if req.Level == "" {
		req.Level = "basic"
		if strings.TrimSpace(req.Todo) != "" {
			req.Level = "todo"
		}
	}
	if !contains(PlaytestLevels, req.Level) {
		return nil, fmt.Errorf("level must be basic, todo, advanced or vision (an agent playing over MCP is the fourth level: play, then file bmo_note)")
	}
	if req.Level == "vision" {
		req.Mode = strings.ToLower(strings.TrimSpace(req.Mode))
		if req.Mode == "" {
			req.Mode = "adaptive"
		}
		if req.Mode != "adaptive" && req.Mode != "instant" && !turnModes[req.Mode] {
			return nil, fmt.Errorf("mode must be adaptive, instant, plan or watch")
		}
		if len(req.WinText) > 200 || len(req.LoseText) > 200 {
			return nil, fmt.Errorf("win_text or lose_text is too long")
		}
		if req.Speed < 0 || req.Speed > 8 {
			return nil, fmt.Errorf("speed must be from 1 to 8")
		}
		if req.Planner = strings.TrimSpace(req.Planner); len(req.Planner) > 200 {
			return nil, fmt.Errorf("planner is too long")
		}
		if req.Planner != "" && turnModes[req.Mode] {
			return nil, fmt.Errorf("planner goes with a game-playing model (mode adaptive or instant); in plan mode set model instead")
		}
		if turnModes[req.Mode] {
			if req.Seconds == 0 {
				req.Seconds = 600
			}
			if req.Seconds < 10 || req.Seconds > 7200 {
				return nil, fmt.Errorf("seconds (of game time) must be from 10 to 7200 in plan or watch mode")
			}
		}
		if req.Seconds == 0 {
			req.Seconds = 30
		}
		if !turnModes[req.Mode] && (req.Seconds < 1 || req.Seconds > 300) {
			return nil, fmt.Errorf("seconds (of game time) must be from 1 to 300 for a vision playtest")
		}
		if len(req.Goal) > 2000 || len(req.Model) > 200 || len(req.Game) > 200 {
			return nil, fmt.Errorf("goal, model or game is too long")
		}
		if strings.ContainsAny(req.Model, "\r\n") {
			return nil, fmt.Errorf("model must be one line")
		}
		if len(req.Start) > 4000 || len(req.Controls) > 4000 {
			return nil, fmt.Errorf("start or controls is too long")
		}
		if _, err := parseStart(req.Start); err != nil {
			return nil, err
		}
		if _, err := parseControls(req.Controls); err != nil {
			return nil, err
		}
		return nil, nil
	}
	var steps []todoStep
	if req.Level == "todo" {
		var err error
		if steps, err = parseTodo(req.Todo); err != nil {
			return nil, err
		}
	}
	if req.Seconds == 0 {
		req.Seconds = 20
	}
	if req.Seconds < 3 || req.Seconds > 120 {
		return nil, fmt.Errorf("seconds must be from 3 to 120")
	}
	if len(req.Script) > 64<<10 {
		return nil, fmt.Errorf("the playtest script is over 64 KB")
	}
	if req.Seed == 0 {
		req.Seed = time.Now().UnixNano() % 1_000_000
	}
	req.Preset = strings.ToLower(strings.TrimSpace(req.Preset))
	if req.Preset == "" && req.Level == "advanced" {
		req.Preset = "auto"
	}
	if req.Preset != "" && req.Preset != "none" && !contains(Presets, req.Preset) {
		return nil, fmt.Errorf("preset must be auto, menus, platformer, topdown, 3d or none")
	}
	if req.Rounds == 0 {
		req.Rounds = 1
	}
	if req.Rounds < 1 || req.Rounds > 5 {
		return nil, fmt.Errorf("rounds must be from 1 to 5")
	}
	if req.Rounds*req.Seconds > 300 {
		return nil, fmt.Errorf("rounds × seconds is at most 300 (five minutes of mashing)")
	}
	return steps, nil
}

// StartPlaytest checks the request and starts the playtest in the
// background. Wait on the returned channel, or poll PlaytestOf.
func (m *Manager) StartPlaytest(id string, req PlaytestRequest, by string) (<-chan struct{}, error) {
	steps, err := checkPlaytest(&req)
	if err != nil {
		return nil, err
	}
	if req.Level == "vision" && m.cfg.VisionURL == "" {
		return nil, fmt.Errorf("the vision playtest needs a model server: set BMO_VISION_URL (Argos's /v1) and load Lumine2 there (docs/vision.md)")
	}
	r, err := m.db.GetRun(id)
	if err != nil {
		return nil, fmt.Errorf("no run %s", id)
	}
	if !r.Active() {
		return nil, fmt.Errorf("run %s has ended (%s); start a new one to playtest", id, r.Status)
	}
	if isBuild(r) && !buildLevels[req.Level] {
		return nil, fmt.Errorf("run %s is an exported build: it can have the basic or vision playtest, or an agent; %s looks inside a Godot game, so it needs a Godot project", id, req.Level)
	}
	p := &PlaytestStatus{Level: req.Level, By: clip(by, 60), State: "running", Started: time.Now(), done: make(chan struct{})}
	m.mu.Lock()
	if old := m.tests[id]; old != nil && old.State == "running" {
		m.mu.Unlock()
		return nil, fmt.Errorf("a %s playtest is already running on run %s; wait for it (bmo_feedback shows how it's going)", old.Level, id)
	}
	if m.tests == nil {
		m.tests = map[string]*PlaytestStatus{}
	}
	m.tests[id] = p
	if len(m.tests) > 200 {
		for k, v := range m.tests {
			if v.State != "running" && k != id {
				delete(m.tests, k)
			}
		}
	}
	m.mu.Unlock()

	go func() {
		limit := 10 * time.Minute
		if req.Level == "vision" {
			limit = time.Duration(max(m.cfg.VisionMaxMinutes, 30)+10) * time.Minute
		}
		ctx, cancel := context.WithTimeout(context.Background(), limit)
		defer cancel()
		t := &tester{m: m, id: id, req: req, p: p, by: "bmo-bot " + req.Level, ctx: ctx, build: isBuild(r)}
		shot0 := r.Shots
		if cur, err := m.db.GetRun(id); err == nil {
			shot0 = cur.Shots
		}
		stopVideo := m.startVideo(ctx, id)
		err := t.run(steps)
		t.challenges()
		if req.Level != "vision" && (err == nil || t.found() > 0) {
			t.writeUpPlain(shot0)
		}
		if v := stopVideo(); v != "" {
			m.mu.Lock()
			p.Video = v
			m.mu.Unlock()
			t.did("🎬 Video of this playtest: %s", v)
		}
		m.mu.Lock()
		p.Ended = time.Now()
		p.State = "done"
		if err != nil {
			p.State, p.Error = "failed", err.Error()
		}
		done := p.copy()
		m.mu.Unlock()
		m.savePlaytest(id, done)
		close(p.done)
	}()
	return p.done, nil
}

// tester is one playtest.
type tester struct {
	m   *Manager
	id  string
	req PlaytestRequest
	p   *PlaytestStatus
	by  string
	ctx context.Context

	logN      int64 // newest log line already looked at
	logStart  int64 // newest log line when the playtest started
	sampleN   int64 // newest probe row when the playtest started
	relaunch  int
	scan      scanResult
	firstDied bool
	build     bool // an exported build: the bot plays from outside (runner's bmo_bot)
}

// challenges reports the game's challenges (try/done events) at the end of
// a playtest and notes the ones under the pass rate.
func (t *tester) challenges() {
	t.pullNow()
	list := t.m.Challenges(t.id)
	if len(list) == 0 {
		return
	}
	t.did("Challenges so far on this run:")
	for _, ln := range challengeLines(list) {
		t.did("%s", ln)
	}
	if n := t.m.challengeNotes(t.id, t.by); n > 0 {
		t.m.mu.Lock()
		t.p.Found += n
		t.m.mu.Unlock()
	}
}

func (t *tester) did(format string, a ...any) {
	t.m.mu.Lock()
	t.p.Did = append(t.p.Did, fmt.Sprintf(format, a...))
	t.m.mu.Unlock()
}

func (t *tester) src() string {
	if t.req.Level == "todo" {
		return "script"
	}
	return "bot"
}

func (t *tester) note(kind, text, where string, shot int) {
	t.noteFrom(t.src(), kind, text, where, shot, "")
}

func clickRepro(path string) string {
	b, _ := json.Marshal(map[string]any{"trace": []any{map[string]any{"t": 0, "click": path}}})
	return string(b)
}

func (t *tester) found() int {
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	return t.p.Found
}

func (t *tester) noteFrom(src, kind, text, where string, shot int, severity string) {
	t.noteFull(store.Note{Source: src, Kind: kind, Text: text, Where: where, Shot: shot, Severity: severity})
}

// noteFull files a note as the bot.
func (t *tester) noteFull(n store.Note) {
	n.RunID, n.By = t.id, t.by
	if t.build {
		n.Repro = "" // replays are GDScript; a build can't take them
	}
	if n.Source == "" {
		n.Source = "bot"
	}
	_, added, err := t.m.AddNote(n)
	if err == nil && added {
		t.m.mu.Lock()
		t.p.Found++
		t.m.mu.Unlock()
	}
}

// call runs one runtime tool as the bot and reads its answer.
func (t *tester) call(tool string, args any) (map[string]any, bool, string, error) {
	raw, err := t.m.Call(t.ctx, t.id, tool, asJSON(args), t.by)
	if err != nil {
		return nil, true, err.Error(), err
	}
	obj, isErr, text := readResult(raw)
	return obj, isErr, text, nil
}

// readResult turns a tool result into its JSON object (structured content,
// or the first text block when that is JSON), its error flag and its text.
func readResult(raw json.RawMessage) (map[string]any, bool, string) {
	var res mcp.CallResult
	_ = json.Unmarshal(raw, &res)
	text := ""
	for _, c := range res.Content {
		if c.Type == "text" {
			text = c.Text
			break
		}
	}
	var obj map[string]any
	if len(res.StructuredContent) > 0 {
		_ = json.Unmarshal(res.StructuredContent, &obj)
	}
	if obj == nil && text != "" {
		_ = json.Unmarshal([]byte(text), &obj)
	}
	return obj, res.IsError, text
}

// fillBot makes the run_script source for one bot job.
func fillBot(job string, cfg map[string]any, src string) string {
	q := func(v string) string {
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
		return strings.TrimSpace(b.String())
	}
	c, _ := json.Marshal(cfg)
	return strings.NewReplacer("__JOB__", q(job), "__CONFIG__", q(string(c)), "__SOURCE__", q(src)).Replace(botSource)
}

// bot runs a job of the in-game bot and returns what it gave back.
func (t *tester) bot(job string, cfg map[string]any, src string, timeout time.Duration) (map[string]any, error) {
	if cfg == nil {
		cfg = map[string]any{}
	}
	if t.req.Player != "" {
		cfg["player"] = t.req.Player
	}
	var obj map[string]any
	var isErr bool
	var text string
	var err error
	if t.build {
		obj, isErr, text, err = t.call("bmo_bot", map[string]any{"job": job, "config": cfg})
	} else {
		obj, isErr, text, err = t.call("run_script", map[string]any{"script": fillBot(job, cfg, src), "timeout": timeout.Milliseconds()})
	}
	if err != nil {
		return nil, err
	}
	if isErr {
		return nil, fmt.Errorf("%s", clip(text, 400))
	}
	out := obj
	if r, ok := obj["result"].(map[string]any); ok {
		out = r
	}
	if out == nil {
		return nil, fmt.Errorf("the bot gave back no answer: %s", clip(text, 200))
	}
	if e, ok := out["error"].(string); ok && e != "" {
		return out, fmt.Errorf("%s", e)
	}
	return out, nil
}

// gameGone says whether an error means the game closed or crashed.
func gameGone(text string) bool {
	t := strings.ToLower(text)
	for _, w := range []string{"exited", "not running", "no session", "no runtime session", "no active session", "no active runtime session", "bridge", "crash", "connection refused"} {
		if strings.Contains(t, w) {
			return true
		}
	}
	return false
}

func (t *tester) pullNow() {
	t.m.mu.Lock()
	l := t.m.active[t.id]
	t.m.mu.Unlock()
	r, err := t.m.db.GetRun(t.id)
	if l == nil || err != nil {
		return
	}
	t.m.pull(t.ctx, r, l)
}

// newErrors returns error lines logged since the last look.
func (t *tester) newErrors() []string {
	t.pullNow()
	lines, _ := t.m.db.Logs(t.id, t.logN, "error", 50)
	out := []string{}
	for _, l := range lines {
		out = append(out, l.Text)
	}
	t.logN = t.m.db.LastLogN(t.id)
	return out
}

func (t *tester) shot(why string) int {
	_, isErr, _, err := t.call("take_screenshot", map[string]any{"responseMode": "preview"})
	if err != nil || isErr {
		return 0
	}
	r, _ := t.m.db.GetRun(t.id)
	return r.Shots
}

// fpsDrop looks at the frame rate since sample n: the lowest against the
// usual (the median since the playtest started).
func (t *tester) fpsDrop(after int64) (low, usual float64, ok bool) {
	t.pullNow()
	all, _ := t.m.db.Samples(t.id, t.sampleN, 20000)
	var base, win []float64
	for _, s := range all {
		if s.T < 1 || s.FPS <= 0 {
			continue
		}
		base = append(base, s.FPS)
		if s.N > after {
			win = append(win, s.FPS)
		}
	}
	if len(base) < 4 || len(win) == 0 {
		return 0, 0, false
	}
	sort.Float64s(base)
	usual = base[len(base)/2]
	low = win[0]
	for _, f := range win {
		low = math.Min(low, f)
	}
	return low, usual, usual >= 10 && low < usual*0.5
}

// crashed files a crash note with the game's last error lines and starts
// the game again, once or twice per playtest.
func (t *tester) crashed(while, why string) error {
	last := ""
	if obj, _, text, err := t.call("get_debug_output", map[string]any{"limit": 40}); err == nil {
		s := text
		if obj != nil {
			b, _ := json.Marshal(obj)
			s = string(b)
		}
		for _, ln := range strings.Split(s, "\n") {
			if store.Level(ln) == "error" || strings.Contains(ln, "ERROR") {
				last = strings.TrimSpace(ln)
			}
		}
	}
	text := "the game closed while " + while
	if last != "" {
		text += ": " + clip(last, 300)
	} else if why != "" {
		text += " (" + clip(why, 200) + ")"
	}
	t.noteFrom("bot", "crash", text, "", t.shot("closed"), "blocker")
	t.did("✗ %s", text)
	t.relaunch++
	if t.relaunch > 2 {
		return fmt.Errorf("the game keeps closing; stopped the playtest")
	}
	return t.launch()
}

func (t *tester) launch() error {
	_, _, _, _ = t.call("stop_project", map[string]any{})
	args := map[string]any{}
	if t.req.Scene != "" {
		args["scene"] = t.req.Scene
	}
	_, isErr, text, err := t.call("run_project", args)
	if err != nil || isErr {
		msg := text
		if err != nil {
			msg = err.Error()
		}
		t.noteFrom("bot", "crash", "the game didn't start: "+clip(msg, 300), "", 0, "blocker")
		return fmt.Errorf("the game didn't start: %s", clip(msg, 300))
	}
	time.Sleep(3 * pause / 2)
	t.did("Started the game")
	return nil
}

type scanButton struct {
	Path     string `json:"path"`
	Name     string `json:"name"`
	Text     string `json:"text"`
	Disabled bool   `json:"disabled"`
	Wired    bool   `json:"wired"`
}

type scanIssue struct {
	Kind  string           `json:"kind"`
	Text  string           `json:"text"`
	Where string           `json:"where"`
	Trace []map[string]any `json:"trace,omitempty"`
}

// repro turns the inputs that led to a problem into a note's repro
// (playtest-agent keeps the action list from reset with each finding).
func repro(trace []map[string]any) string {
	if len(trace) == 0 {
		return ""
	}
	if len(trace) > 400 {
		trace = trace[len(trace)-400:]
	}
	// Start the replay at the first kept input.
	t0, _ := trace[0]["t"].(float64)
	out := make([]map[string]any, len(trace))
	for i, e := range trace {
		c := map[string]any{}
		for k, v := range e {
			c[k] = v
		}
		if f, ok := c["t"].(float64); ok {
			c["t"] = math.Round((f-t0)*100) / 100
		}
		out[i] = c
	}
	b, _ := json.Marshal(map[string]any{"trace": out})
	return string(b)
}

type scanResult struct {
	Buttons []scanButton `json:"buttons"`
	Actions []string     `json:"actions"`
	Player  struct {
		Path     string `json:"path"`
		Name     string `json:"name"`
		Dim      int    `json:"dim"`
		SideView bool   `json:"side_view"`
	} `json:"player"`
	Health    []map[string]any `json:"health"`
	Resources []map[string]any `json:"resources"`
	Issues    []scanIssue      `json:"issues"`
	Notes     []scanIssue      `json:"notes"`
	Tests     []string         `json:"tests"`
}

func remarshal(in any, out any) {
	b, _ := json.Marshal(in)
	_ = json.Unmarshal(b, out)
}

var quitButton = regexp.MustCompile(`(?i)\b(quit|exit|close game|leave game)\b`)

func (t *tester) run(steps []todoStep) error {
	t.logN = t.m.db.LastLogN(t.id)
	t.logStart = t.logN
	t.sampleN = t.m.db.LastSampleN(t.id)
	if _, err := t.m.WaitReady(t.ctx, t.id, 90*time.Second); err != nil {
		return err
	}
	if !t.req.KeepGame {
		if err := t.launch(); err != nil {
			return err
		}
	}
	for _, e := range t.newErrors() {
		t.note("crash", "error as the game started: "+clip(e, 300), "", 0)
	}
	t.logN = t.m.db.LastLogN(t.id)
	if t.req.Level == "todo" {
		return t.runTodo(steps)
	}
	if t.req.Level == "vision" {
		if err := t.vision(); err != nil {
			return err
		}
		t.shot("end")
		t.did("Done: %d new notes", t.found())
		return nil
	}
	deep := t.req.Level == "advanced"

	// 1. Look at the first screen.
	shot := t.shot("start")
	if obj, isErr, _, err := t.call("take_screenshot", map[string]any{"responseMode": "path_only"}); err == nil && !isErr {
		if stats, ok := obj["stats"].(map[string]any); ok && stats["likelyBlank"] == true {
			t.note("looks_bad", "the screen is blank after the game starts", "", shot)
		}
	}
	res, err := t.bot("scan", map[string]any{"deep": deep}, "", 20*time.Second)
	if err != nil {
		if gameGone(err.Error()) {
			return t.crashed("B.M.O looked at the first screen", err.Error())
		}
		return fmt.Errorf("the bot couldn't look at the game: %v", err)
	}
	remarshal(res, &t.scan)
	if t.build {
		for _, is := range t.scan.Issues {
			t.note(is.Kind, is.Text, is.Where, shot)
		}
		t.did("Looked at the screen. This is an exported build, so B.M.O plays it from outside like a person: keys, mouse and screenshots")
	} else {
		t.did("Looked at the screen: %d buttons, %s", len(t.scan.Buttons), playerWord(t.scan))
	}
	if deep {
		for _, is := range t.scan.Issues {
			t.note(is.Kind, is.Text, is.Where, shot)
		}
		t.did("Checked animations, pictures, text and buttons: %d problems", len(t.scan.Issues))
	}

	// 2. Press every button, like a new player would.
	if err := t.pressButtons(); err != nil {
		return err
	}

	// 3. Can the player move each way from the start? (advanced)
	if deep {
		if err := t.moveTest(); err != nil {
			return err
		}
	}

	// 4. Mash buttons, in one or more rounds.
	if err := t.rounds(); err != nil {
		return err
	}

	// 5. Preset test, pasted script, and the game's own tests.
	if !t.build {
		if err := t.scripts(); err != nil {
			return err
		}
	}
	// A crash in the last second of mashing reaches the log just after the
	// bot answers: give the log a moment and look once more.
	time.Sleep(1500 * time.Millisecond)
	for _, e := range t.newErrors() {
		t.note("crash", "an error showed up at the end of the playtest: "+clip(e, 300), "", 0)
	}
	t.shot("end")
	t.did("Done: %d new notes", t.found())
	return nil
}

func playerWord(s scanResult) string {
	if s.Player.Path == "" {
		return "no player found (put the player in the \"player\" group, or pass player)"
	}
	return "player is " + s.Player.Name
}

func (t *tester) pressButtons() error {
	pressed := 0
	for _, b := range t.scan.Buttons {
		if pressed >= 12 {
			t.did("Stopped after 12 buttons")
			break
		}
		label := b.Text
		if label == "" {
			label = b.Name
		}
		if b.Disabled || quitButton.MatchString(b.Text) || quitButton.MatchString(b.Name) {
			continue
		}
		pressed++
		sN := t.m.db.LastSampleN(t.id)
		res, err := t.bot("click", map[string]any{"button": b.Path}, "", 15*time.Second)
		if err != nil {
			if gameGone(err.Error()) {
				if err := t.crashed(fmt.Sprintf("pressing %q", label), err.Error()); err != nil {
					return err
				}
				continue
			}
			t.did("✗ couldn't press %q: %v", label, err)
			continue
		}
		if res["found"] != true {
			continue // gone: an earlier button changed the screen
		}
		time.Sleep(pause)
		where := b.Path
		switch {
		case res["pressed"] != true:
			why := "it didn't react to a click"
			if c, ok := res["covered_by"].(string); ok && c != "" {
				why = c + " is on top of it, so clicks don't reach it"
			} else if w, ok := res["why"].(string); ok && w != "" {
				why = "it's " + w
			}
			t.noteFull(store.Note{Source: t.src(), Kind: "control", Text: fmt.Sprintf("the %q button doesn't work: %s", label, why), Where: where, Repro: clickRepro(b.Path)})
			t.did("✗ pressed %q: nothing happened", label)
		case res["wired"] != true:
			t.noteFull(store.Note{Source: t.src(), Kind: "control", Text: fmt.Sprintf("the %q button does nothing: nothing is connected to it", label), Where: where, Repro: clickRepro(b.Path)})
			t.did("✗ pressed %q: nothing is connected to it", label)
		default:
			t.did("✓ pressed %q", label)
		}
		for _, e := range t.newErrors() {
			t.noteFull(store.Note{Source: t.src(), Kind: "crash", Text: fmt.Sprintf("pressing %q gave an error: %s", label, clip(e, 300)), Where: where, Repro: clickRepro(b.Path)})
		}
		if low, usual, drop := t.fpsDrop(sN); drop {
			t.note("slow", fmt.Sprintf("the frame rate fell to %.0f FPS after pressing %q (it was about %.0f)", low, label, usual), where, 0)
		}
	}
	return nil
}

func (t *tester) moveTest() error {
	res, err := t.bot("move", nil, "", 20*time.Second)
	if err != nil {
		if gameGone(err.Error()) {
			return t.crashed("walking the player around", err.Error())
		}
		t.did("✗ couldn't test moving: %v", err)
		return nil
	}
	if p, _ := res["player"].(string); p == "" {
		t.did("Skipped the walking test: %s", playerWord(t.scan))
		return nil
	}
	name, _ := res["name"].(string)
	dim, _ := res["dim"].(float64)
	moves, _ := res["moves"].(map[string]any)
	dist := func(d string) float64 {
		m, _ := moves[d].(map[string]any)
		f, _ := m["dist"].(float64)
		return f
	}
	unit, big, tiny := "px", 20.0, 2.0
	if dim == 3 {
		unit, big, tiny = "m", 0.5, 0.05
	}
	if g, ok := res["gone"].(string); ok && g != "" {
		t.note("too_hard", fmt.Sprintf("%s died or disappeared walking %s from the start for half a second", name, g), "", t.shot("gone"))
	}
	if len(moves) == 4 && dist("left") < tiny && dist("right") < tiny && dist("up") < tiny && dist("down") < tiny {
		t.note("control", fmt.Sprintf("%s didn't move with the arrow keys or WASD", name), "", 0)
		t.did("✗ the player didn't move")
		return nil
	}
	for _, pair := range [][2]string{{"left", "right"}, {"up", "down"}} {
		a, b := dist(pair[0]), dist(pair[1])
		// Up and down in a 2D side view are jumping and nothing: skip
		// them unless the player moves both ways.
		if pair[0] == "up" && dim != 3 && (a < tiny || b < tiny) {
			continue
		}
		hi, lo, hiDir, loDir := a, b, pair[0], pair[1]
		if b > a {
			hi, lo, hiDir, loDir = b, a, pair[1], pair[0]
		}
		if hi > big && lo < hi*0.2 {
			t.note("cramped", fmt.Sprintf("cramped at the start: %s can go %.0f %s %s but only %.0f %s %s before something stops it",
				name, hi, unit, hiDir, lo, unit, loDir), "", 0)
		}
	}
	t.did("Walked %s each way from the start: left %.0f, right %.0f, up %.0f, down %.0f %s", name, dist("left"), dist("right"), dist("up"), dist("down"), unit)
	return nil
}

// roundResult is one round of mashing, for the numbers across rounds.
type roundResult struct {
	DiedAt float64 // seconds into the round of the first death, -1 = lived
	How    string
	MinFPS float64
	Inputs int
}

// mash presses random keys, actions and spots for seconds, in pieces of up
// to 15 s, watching the player, health, errors and frame rate. Every
// problem keeps the inputs that led to it, for a replay test.
func (t *tester) mash(seconds int, what string, seed int64, judgeDeath bool) (roundResult, error) {
	rr := roundResult{DiedAt: -1}
	left := float64(seconds)
	elapsed := 0.0
	piece := 0
	for left > 0.5 {
		chunk := math.Min(left, 15)
		left -= chunk
		piece++
		sN := t.m.db.LastSampleN(t.id)
		cfg := map[string]any{"seconds": chunk, "seed": seed + int64(piece), "actions": t.scan.Actions, "health": t.scan.Health, "resources": t.scan.Resources, "clicks": true}
		res, err := t.bot("mash", cfg, "", time.Duration(chunk+20)*time.Second)
		if err != nil {
			if gameGone(err.Error()) {
				if err := t.crashed(what, err.Error()); err != nil {
					return rr, err
				}
				continue
			}
			t.did("✗ couldn't mash: %v", err)
			return rr, nil
		}
		var out struct {
			Inputs int         `json:"inputs"`
			Issues []scanIssue `json:"issues"`
			Deaths []struct {
				T   float64
				How string
			} `json:"deaths"`
			Scenes []struct {
				T     float64
				Scene string
			} `json:"scenes"`
			MinFPS  float64          `json:"min_fps"`
			MinKeys string           `json:"min_fps_keys"`
			Seconds float64          `json:"seconds"`
			Trace   []map[string]any `json:"trace"`
		}
		remarshal(res, &out)
		rr.Inputs += out.Inputs
		if out.MinFPS > 0 && (rr.MinFPS == 0 || out.MinFPS < rr.MinFPS) {
			rr.MinFPS = out.MinFPS
		}
		errs := t.newErrors()
		shot := 0
		if len(out.Issues) > 0 || len(errs) > 0 || len(out.Deaths) > 0 {
			shot = t.shot("mash")
		}
		for _, is := range out.Issues {
			t.noteFull(store.Note{Source: t.src(), Kind: is.Kind, Text: is.Text, Where: is.Where, Shot: shot, Repro: repro(is.Trace)})
		}
		for _, e := range errs {
			t.noteFull(store.Note{Source: t.src(), Kind: "crash", Text: "an error showed up while " + what + ": " + clip(e, 300), Shot: shot, Repro: repro(out.Trace)})
		}
		if len(out.Deaths) > 0 && rr.DiedAt < 0 {
			d := out.Deaths[0]
			rr.DiedAt, rr.How = elapsed+d.T, d.How
			if judgeDeath && rr.DiedAt < t.dieFast().Seconds() {
				t.noteFull(store.Note{Source: t.src(), Kind: "too_hard", Text: fmt.Sprintf("random button mashing died after %.0f s (%s); a new player may die that fast too", rr.DiedAt, d.How), Shot: shot, Repro: repro(out.Trace)})
			}
			t.did("The player died %.0f s into %s (%s)", rr.DiedAt, what, d.How)
		}
		for _, sc := range out.Scenes {
			t.did("The game went to %s %.0f s into %s", sc.Scene, elapsed+sc.T, what)
		}
		if low, usual, drop := t.fpsDrop(sN); drop {
			keys := ""
			if out.MinKeys != "" {
				keys = " (pressing " + out.MinKeys + ")"
			}
			t.note("slow", fmt.Sprintf("the frame rate fell to %.0f FPS while %s%s; it was about %.0f", low, what, keys, usual), "", shot)
		}
		t.did("Mashed %d keys and clicks for %.0f s", out.Inputs, chunk)
		elapsed += math.Max(out.Seconds, chunk)
	}
	return rr, nil
}

func (t *tester) dieFast() time.Duration {
	if t.m.cfg.DieFast > 0 {
		return t.m.cfg.DieFast
	}
	return 15 * time.Second
}

func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(math.Round(p * float64(len(sorted)-1)))
	return sorted[i]
}

// rounds mashes several times with different seeds, restarting the game in
// between, and sums up deaths and frame rate (playtest-lab: bots over many
// seeds, then p10/p50/p90).
func (t *tester) rounds() error {
	n := t.req.Rounds
	if n <= 1 {
		_, err := t.mash(t.req.Seconds, "mashing buttons", t.req.Seed, true)
		return err
	}
	var died, fps []float64
	how := ""
	for i := 0; i < n; i++ {
		if i > 0 {
			if err := t.launch(); err != nil {
				return err
			}
		}
		rr, err := t.mash(t.req.Seconds, fmt.Sprintf("mashing buttons (round %d of %d)", i+1, n), t.req.Seed+int64(i)*1000, false)
		if err != nil {
			return err
		}
		if rr.DiedAt >= 0 {
			died = append(died, rr.DiedAt)
			how = rr.How
		}
		if rr.MinFPS > 0 {
			fps = append(fps, rr.MinFPS)
		}
	}
	sort.Float64s(died)
	sort.Float64s(fps)
	met := map[string]any{"rounds": n, "died_in": len(died), "seconds_each": t.req.Seconds}
	if len(died) > 0 {
		met["died_p10_s"], met["died_median_s"], met["died_p90_s"] = round1(pct(died, .1)), round1(pct(died, .5)), round1(pct(died, .9))
	}
	if len(fps) > 0 {
		met["min_fps_median"] = round1(pct(fps, .5))
	}
	t.m.mu.Lock()
	t.p.Metrics = met
	t.m.mu.Unlock()
	fast := 0
	for _, d := range died {
		if d < t.dieFast().Seconds() {
			fast++
		}
	}
	if fast*2 >= n && fast > 0 {
		t.note("too_hard", fmt.Sprintf("random button mashing died in %d of %d rounds, half of them within %.0f s (%s)", len(died), n, pct(died, .5), how), "", 0)
	}
	if len(died) == 0 {
		t.did("%d rounds: never died", n)
	} else {
		t.did("%d rounds: died in %d, median after %.0f s", n, len(died), pct(died, .5))
	}
	return nil
}

// pickPreset turns "auto" into a preset that fits what the scan saw.
func pickPreset(name string, s scanResult) string {
	if name != "auto" {
		return name
	}
	switch {
	case s.Player.Path == "":
		return "menus"
	case s.Player.Dim == 3:
		return "3d"
	case s.Player.SideView:
		return "platformer"
	}
	return "topdown"
}

// runScript runs one playtest script (a preset, the game's own test file,
// or a pasted script) on a freshly started game.
func (t *tester) runScript(label string, cfg map[string]any, src string, fresh bool) error {
	if fresh && !t.req.KeepGame {
		if err := t.launch(); err != nil {
			return err
		}
	}
	res, err := t.bot("user", cfg, src, 100*time.Second)
	if err != nil {
		if gameGone(err.Error()) {
			return t.crashed("running "+label, err.Error())
		}
		t.note("other", label+" didn't run: "+clip(err.Error(), 300), "", 0)
		t.did("✗ %s didn't run: %v", label, err)
		return nil
	}
	if res["skipped"] == true {
		return nil
	}
	n := t.notesFrom(res, 0)
	for _, e := range t.newErrors() {
		t.note("crash", label+" hit an error in the game: "+clip(e, 300), "", 0)
	}
	if n == 0 {
		t.did("✓ %s: nothing wrong", label)
	} else {
		t.did("✗ %s: %d notes", label, n)
	}
	return nil
}

// scripts runs the preset, a pasted script, and the game's own tests
// (bmo/playtest.gd, bmo/tests/*.gd, bmo/replays/*.gd).
func (t *tester) scripts() error {
	if p := t.req.Preset; p != "" && p != "none" {
		name := pickPreset(p, t.scan)
		if src, ok := presetSource(name); ok {
			if err := t.runScript("the "+name+" preset test", nil, src, true); err != nil {
				return err
			}
		}
	}
	if strings.TrimSpace(t.req.Script) != "" {
		if err := t.runScript("the pasted playtest script", nil, t.req.Script, true); err != nil {
			return err
		}
	}
	tests := t.scan.Tests
	if len(tests) > 20 {
		t.did("Only the first 20 of the game's %d test files", len(tests))
		tests = tests[:20]
	}
	for _, f := range tests {
		if err := t.runScript(strings.TrimPrefix(f, "res://"), map[string]any{"file": f, "optional": true}, "", true); err != nil {
			return err
		}
	}
	if len(tests) == 0 && t.req.Level == "advanced" {
		t.did("The game has no tests of its own (add bmo/tests/*.gd, see docs/playtest.md)")
	}
	return nil
}

func (t *tester) notesFrom(res map[string]any, shot int) int {
	var notes []scanIssue
	remarshal(res["notes"], &notes)
	for _, n := range notes {
		t.noteFrom("script", n.Kind, n.Text, n.Where, shot, "")
	}
	return len(notes)
}

// ---------- to-do lists ----------

type todoStep struct {
	N    int
	Line string
	Verb string
	Args []string
	Src  string // the GDScript lines for play(bot), "" for shot and mash
	Call string // just the bot call, for TodoScript
	Secs int
}

var todoMarker = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)]|\[[ xX]?\])?\s*(?:\[[ xX]?\]\s*)?`)

const todoHelp = "click <button>, press <key or action>, hold <key or action> <seconds>, wait <seconds>, type <text>, click at <x> <y>, see <text>, check <node>:<property> <==|!=|<|<=|>|>=> <value>, mash <seconds>, shot"

func gdStr(s string) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s)
	return strings.TrimSpace(b.String())
}

func unquote(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	return s
}

func secsArg(s string) (float64, error) {
	s = strings.TrimSuffix(strings.TrimSuffix(strings.TrimSpace(s), "s"), "sec")
	f, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || f < 0 || f > 60 {
		return 0, fmt.Errorf("wants seconds from 0 to 60")
	}
	return f, nil
}

var checkLine = regexp.MustCompile(`^(\S+?):(\S+)\s*(==|!=|<=|>=|<|>|=)\s*(.+)$`)

// parseTodo reads a to-do list: one step a line, list markers and
// checkboxes allowed, # for comments.
func parseTodo(text string) ([]todoStep, error) {
	var out []todoStep
	for i, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(todoMarker.ReplaceAllString(raw, ""))
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, "//") {
			continue
		}
		verb, rest, _ := strings.Cut(line, " ")
		verb = strings.ToLower(verb)
		rest = strings.TrimSpace(rest)
		st := todoStep{N: len(out) + 1, Line: clip(line, 200), Verb: verb}
		label := gdStr(fmt.Sprintf("step %d (%s)", st.N, st.Line))
		bad := func(why string) error {
			return fmt.Errorf("to-do line %d (%q): %s. Steps are: %s", i+1, clip(line, 80), why, todoHelp)
		}
		switch verb {
		case "click", "tap":
			if strings.HasPrefix(strings.ToLower(rest), "at ") {
				xy := strings.Fields(rest[3:])
				if len(xy) != 2 {
					return nil, bad("click at wants x and y")
				}
				x, e1 := strconv.ParseFloat(xy[0], 64)
				y, e2 := strconv.ParseFloat(xy[1], 64)
				if e1 != nil || e2 != nil {
					return nil, bad("click at wants numbers")
				}
				st.Src = fmt.Sprintf("await bot.click_at(%g, %g)", x, y)
				break
			}
			if rest == "" {
				return nil, bad("click what?")
			}
			st.Src = fmt.Sprintf("await bot.click(%s)", gdStr(unquote(rest)))
		case "press", "hold":
			f := strings.Fields(rest)
			if len(f) == 0 {
				return nil, bad(verb + " what?")
			}
			s := 0.08
			if verb == "hold" {
				if len(f) < 2 {
					return nil, bad("hold wants a key and seconds, e.g. hold Right 2")
				}
				v, err := secsArg(f[len(f)-1])
				if err != nil {
					return nil, bad("hold " + err.Error())
				}
				s, f = v, f[:len(f)-1]
			}
			st.Src = fmt.Sprintf("await bot.todo_hold(%s, %g)", gdStr(unquote(strings.Join(f, " "))), s)
		case "wait":
			v, err := secsArg(rest)
			if err != nil {
				return nil, bad("wait " + err.Error())
			}
			st.Src = fmt.Sprintf("await bot.wait(%g)", v)
		case "type":
			if rest == "" {
				return nil, bad("type what?")
			}
			st.Src = fmt.Sprintf("await bot.type_text(%s)", gdStr(unquote(rest)))
		case "see", "expect":
			if rest == "" {
				return nil, bad("see what text?")
			}
			st.Src = fmt.Sprintf("await bot.todo_see(%s)", gdStr(unquote(rest)))
		case "check":
			m := checkLine.FindStringSubmatch(rest)
			if m == nil {
				return nil, bad("check wants node:property, a comparison and a value, e.g. check Player:health == 90")
			}
			op := m[3]
			if op == "=" {
				op = "=="
			}
			raw := strings.TrimSpace(m[4])
			val := unquote(raw)
			lit := gdStr(val)
			if val == raw { // quoted values stay text
				if _, err := strconv.ParseFloat(val, 64); err == nil {
					lit = val
				} else if val == "true" || val == "false" {
					lit = val
				}
			}
			st.Src = fmt.Sprintf("bot.todo_check(%s, %s, %s, %s)", gdStr(m[1]), gdStr(m[2]), gdStr(op), lit)
		case "mash", "play":
			v, err := secsArg(rest)
			if err != nil || v < 1 {
				return nil, bad(verb + " wants seconds from 1 to 60")
			}
			st.Secs = int(math.Ceil(v))
		case "shot", "screenshot":
		default:
			return nil, bad("B.M.O doesn't know " + strconv.Quote(verb) + " (plain-English goals are for an agent: give them to it with the playtest prompt)")
		}
		st.Call = st.Src
		if st.Src != "" {
			st.Src = "extends RefCounted\n\nfunc play(bot) -> void:\n\tbot.step(" + label + ")\n\t" + st.Src + "\n"
		}
		out = append(out, st)
		if len(out) > 100 {
			return nil, fmt.Errorf("a to-do list has at most 100 steps")
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("the to-do list is empty. Steps are: %s", todoHelp)
	}
	return out, nil
}

func (t *tester) runTodo(steps []todoStep) error {
	if res, err := t.bot("scan", nil, "", 20*time.Second); err == nil {
		remarshal(res, &t.scan)
	}
	for _, st := range steps {
		before := t.found()
		switch {
		case st.Verb == "shot" || st.Verb == "screenshot":
			if n := t.shot("todo"); n > 0 {
				t.did("✓ step %d: screenshot %d", st.N, n)
			} else {
				t.did("✗ step %d: no screenshot", st.N)
			}
			continue
		case st.Secs > 0:
			if _, err := t.mash(st.Secs, fmt.Sprintf("step %d (%s)", st.N, st.Line), t.req.Seed+int64(st.N), true); err != nil {
				return err
			}
		default:
			res, err := t.bot("user", nil, st.Src, 90*time.Second)
			if err != nil {
				if gameGone(err.Error()) {
					if err := t.crashed(fmt.Sprintf("step %d (%s)", st.N, st.Line), err.Error()); err != nil {
						return err
					}
					continue
				}
				t.note("other", fmt.Sprintf("step %d %q didn't run: %s", st.N, st.Line, clip(err.Error(), 300)), "", 0)
				t.did("✗ step %d: %s: %v", st.N, st.Line, err)
				continue
			}
			t.notesFrom(res, 0)
			for _, e := range t.newErrors() {
				t.note("crash", fmt.Sprintf("step %d %q gave an error: %s", st.N, st.Line, clip(e, 300)), "", 0)
			}
		}
		if t.found() > before {
			t.did("✗ step %d: %s", st.N, st.Line)
		} else {
			t.did("✓ step %d: %s", st.N, st.Line)
		}
	}
	t.shot("end")
	t.did("Done: %d new notes", t.found())
	return nil
}

// ReplayScript turns a note's recorded inputs into a playtest script the
// game keeps in bmo/replays/ (godot-playtest's "freeze a verified session
// into a test"). Every playtest plays it back and files the problem again
// while it is still there.
func ReplayScript(n store.Note) (string, error) {
	if n.Repro == "" {
		return "", fmt.Errorf("note %d has no recorded inputs to replay (only notes from button presses and mashing have them)", n.N)
	}
	var rp struct {
		Trace []map[string]any `json:"trace"`
	}
	if err := json.Unmarshal([]byte(n.Repro), &rp); err != nil || len(rp.Trace) == 0 {
		return "", fmt.Errorf("note %d's recorded inputs can't be read", n.N)
	}
	// Only known fields, each as a plain value, go into the script.
	var lines []string
	for _, e := range rp.Trace {
		t, _ := e["t"].(float64)
		switch {
		case e["key"] != nil:
			k, _ := e["key"].(string)
			down, _ := e["down"].(bool)
			lines = append(lines, fmt.Sprintf("\t{\"t\": %g, \"key\": %s, \"down\": %t},", t, gdStr(k), down))
		case e["click"] != nil:
			c, _ := e["click"].(string)
			lines = append(lines, fmt.Sprintf("\t{\"t\": %g, \"click\": %s},", t, gdStr(c)))
		case e["click_at"] != nil:
			xy, _ := e["click_at"].([]any)
			if len(xy) == 2 {
				x, _ := xy[0].(float64)
				y, _ := xy[1].(float64)
				lines = append(lines, fmt.Sprintf("\t{\"t\": %g, \"click_at\": [%g, %g]},", t, x, y))
			}
		}
	}
	summary := strings.ReplaceAll(clip(n.Text, 200), "\n", " ")
	return fmt.Sprintf(`extends RefCounted
## B.M.O replay test for note %d on run %s (%s):
##   %s
## Save it in the game as res://bmo/replays/<name>.gd. Every B.M.O
## playtest plays these inputs back from the start of the game and files a
## note again if anything goes wrong. Delete the file once it's fixed for
## good, or keep it to catch the bug coming back.

const NOTE := %s
const TRACE := [
%s
]


func play(bot) -> void:
	var r = await bot.replay(TRACE)
	for i in r.issues:
		bot.note(i.kind, "replay of \"" + NOTE + "\": " + i.text, i.where)
`, n.N, n.RunID, n.Kind, summary, gdStr(summary), strings.Join(lines, "\n")), nil
}

// ReplayName is a file name for a note's replay test.
func ReplayName(n store.Note) string {
	words := regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(n.Text), "_")
	words = strings.Trim(words, "_")
	if len(words) > 40 {
		words = strings.TrimRight(words[:40], "_")
	}
	return fmt.Sprintf("%s_%s.gd", n.Kind, words)
}

var safeName = regexp.MustCompile(`[^a-z0-9_]+`)
var ctlChars = regexp.MustCompile("[\\x00-\\x1f\\x7f\u2028\u2029]")

// TestName makes a file name for a game test from what a person typed.
func TestName(name string) string {
	n := strings.Trim(safeName.ReplaceAllString(strings.ToLower(strings.TrimSpace(name)), "_"), "_")
	if len(n) > 40 {
		n = strings.TrimRight(n[:40], "_")
	}
	if n == "" {
		n = "my_test"
	}
	return n + ".gd"
}

// TodoScript turns a to-do list into a game test for bmo/tests/, so a
// list someone clicked together on the dashboard keeps running on every
// playtest. It goes through the same parser as a to-do run: every value is
// a quoted string or a number, never code.
func TodoScript(todo, name string) (string, error) {
	steps, err := parseTodo(todo)
	if err != nil {
		return "", err
	}
	file := TestName(name)
	var b strings.Builder
	fmt.Fprintf(&b, "extends RefCounted\n## B.M.O game test %q, made from a to-do list.\n", strings.TrimSuffix(file, ".gd"))
	b.WriteString("## Save it in the game as res://bmo/tests/" + file + ". Every B.M.O playtest\n")
	b.WriteString("## runs it on a fresh start of the game and files a note when a step fails.\n##\n")
	for _, st := range steps {
		fmt.Fprintf(&b, "##   %d. %s\n", st.N, ctlChars.ReplaceAllString(st.Line, " "))
	}
	b.WriteString("\n\nfunc play(bot) -> void:\n")
	for _, st := range steps {
		label := gdStr(fmt.Sprintf("step %d (%s)", st.N, st.Line))
		switch {
		case st.Verb == "shot" || st.Verb == "screenshot":
			fmt.Fprintf(&b, "\t# step %d: screenshots are only taken in to-do runs\n", st.N)
		case st.Secs > 0:
			fmt.Fprintf(&b, "\tbot.step(%s)\n\tvar r%d = await bot.mash(%d.0)\n\tfor i in r%d.issues:\n\t\tbot.note(i.kind, i.text, i.where)\n", label, st.N, st.Secs, st.N)
		default:
			fmt.Fprintf(&b, "\tbot.step(%s)\n\t%s\n", label, st.Call)
		}
	}
	return b.String(), nil
}

// ReplayFiles gives every note's replay test, for the game's bmo/replays/.
func ReplayFiles(notes []store.Note) map[string]string {
	out := map[string]string{}
	for _, n := range notes {
		src, err := ReplayScript(n)
		if err != nil {
			continue
		}
		name := ReplayName(n)
		if _, dup := out[name]; dup {
			name = strings.TrimSuffix(name, ".gd") + "_" + strconv.Itoa(n.N) + ".gd"
		}
		out[name] = src
	}
	return out
}

// Scan looks at the running game without playing it: buttons, input
// actions, the player, health and resource values and the game's tests.
// The dashboard's test builder and agents writing tests use it to pick
// names that exist. It starts the game when it isn't running.
func (m *Manager) Scan(ctx context.Context, id string) (map[string]any, error) {
	r, err := m.db.GetRun(id)
	if err != nil {
		return nil, fmt.Errorf("no run %s", id)
	}
	if !r.Active() {
		return nil, fmt.Errorf("run %s has ended (%s)", id, r.Status)
	}
	m.mu.Lock()
	busy := m.tests[id] != nil && m.tests[id].State == "running"
	m.mu.Unlock()
	if busy {
		return nil, fmt.Errorf("a playtest is running on run %s; look again when it's done", id)
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	t := &tester{m: m, id: id, p: &PlaytestStatus{}, by: "bmo-bot scan", ctx: ctx}
	res, err := t.bot("scan", nil, "", 20*time.Second)
	if err != nil && gameGone(err.Error()) {
		if err := t.launch(); err != nil {
			return nil, err
		}
		res, err = t.bot("scan", nil, "", 20*time.Second)
	}
	if err != nil {
		return nil, err
	}
	out := map[string]any{}
	for _, k := range []string{"scene", "viewport", "buttons", "actions", "player", "health", "resources", "tests"} {
		if v, ok := res[k]; ok {
			out[k] = v
		}
	}
	return out, nil
}
