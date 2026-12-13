package lab

import (
	"bytes"
	"context"
	_ "embed"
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

// pause is how long the bot lets the game settle after starting it or
// pressing a button (tests make it short).
var pause = time.Second

// Playtest levels, from simplest to most thorough. An agent playing the game
// over MCP is the fourth level; it files notes with bmo_note.
var PlaytestLevels = []string{"basic", "todo", "advanced"}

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

// StartPlaytest checks the request and starts the playtest in the
// background. Wait on the returned channel, or poll PlaytestOf.
func (m *Manager) StartPlaytest(id string, req PlaytestRequest, by string) (<-chan struct{}, error) {
	req.Level = strings.ToLower(strings.TrimSpace(req.Level))
	if req.Level == "" {
		req.Level = "basic"
		if strings.TrimSpace(req.Todo) != "" {
			req.Level = "todo"
		}
	}
	if !contains(PlaytestLevels, req.Level) {
		return nil, fmt.Errorf("level must be basic, todo or advanced (an agent playing over MCP is the fourth level: play, then file bmo_note)")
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
	r, err := m.db.GetRun(id)
	if err != nil {
		return nil, fmt.Errorf("no run %s", id)
	}
	if !r.Active() {
		return nil, fmt.Errorf("run %s has ended (%s); start a new one to playtest", id, r.Status)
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
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		t := &tester{m: m, id: id, req: req, p: p, by: "bmo-bot " + req.Level, ctx: ctx}
		err := t.run(steps)
		m.mu.Lock()
		p.Ended = time.Now()
		p.State = "done"
		if err != nil {
			p.State, p.Error = "failed", err.Error()
		}
		m.mu.Unlock()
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
	sampleN   int64 // newest probe row when the playtest started
	relaunch  int
	scan      scanResult
	firstDied bool
}

func (t *tester) did(format string, a ...any) {
	t.m.mu.Lock()
	t.p.Did = append(t.p.Did, fmt.Sprintf(format, a...))
	t.m.mu.Unlock()
}

func (t *tester) note(kind, text, where string, shot int) {
	src := "bot"
	if t.req.Level == "todo" {
		src = "script"
	}
	t.noteFrom(src, kind, text, where, shot, "")
}

func (t *tester) found() int {
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	return t.p.Found
}

func (t *tester) noteFrom(src, kind, text, where string, shot int, severity string) {
	_, added, err := t.m.AddNote(store.Note{RunID: t.id, By: t.by, Source: src, Kind: kind, Text: text, Where: where, Shot: shot, Severity: severity})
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
	obj, isErr, text, err := t.call("run_script", map[string]any{"script": fillBot(job, cfg, src), "timeout": timeout.Milliseconds()})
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
	for _, w := range []string{"exited", "not running", "no session", "no runtime session", "no active session", "bridge", "crash", "connection refused"} {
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
	Kind  string `json:"kind"`
	Text  string `json:"text"`
	Where string `json:"where"`
}

type scanResult struct {
	Buttons []scanButton `json:"buttons"`
	Actions []string     `json:"actions"`
	Player  struct {
		Path string `json:"path"`
		Name string `json:"name"`
		Dim  int    `json:"dim"`
	} `json:"player"`
	Health []map[string]any `json:"health"`
	Issues []scanIssue      `json:"issues"`
	Notes  []scanIssue      `json:"notes"`
}

func remarshal(in any, out any) {
	b, _ := json.Marshal(in)
	_ = json.Unmarshal(b, out)
}

var quitButton = regexp.MustCompile(`(?i)\b(quit|exit|close game|leave game)\b`)

func (t *tester) run(steps []todoStep) error {
	t.logN = t.m.db.LastLogN(t.id)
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
	t.did("Looked at the screen: %d buttons, %s", len(t.scan.Buttons), playerWord(t.scan))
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

	// 4. Mash buttons.
	if err := t.mash(t.req.Seconds, "mashing buttons"); err != nil {
		return err
	}

	// 5. The game's own playtest script (advanced).
	if deep {
		if err := t.userScript(); err != nil {
			return err
		}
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
			t.note("control", fmt.Sprintf("the %q button doesn't work: %s", label, why), where, 0)
			t.did("✗ pressed %q: nothing happened", label)
		case res["wired"] != true:
			t.note("control", fmt.Sprintf("the %q button does nothing: nothing is connected to it", label), where, 0)
			t.did("✗ pressed %q: nothing is connected to it", label)
		default:
			t.did("✓ pressed %q", label)
		}
		for _, e := range t.newErrors() {
			t.note("crash", fmt.Sprintf("pressing %q gave an error: %s", label, clip(e, 300)), where, 0)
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

// mash presses random keys, actions and spots for seconds, in pieces of up
// to 15 s, watching the player, health, errors and frame rate.
func (t *tester) mash(seconds int, what string) error {
	left := float64(seconds)
	elapsed := 0.0
	piece := 0
	for left > 0.5 {
		chunk := math.Min(left, 15)
		left -= chunk
		piece++
		sN := t.m.db.LastSampleN(t.id)
		cfg := map[string]any{"seconds": chunk, "seed": t.req.Seed + int64(piece), "actions": t.scan.Actions, "health": t.scan.Health, "clicks": true}
		res, err := t.bot("mash", cfg, "", time.Duration(chunk+20)*time.Second)
		if err != nil {
			if gameGone(err.Error()) {
				if err := t.crashed(what, err.Error()); err != nil {
					return err
				}
				continue
			}
			t.did("✗ couldn't mash: %v", err)
			return nil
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
			MinKeys string  `json:"min_fps_keys"`
			Seconds float64 `json:"seconds"`
		}
		remarshal(res, &out)
		errs := t.newErrors()
		shot := 0
		if len(out.Issues) > 0 || len(errs) > 0 || len(out.Deaths) > 0 {
			shot = t.shot("mash")
		}
		for _, is := range out.Issues {
			t.note(is.Kind, is.Text, is.Where, shot)
		}
		for _, e := range errs {
			t.note("crash", "an error showed up while "+what+": "+clip(e, 300), "", shot)
		}
		if len(out.Deaths) > 0 && !t.firstDied {
			t.firstDied = true
			d := out.Deaths[0]
			at := elapsed + d.T
			fast := t.m.cfg.DieFast
			if fast <= 0 {
				fast = 15 * time.Second
			}
			if at < fast.Seconds() {
				t.note("too_hard", fmt.Sprintf("random button mashing died after %.0f s (%s); a new player may die that fast too", at, d.How), "", shot)
			}
			t.did("The player died %.0f s into %s (%s)", at, what, d.How)
		}
		for _, s := range out.Scenes {
			t.did("The game went to %s %.0f s into %s", s.Scene, elapsed+s.T, what)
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

func (t *tester) userScript() error {
	cfg := map[string]any{"file": "res://bmo/playtest.gd", "optional": true}
	src := t.req.Script
	res, err := t.bot("user", cfg, src, 100*time.Second)
	if err != nil {
		if gameGone(err.Error()) {
			return t.crashed("running the playtest script", err.Error())
		}
		t.note("other", "the playtest script didn't run: "+clip(err.Error(), 300), "", 0)
		t.did("✗ the playtest script didn't run: %v", err)
		return nil
	}
	if res["skipped"] == true {
		t.did("No playtest script (add bmo/playtest.gd to the game, or pass script)")
		return nil
	}
	n := t.notesFrom(res, 0)
	for _, e := range t.newErrors() {
		t.note("crash", "the playtest script hit an error in the game: "+clip(e, 300), "", 0)
	}
	t.did("Ran the playtest script: %d notes", n)
	return nil
}

// ---------- to-do lists ----------

type todoStep struct {
	N    int
	Line string
	Verb string
	Args []string
	Src  string // the GDScript lines for play(bot), "" for shot and mash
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
			if err := t.mash(st.Secs, fmt.Sprintf("step %d (%s)", st.N, st.Line)); err != nil {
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
