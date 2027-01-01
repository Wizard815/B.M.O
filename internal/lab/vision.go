package lab

// The vision playtester: a game-playing model (Lumine2, a Qwen3.5-9B
// finetune that looks at 720p frames at 5 Hz and answers with 200 ms of
// keyboard and mouse) plays the game by sight. B.M.O runs the game in
// lockstep: the game is paused while the model thinks, then runs exactly
// 200 ms of game time with the model's keys held, then pauses again for the
// next frame. So a slow model (an MI50 through Argos, a few seconds a step)
// sees the same game a fast one (an H100 at 100 ms) would.
//
// Two ways to serve it (Config.VisionServer):
//   - "argos": an OpenAI-compatible /v1 (Argos with the Lumine2 GGUF on
//     llama.cpp). B.M.O keeps the frame history itself and sends it each
//     step, growing to VisionHistory frames and then starting over (the
//     sawtooth reset), so llama.cpp's prompt cache keeps hitting.
//   - "lumine": the official Lumine2 server (FP8, NVIDIA RTX 40/50 or
//     H100), which keeps the history itself: B.M.O sends one frame a step.
//
// Every model call goes through VisionURL; nothing else leaves B.M.O.

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed vision_prompt.txt
var visionPrompt string

// lumineKeys maps every key name Lumine2 may output (case-insensitive) to
// the name Godot's OS.find_keycode_from_string knows. Mouse buttons stay
// LB, RB and MB; the in-game bot clicks them at its cursor.
var lumineKeys = func() map[string]string {
	m := map[string]string{
		"lb": "LB", "rb": "RB", "mb": "MB",
		"zero": "0", "one": "1", "two": "2", "three": "3", "four": "4",
		"five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9",
		"caps": "CapsLock", "esc": "Escape", "escape": "Escape",
		"alt": "Alt", "lalt": "Alt", "ralt": "Alt",
		"ctrl": "Ctrl", "lctrl": "Ctrl", "rctrl": "Ctrl",
		"shift": "Shift", "lshift": "Shift", "rshift": "Shift",
		"space": "Space", "tab": "Tab", "backspace": "Backspace", "enter": "Enter",
		"printscreen": "Print", "insert": "Insert", "delete": "Delete",
		"pageup": "PageUp", "pagedown": "PageDown", "end": "End", "home": "Home",
		"left": "Left", "up": "Up", "right": "Right", "down": "Down",
		";": "Semicolon", "=": "Equal", ",": "Comma", "-": "Minus", ".": "Period",
		"/": "Slash", "`": "QuoteLeft", "[": "BracketLeft", "\\": "BackSlash",
		"]": "BracketRight", "'": "Apostrophe",
	}
	for c := 'a'; c <= 'z'; c++ {
		m[string(c)] = strings.ToUpper(string(c))
	}
	for i := 1; i <= 12; i++ {
		m["f"+strconv.Itoa(i)] = "F" + strconv.Itoa(i)
	}
	return m
}()

// godotToLumine is the other way, for describing the game's controls in
// the words the model was trained on.
var godotToLumine = func() map[string]string {
	m := map[string]string{}
	for k, v := range lumineKeys {
		switch k {
		case "escape", "lalt", "ralt", "lctrl", "rctrl", "lshift", "rshift":
			continue
		}
		name := k
		switch {
		case len(k) == 1 && k[0] >= 'a' && k[0] <= 'z':
			name = strings.ToUpper(k)
		case k == "lb" || k == "rb" || k == "mb":
			name = strings.ToUpper(k)
		case len(k) > 1:
			name = map[string]string{"zero": "Zero", "one": "One", "two": "Two", "three": "Three", "four": "Four", "five": "Five", "six": "Six", "seven": "Seven", "eight": "Eight", "nine": "Nine", "caps": "Caps", "esc": "Esc", "alt": "Alt", "ctrl": "Ctrl", "shift": "Shift", "space": "Space", "tab": "Tab", "backspace": "Backspace", "enter": "Enter", "printscreen": "PrintScreen", "insert": "Insert", "delete": "Delete", "pageup": "PageUp", "pagedown": "PageDown", "end": "End", "home": "Home", "left": "Left", "up": "Up", "right": "Right", "down": "Down"}[k]
			if name == "" {
				name = strings.ToUpper(k) // F1..F12
			}
		}
		m[strings.ToLower(v)] = name
	}
	m["escape"] = "Esc"
	m["kp enter"] = "Enter"
	return m
}()

// VisionAction is one 200 ms step: mouse movement and wheel for the whole
// step, and the keys held in each of six 33 ms slices (Godot key names).
type VisionAction struct {
	DX, DY, Wheel int
	Chunks        [6][]string
}

var visionInt = regexp.MustCompile(`^[+-]?[0-9]+$`)

const (
	tStart  = "<|action_start|>"
	tEnd    = "<|action_end|>"
	tSep    = "<|action_sep|>"
	thStart = "<|thought_start|>"
	thEnd   = "<|thought_end|>"
)

// parseLumine reads a Lumine2 reply: an optional thought, then exactly one
// action block. It follows the rules of Lumine2's action_protocol.py, and
// only lets through key names from the model's list, so a reply can never
// press anything else.
func parseLumine(reply string) (string, VisionAction, error) {
	var a VisionAction
	reply = strings.TrimSpace(reply)
	if strings.Count(reply, tStart) != 1 || strings.Count(reply, tEnd) != 1 {
		return "", a, fmt.Errorf("the reply needs exactly one %s ... %s block", tStart, tEnd)
	}
	before, rest, _ := strings.Cut(reply, tStart)
	body, after, _ := strings.Cut(rest, tEnd)
	for _, tok := range []string{"<|im_end|>", "<|endoftext|>", "</s>", "</think>"} {
		after = strings.ReplaceAll(after, tok, "")
	}
	if strings.TrimSpace(after) != "" {
		return "", a, fmt.Errorf("text after %s", tEnd)
	}
	thought := before
	thought = regexp.MustCompile(`(?s)<think>.*?</think>`).ReplaceAllString(thought, "")
	for _, tok := range []string{thStart, thEnd, "<|im_start|>", "assistant\n", "<think>", "</think>"} {
		thought = strings.ReplaceAll(thought, tok, "")
	}
	thought = strings.TrimSpace(thought)
	parts := strings.Split(body, tSep)
	if len(parts) < 2 || len(parts) > 7 {
		return thought, a, fmt.Errorf("an action has the mouse part and 1 to 6 key slices, not %d parts", len(parts))
	}
	nums := strings.Fields(parts[0])
	if len(nums) != 3 {
		return thought, a, fmt.Errorf("the mouse part needs dx dy wheel")
	}
	var v [3]int
	for i, s := range nums {
		if !visionInt.MatchString(s) {
			return thought, a, fmt.Errorf("mouse value %q isn't a whole number", s)
		}
		v[i], _ = strconv.Atoi(s)
	}
	if abs(v[0]) > 10000 || abs(v[1]) > 10000 || abs(v[2]) > 120 {
		return thought, a, fmt.Errorf("mouse values out of range (dx, dy within 10000, wheel within 120)")
	}
	a.DX, a.DY, a.Wheel = v[0], v[1], v[2]
	for i, p := range parts[1:] {
		seen := map[string]bool{}
		for _, k := range strings.Fields(p) {
			g, ok := lumineKeys[strings.ToLower(k)]
			if !ok {
				return thought, a, fmt.Errorf("unknown key %q", clip(k, 20))
			}
			if !seen[g] {
				seen[g] = true
				a.Chunks[i] = append(a.Chunks[i], g)
			}
		}
	}
	return thought, a, nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// visionControl is one of the game's input actions with its keys (Godot
// key names), from the game's InputMap.
type visionControl struct {
	Action string   `json:"action"`
	Keys   []string `json:"keys"`
}

var builtinActionWords = map[string]string{
	"ui_accept": "Confirm / accept", "ui_cancel": "Back / cancel / pause", "ui_select": "Select",
	"ui_left": "Left / move left", "ui_right": "Right / move right", "ui_up": "Up / move up", "ui_down": "Down / move down",
}

// controlsText describes the game's controls the way Lumine2's game prompts
// do ("Move left: A"), from the game's own InputMap, so nobody has to write
// a prompt per game.
func controlsText(cs []visionControl, buttons int) string {
	var lines []string
	for _, c := range controlBindings(cs, godotToLumine) {
		lines = append(lines, c.what+": "+strings.Join(c.keys, " / "))
	}
	if buttons > 0 {
		lines = append(lines, "Press buttons on screen: move the mouse onto them (dx, dy) and click LB")
	}
	if len(lines) == 0 {
		return "No controls are set up in the game's input map; try the arrow keys, WASD, Space, Enter and the mouse."
	}
	return strings.Join(lines, "\n")
}

type controlBinding struct {
	what string
	keys []string
}

// controlBindings lists what each input action does and its keys, in the
// words of one model (names maps Godot key names to the model's).
func controlBindings(cs []visionControl, names map[string]string) []controlBinding {
	var out []controlBinding
	add := func(what string, keys []string) {
		var got []string
		seen := map[string]bool{}
		for _, k := range keys {
			n := names[strings.ToLower(strings.TrimSpace(k))]
			if n != "" && !seen[n] {
				seen[n] = true
				got = append(got, n)
			}
		}
		if len(got) > 0 {
			out = append(out, controlBinding{what, got})
		}
	}
	var game, ui []visionControl
	for _, c := range cs {
		if strings.HasPrefix(c.Action, "ui_") {
			if _, ok := builtinActionWords[c.Action]; ok {
				ui = append(ui, c)
			}
			continue
		}
		game = append(game, c)
	}
	sort.SliceStable(game, func(i, j int) bool { return game[i].Action < game[j].Action })
	for _, c := range game {
		w := strings.NewReplacer("_", " ", "-", " ").Replace(c.Action)
		add(strings.ToUpper(w[:1])+w[1:], c.Keys)
	}
	for _, c := range ui {
		add(builtinActionWords[c.Action], c.Keys)
	}
	return out
}

// visionSystem fills the prompt template.
func visionSystem(game, controls, mode, goal string) string {
	m := "Adaptive Thinking"
	if mode == "instant" {
		m = "Instant"
	}
	r := strings.NewReplacer("<game>", oneLine(game, 120), "<controls>", controls, "<thinking_mode>", m, "<instruction>", oneLine(goal, 600))
	out := r.Replace(visionPrompt)
	if mode != "instant" {
		out = strings.TrimRight(out, "\n") + strings.Replace(lumineEnding, "<history_rounds>", strconv.Itoa(lumineRounds), 1)
	}
	return out
}

func oneLine(s string, n int) string {
	return clip(strings.Join(strings.Fields(s), " "), n)
}

// visionClient talks to the model server.
type visionClient struct {
	url, key, server, model, mode string
	history                       int
	hc                            *http.Client
	turns                         []map[string]any // past user/assistant turns (argos server)
	past                          []map[string]any // Lumine2: turns that had a thought
	asked                         bool             // Lumine2: at least one step was asked
	sinceThought, idle            int              // Lumine2: steps since a thought, steps with nothing pressed
	gs                            bool             // GameScaling's format (vision_gamescaling.go)
}

type visionReply struct {
	Text string
	Took time.Duration
}

func (c *visionClient) ask(ctx context.Context, system, frame string) (visionReply, error) {
	img := map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64," + frame}}
	content := []any{img}
	if c.gs {
		content = []any{map[string]any{"type": "text", "text": gsUserText}, img}
	}
	user := map[string]any{"role": "user", "content": content}
	force := c.forceThought()
	c.asked = true
	msgs := []any{map[string]any{"role": "system", "content": system}}
	if c.server != "lumine" {
		for _, t := range c.past {
			msgs = append(msgs, t)
		}
		for _, t := range c.turns {
			msgs = append(msgs, t)
		}
	}
	msgs = append(msgs, user)
	if force { // the reply carries on from here
		msgs = append(msgs, map[string]any{"role": "assistant", "content": thStart})
	}
	maxTok := 512
	if c.gs {
		maxTok = 1024 // GameScaling thinks at more length
	}
	if c.mode == "instant" {
		maxTok = 96
	}
	body := map[string]any{"model": c.model, "messages": msgs, "max_tokens": maxTok, "stream": false}
	if c.mode == "instant" {
		body["action_only"] = true
	}
	if c.gs {
		// Off = the template's empty think block, the model's action-only mode.
		delete(body, "action_only")
		body["chat_template_kwargs"] = map[string]any{"enable_thinking": c.mode != "instant"}
	} else if c.server != "lumine" {
		// Lumine2 has its own thought tokens; keep Qwen's <think> out.
		body["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
		// The official server's sampling; top_k and min_p off.
		body["temperature"], body["top_p"], body["top_k"], body["min_p"] = 1.0, 0.99, 0, 0.0
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.url, "/")+"/chat/completions", bytes.NewReader(b))
	if err != nil {
		return visionReply{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Argos-Priority", "low")
	// A paused game sends near-identical requests; Argos would call that a
	// loop. The step, time and stuck limits here stop a real one.
	req.Header.Set("X-Argos-Loop-Guard", "off")
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	}
	start := time.Now()
	resp, err := c.hc.Do(req)
	if err != nil {
		return visionReply{}, fmt.Errorf("the model server didn't answer: %v", scrubKey(err.Error(), c.key))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return visionReply{}, fmt.Errorf("the model server said %d: %s", resp.StatusCode, clip(scrubKey(string(raw), c.key), 300))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return visionReply{}, fmt.Errorf("the model server gave back something that isn't a chat reply: %s", clip(string(raw), 200))
	}
	// llama-server with a Qwen template may file the whole reply, or the
	// thought, under reasoning_content.
	text := out.Choices[0].Message.Content
	if r := strings.TrimSpace(out.Choices[0].Message.ReasoningContent); r != "" {
		switch {
		case c.gs && !strings.Contains(r, tStart):
			text = r + "</think>" + text
		case c.gs:
			// Nothing but reasoning_content: llama-server filed it all there.
			if !strings.Contains(text, tStart) {
				text = r + text
			}
		case !strings.Contains(text, tStart) && strings.Contains(r, tStart):
			text = r + text
		case !strings.Contains(text, thStart) && !strings.Contains(r, tStart):
			text = thStart + r + thEnd + text
		}
	}
	if force && !strings.Contains(text, thStart) {
		text = thStart + text
	}
	if c.server != "lumine" {
		c.turns = append(c.turns, user)
	}
	return visionReply{Text: text, Took: time.Since(start)}, nil
}

// remember adds the action the game ran to the history, and starts over
// (keeping the newest frame) when the history is full: the sawtooth reset.
func (c *visionClient) remember(a *VisionAction, reply, thought string) {
	if c.server == "lumine" || len(c.turns) == 0 {
		return
	}
	if a == nil {
		c.turns = c.turns[:len(c.turns)-1] // an unreadable reply: drop its frame
		return
	}
	if !c.gs {
		c.rememberLumine(*a, strings.TrimSpace(strings.ReplaceAll(reply, "<|im_end|>", "")), thought)
		return
	}
	c.turns = append(c.turns, map[string]any{"role": "assistant", "content": gameScalingAction(*a)})
	if len(c.turns)/2 >= c.history {
		c.turns = append([]map[string]any(nil), c.turns[len(c.turns)-2:]...)
	}
}

func (c *visionClient) reset() { c.turns, c.past, c.idle, c.asked = nil, nil, 0, false }

func scrubKey(s, key string) string {
	if key == "" {
		return s
	}
	return strings.ReplaceAll(s, key, "***")
}

// VisionModels lists the models the vision server offers, Lumine ones
// first, so a person can pick one. Cached for a minute.
func (m *Manager) VisionModels(ctx context.Context) ([]string, error) {
	if m.cfg.VisionURL == "" {
		return nil, fmt.Errorf("no vision model server is set up (BMO_VISION_URL)")
	}
	visionCache.Lock()
	if time.Since(visionCache.at) < time.Minute && visionCache.list != nil {
		l := visionCache.list
		visionCache.Unlock()
		return l, nil
	}
	visionCache.Unlock()
	list := append([]string(nil), m.cfg.VisionModels...)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(m.cfg.VisionURL, "/")+"/models", nil)
	if m.cfg.VisionKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.cfg.VisionKey)
	}
	if resp, err := http.DefaultClient.Do(req); err == nil {
		var out struct {
			Data []struct {
				ID string `json:"id"`
			} `json:"data"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&out)
		resp.Body.Close()
		for _, d := range out.Data {
			if d.ID != "" && !contains(list, d.ID) {
				list = append(list, d.ID)
			}
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		li, lj := strings.Contains(strings.ToLower(list[i]), "lumine"), strings.Contains(strings.ToLower(list[j]), "lumine")
		return li && !lj
	})
	visionCache.Lock()
	visionCache.at, visionCache.list = time.Now(), list
	visionCache.Unlock()
	return list, nil
}

var visionCache struct {
	sync.Mutex
	at   time.Time
	list []string
}

// vision plays the game with the model, in lockstep, watching it the same
// way the mash does.
func (t *tester) vision() error {
	cfg := t.m.cfg
	model := t.req.Model
	if model == "" && len(cfg.VisionModels) > 0 {
		model = cfg.VisionModels[0]
	}
	if model == "" {
		if list, err := t.m.VisionModels(t.ctx); err == nil && len(list) > 0 {
			model = list[0]
		}
	}
	if model == "" && t.req.Mode != "watch" {
		return fmt.Errorf("pick a model for the vision playtest (BMO_VISION_MODELS, or model in the request)")
	}
	if turnModes[t.req.Mode] {
		if t.build {
			return fmt.Errorf("mode %s needs a Godot project: B.M.O reads the buttons and the win text from it", t.req.Mode)
		}
		return t.planVision(model)
	}
	width := cfg.VisionWidth
	if width <= 0 {
		width = 640
		if !isGameScaling(model, cfg.VisionServer) {
			width = lumineWidth
		}
	}
	hist := cfg.VisionHistory
	if hist <= 0 {
		hist = 8
	}
	if res, err := t.bot("scan", nil, "", 20*time.Second); err == nil {
		remarshal(res, &t.scan)
	}
	t.m.mu.Lock()
	if l := t.m.active[t.id]; l != nil {
		l.lockstep = true
	}
	t.m.mu.Unlock()
	defer func() {
		t.pullNow() // judge the last lines while timing is still off
		t.m.mu.Lock()
		if l := t.m.active[t.id]; l != nil {
			l.lockstep = false
		}
		t.m.mu.Unlock()
	}()
	res, err := t.bot("vstart", map[string]any{"width": width, "health": t.scan.Health, "resources": t.scan.Resources}, "", 30*time.Second)
	if err != nil {
		if gameGone(err.Error()) {
			return t.crashed("B.M.O set up the vision playtest", err.Error())
		}
		return fmt.Errorf("couldn't set the game up for the vision playtest: %v", err)
	}
	var st struct {
		Controls []visionControl `json:"controls"`
		Frame    string          `json:"frame"`
		Game     string          `json:"game"`
		Buttons  int             `json:"buttons"`
	}
	remarshal(res, &st)
	game := t.req.Game
	if game == "" {
		game = st.Game
	}
	if game == "" {
		game = "a Godot game"
	}
	goal := t.req.Goal
	if strings.TrimSpace(goal) == "" {
		goal = "Play this game like a new player: find out what to do, explore, and try to make progress."
	}
	if given, _ := parseControls(t.req.Controls); len(given) > 0 {
		st.Controls = given
	} else if len(st.Controls) == 0 {
		st.Controls = buildControls()
		st.Buttons = max(st.Buttons, 1)
	}
	systemFor := func(goal string) string {
		return visionSystem(game, controlsText(st.Controls, st.Buttons), t.req.Mode, goal)
	}
	c := &visionClient{url: cfg.VisionURL, key: cfg.VisionKey, server: cfg.VisionServer, model: model, mode: t.req.Mode, history: hist,
		hc: &http.Client{Timeout: 5 * time.Minute}}
	parse := parseLumine
	if c.gs = isGameScaling(model, cfg.VisionServer); c.gs {
		parse = parseGameScaling
		systemFor = func(goal string) string { return gameScalingSystem(game, st.Controls, st.Buttons, goal) }
		c.history = min(c.history, gsHistory)
	}
	system := systemFor(goal)
	var g *guide
	if t.req.Planner != "" {
		g = t.newGuide(game, goal)
		t.did("%s plans what to do next, every %d s of game time", g.model, guideEvery/5)
	}
	t.did("Playing by sight with %s (%s, %s server), %d s of game time in 200 ms steps; the game waits while the model looks", model, map[bool]string{true: "instant", false: "adaptive thinking"}[t.req.Mode == "instant"], orDefault(cfg.VisionServer, "argos"), t.req.Seconds)

	steps := t.req.Seconds * 5
	maxWall := cfg.VisionMaxMinutes
	if maxWall <= 0 {
		maxWall = 30
	}
	deadline := time.Now().Add(time.Duration(maxWall) * time.Minute)
	frame := st.Frame
	stop := ""
	steps0, _ := parseStart(t.req.Start)
	for _, s := range steps0 {
		t.did("Start step: %s", s.text())
		f, err := t.menuStep(s, width)
		if err != nil {
			stop = "stopped: " + clip(err.Error(), 200)
			break
		}
		if f != "" {
			frame = f
		}
	}
	menu := cfg.MenuModel != "" && frame != ""
	if menu && stop == "" {
		frame, stop = t.getIntoGame(frame, goal, width, menuTurns)
		c.reset()
	}
	unstuck, quiet := 0, 0
	var view sameView
	replans := 0
	rec := playRecord{Game: game, Goal: goal, Model: model}
	// Screenshots for the write-up: the first, then evenly through the play.
	keep := func(f string, at float64) {
		if f != "" && t.m.cfg.ReportModel != "" {
			rec.Frames = append(rec.Frames, smallJPEG(f, 640))
			rec.FrameAt = append(rec.FrameAt, round1(at))
		}
	}
	keep(frame, 0)
	every := max(1, steps/(writeupFrames-1))
	met0 := map[string]any{}
	var took []float64
	bad, badRun, thoughts, deaths := 0, 0, 0, 0
	same, lastFrame := 0, ""
	started := time.Now()
	done := 0
	pressed := map[string]int{}
	idle := 0
	for i := 0; i < steps && stop == ""; i++ {
		if time.Now().After(deadline) {
			stop = fmt.Sprintf("stopped at the %d-minute limit (BMO_VISION_MAX_MINUTES)", maxWall)
			break
		}
		if t.ctx.Err() != nil {
			stop = "stopped: the playtest ran out of time"
			break
		}
		if g != nil && i%guideEvery == 0 {
			if now, gerr := g.ask(t.ctx, float64(i)/5, frame, rec.Thoughts); gerr == nil {
				system = systemFor(guidedGoal(goal, now))
				if g.plans <= 60 {
					t.did("🧭 %.1f s: %s", float64(i)/5, now)
				}
			} else if g.failed <= 3 {
				t.did("✗ the planner: %s", clip(gerr.Error(), 200))
			}
		}
		rep, err := c.ask(t.ctx, system, frame)
		if err != nil {
			t.note("other", "vision playtest: "+clip(err.Error(), 300), "", 0)
			stop = "stopped: " + clip(err.Error(), 200)
			break
		}
		took = append(took, rep.Took.Seconds())
		thought, act, perr := parse(rep.Text)
		if thought != "" {
			rec.Thoughts = append(rec.Thoughts, fmt.Sprintf("%.1f s: %s", float64(i)/5, clip(oneLine(thought, 300), 300)))
			thoughts++
			if thoughts <= 25 {
				t.did("💭 %.1f s: %s", float64(i)/5, clip(oneLine(thought, 300), 300))
			}
		}
		if perr != nil {
			bad++
			badRun++
			c.remember(nil, "", "")
			if bad == 1 {
				t.did("✗ unreadable action from the model (%v): %s", perr, clip(oneLine(rep.Text, 160), 160))
			}
			if badRun >= 5 {
				c.reset()
				badRun = 0
			}
			if bad >= 20 && bad*2 > i+1 {
				t.note("other", fmt.Sprintf("vision playtest: %s gave %d unreadable actions in %d steps; check that the server keeps special tokens (llama-server -sp) and that the model is Lumine2 or GameScaling", model, bad, i+1), "", 0)
				stop = "stopped: too many unreadable actions"
				break
			}
			act = VisionAction{} // let the game run 200 ms with nothing pressed
		} else {
			badRun = 0
			c.remember(&act, rep.Text, thought)
		}
		chunks := make([]any, 6)
		acted := act.DX != 0 || act.DY != 0 || act.Wheel != 0
		for j, ch := range act.Chunks {
			chunks[j] = append([]string{}, ch...)
			for _, k := range ch {
				pressed[k]++
				acted = true
			}
		}
		if !acted {
			idle++
		}
		out, err := t.bot("vstep", map[string]any{"dx": act.DX, "dy": act.DY, "wheel": act.Wheel, "chunks": chunks, "width": width}, "", 30*time.Second)
		if err != nil {
			if gameGone(err.Error()) {
				t.did("The game closed after %.1f s of play", float64(i)/5)
				if err := t.crashed("the model was playing", err.Error()); err != nil {
					return err
				}
				stop = "the game closed"
				break
			}
			stop = "stopped: " + clip(err.Error(), 200)
			break
		}
		done++
		var o struct {
			Frame  string      `json:"frame"`
			Issues []scanIssue `json:"issues"`
			Deaths int         `json:"deaths"`
		}
		remarshal(out, &o)
		if len(o.Issues) > 0 {
			shot := t.shot("vision")
			for _, is := range o.Issues {
				t.note(is.Kind, fmt.Sprintf("%s (while the model played, %.1f s in)", is.Text, float64(i+1)/5), is.Where, shot)
			}
		}
		if o.Deaths > deaths {
			rec.Deaths = append(rec.Deaths, round1(float64(i+1)/5))
			t.did("Died %.1f s in", float64(i+1)/5)
			deaths = o.Deaths
		}
		for _, e := range t.newErrors() {
			t.note("crash", fmt.Sprintf("error while the model played (%.1f s in): %s", float64(i+1)/5, clip(e, 300)), "", 0)
		}
		if o.Frame != "" {
			if o.Frame == lastFrame {
				same++
			} else {
				same = 0
			}
			lastFrame, frame = o.Frame, o.Frame
			if (i+1)%every == 0 && len(rec.Frames) < writeupFrames-1 {
				keep(o.Frame, float64(i+1)/5)
			}
		}
		if o.Frame != "" && view.stuck(o.Frame) {
			c.replan()
			if replans++; replans <= 5 {
				t.did("The picture has not changed for %d s; the model looks again", stuckLook/5)
			}
		}
		if acted && same == 0 {
			quiet = 0
		} else {
			quiet++
		}
		if menu && quiet >= stuckSteps {
			quiet = 0
			if unstuck++; unstuck > maxUnstick {
				t.note("glitch", fmt.Sprintf("stuck: nothing happened for %d s of play, %d times (%s)", stuckSteps/5, unstuck, model), "", t.shot("vision"))
				stop = "stopped: stuck"
				break
			}
			t.did("Nothing has happened for %d s; asking the menu model", stuckSteps/5)
			if frame, stop = t.getIntoGame(frame, goal, width, 5); stop != "" {
				break
			}
			c.reset()
		}
		if same == 50 { // 10 s of game time, the picture never changed
			t.note("glitch", fmt.Sprintf("the screen didn't change for 10 s while the model played (%s); stuck or soft-locked?", model), "", t.shot("vision"))
		}
		if i%5 == 4 {
			t.pullNow()
			if t.wonSince(started) {
				t.did("🏁 The game said the goal was reached (a win event) after %.1f s of play", float64(i+1)/5)
				stop = "stopped: goal reached"
				met0["won_at_s"] = round1(float64(i+1) / 5)
				break
			}
		}
	}
	_, _ = t.bot("vstop", nil, "", 15*time.Second)
	sort.Float64s(took)
	met := met0
	for k, v := range map[string]any{"model": model, "steps": done, "game_seconds": round1(float64(done) / 5), "unreadable": bad, "thoughts": thoughts, "deaths": deaths} {
		met[k] = v
	}
	if t.build {
		delete(met, "deaths") // played from outside: B.M.O can't see a death
	}
	if len(took) > 0 {
		met["model_median_s"], met["model_p90_s"] = round1(pct(took, .5)), round1(pct(took, .9))
	}
	t.m.mu.Lock()
	t.p.Metrics = met
	t.m.mu.Unlock()
	met["idle_steps"], met["replans"] = idle, replans
	if g != nil {
		met["planner"], met["plans"], met["plans_failed"] = g.model, g.plans, g.failed
	}
	if stop != "" {
		t.did("%s", stop)
	}
	if len(pressed) == 0 {
		t.did("The model pressed nothing and didn't move the mouse")
	} else {
		keys := make([]string, 0, len(pressed))
		for k := range pressed {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return pressed[keys[i]] > pressed[keys[j]] })
		var parts []string
		for i, k := range keys {
			if i == 8 {
				break
			}
			parts = append(parts, fmt.Sprintf("%s ×%d", k, pressed[k]))
		}
		rec.Keys = strings.Join(parts, ", ")
		t.did("Keys it held (33 ms slices): %s; %d of %d steps did nothing", rec.Keys, idle, done)
	}
	if done >= 10 && idle == done {
		t.note("other", fmt.Sprintf("vision playtest: %s did nothing for all %d steps; it may not understand this game (Lumine2 is trained on 3D PC games), or the goal needs to say what to press", model, done), "", 0)
	}
	t.did("Played %.1f s of game time in %d steps; the model took %.1f s a step (median)", float64(done)/5, done, pct(took, .5))
	rec.Seconds, rec.Steps, rec.Idle, rec.Stop = float64(done)/5, done, idle, stop
	keep(lastFrame, rec.Seconds) // how it ended
	t.writeUp(rec)
	return nil
}

// wonSince says whether the game printed a win event since t.
func (t *tester) wonSince(since time.Time) bool {
	t.m.mu.Lock()
	defer t.m.mu.Unlock()
	l := t.m.active[t.id]
	return l != nil && l.wonAt.After(since)
}
