package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/store"
)

// Build mode: the run holds an exported Linux game from any engine (Unity,
// Unreal, Godot, anything else) instead of a Godot project. The runner
// starts it on the virtual screen and drives it from outside, like a
// person: screenshots of the screen, keys and mouse through the X server,
// and the game's own output. Nothing is put inside the game.

// BuildTools are the tools a build run offers. Their names and arguments
// match Godot MCP Runtime's where they overlap, so agents use one set.
var BuildTools = []string{"run_project", "stop_project", "take_screenshot", "simulate_input", "get_debug_output", "bmo_bot"}

// FindBuild picks the game's executable in an exported build and says
// which engine made it. exe, when set, is a path inside root.
func FindBuild(root, exe string) (string, string, error) {
	if exe != "" {
		p := filepath.Join(root, filepath.Clean("/"+exe))
		st, err := os.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			return "", "", fmt.Errorf("the build has no file %s", exe)
		}
		return p, engineOf(root, p), nil
	}
	type cand struct {
		path  string
		depth int
		score int
	}
	var cands []cand
	windows := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		depth := strings.Count(rel, string(filepath.Separator))
		if d.IsDir() {
			if depth > 5 || d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".exe") {
			windows = true
		}
		if !d.Type().IsRegular() {
			return nil
		}
		switch {
		case strings.HasSuffix(lower, ".sh") && depth == 0:
			// Unreal's launcher script sits next to <Game>/Binaries/Linux.
			if unrealSh(root, p) {
				cands = append(cands, cand{p, depth, 100})
			}
		case isELF(p) && !strings.Contains(lower, ".so") && !strings.Contains(lower, "crash") &&
			!strings.HasSuffix(lower, ".debug") && !strings.Contains(rel, "Engine"+string(filepath.Separator)):
			score := 10
			if strings.HasSuffix(lower, ".x86_64") || strings.HasSuffix(lower, ".x86-64") {
				score = 50
			}
			if strings.Contains(lower, "shipping") {
				score = 40
			}
			cands = append(cands, cand{p, depth, score})
		}
		return nil
	})
	if len(cands) == 0 {
		if windows {
			return "", "", fmt.Errorf("this build is for Windows (.exe); B.M.O runs Linux builds: export for Linux (x86_64) and try again")
		}
		return "", "", fmt.Errorf("no Linux game found in the build: B.M.O needs a Linux export with an x86_64 program")
	}
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].score != cands[j].score {
			return cands[i].score > cands[j].score
		}
		return cands[i].depth < cands[j].depth
	})
	return cands[0].path, engineOf(root, cands[0].path), nil
}

func isELF(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	b := make([]byte, 4)
	_, err = io.ReadFull(f, b)
	return err == nil && string(b) == "\x7fELF"
}

func unrealSh(root, sh string) bool {
	base := strings.TrimSuffix(filepath.Base(sh), filepath.Ext(sh))
	for _, d := range []string{filepath.Join(root, base, "Binaries", "Linux"), filepath.Join(root, "Engine")} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			return true
		}
	}
	return false
}

func engineOf(root, exe string) string {
	dir := filepath.Dir(exe)
	base := strings.TrimSuffix(filepath.Base(exe), filepath.Ext(exe))
	switch {
	case strings.HasSuffix(exe, ".sh") && unrealSh(root, exe):
		return "Unreal"
	case exists(filepath.Join(dir, "UnityPlayer.so")) || exists(filepath.Join(dir, base+"_Data")):
		return "Unity"
	case exists(filepath.Join(dir, base+".pck")) || strings.Contains(strings.ToLower(filepath.Base(exe)), "godot") || godotPck(exe):
		return "Godot"
	case strings.Contains(exe, filepath.Join("Binaries", "Linux")):
		return "Unreal"
	}
	return "Linux"
}

// crashHint adds what to try when a Godot build crashes on a run's
// CPU-drawn screen: Godot's Vulkan renderer can crash on lavapipe where the
// OpenGL one runs, so the crash may not be the game's.
func (b *Build) crashHint(how string) string {
	if b.Engine != "Godot" || how != "segmentation fault" {
		return ""
	}
	for _, a := range b.Args {
		if a == "--rendering-driver" || strings.HasPrefix(a, "--rendering-driver=") {
			return ""
		}
	}
	return `. Runs draw on the CPU, where Godot's Vulkan renderer can crash: run again with args ["--rendering-driver","opengl3"] to see if the game itself crashes`
}

// godotPck says whether a program carries a Godot game inside it (an
// export with "Embed PCK" on ends with the pack's magic, GDPC).
func godotPck(exe string) bool {
	f, err := os.Open(exe)
	if err != nil {
		return false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.Size() < 4 {
		return false
	}
	b := make([]byte, 4)
	_, err = f.ReadAt(b, st.Size()-4)
	return err == nil && string(b) == "GDPC"
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// GameArgs are the command-line options that make each engine open a
// window of the screen's size and write its log to stdout.
func GameArgs(engine string, w, h int) []string {
	switch engine {
	case "Unity":
		return []string{"-screen-fullscreen", "0", "-screen-width", fmt.Sprint(w), "-screen-height", fmt.Sprint(h), "-logFile", "-"}
	case "Unreal":
		return []string{"-windowed", fmt.Sprintf("-ResX=%d", w), fmt.Sprintf("-ResY=%d", h), "-stdout", "-FullStdOutLogOutput", "-nosplash", "-nosound"}
	case "Godot":
		return []string{"--resolution", fmt.Sprintf("%dx%d", w, h), "--position", "0,0", "--audio-driver", "Dummy"}
	}
	return nil
}

// MakeRunnable sets the run bit on the build's programs and scripts:
// archives and copies often drop it.
func MakeRunnable(root string) {
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if strings.HasSuffix(p, ".sh") || isELF(p) {
			_ = os.Chmod(p, 0o755)
		}
		return nil
	})
}

// X is the X server: input through xdotool, screenshots through xwd.
type X interface {
	Do(args ...string) error
	Shot() (*image.RGBA, error)
	// NoRepeat turns key auto-repeat off: a key held while the game is
	// paused would pile up repeats for the game to read all at once. The
	// live view's VNC turns it back on when a viewer leaves, so it is set
	// again before every step.
	NoRepeat() error
}

// RealX runs xdotool and xwd on a display.
type RealX struct{ Display string }

func (x RealX) Do(args ...string) error {
	c := exec.Command("xdotool", args...)
	c.Env = append(os.Environ(), "DISPLAY="+x.Display)
	out, err := c.CombinedOutput()
	if err != nil {
		return fmt.Errorf("xdotool %s: %v %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (x RealX) NoRepeat() error {
	out, err := exec.Command("xset", "-display", x.Display, "r", "off").CombinedOutput()
	if err != nil {
		return fmt.Errorf("xset r off: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (x RealX) Shot() (*image.RGBA, error) {
	c := exec.Command("xwd", "-root", "-silent", "-display", x.Display)
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("xwd: %v", err)
	}
	return DecodeXWD(out)
}

// keysyms turns Godot key names (which Lumine2's keys and Godot MCP
// Runtime's simulate_input use) into X key names.
var keysyms = map[string]string{
	"space": "space", "escape": "Escape", "esc": "Escape", "enter": "Return", "return": "Return", "kpenter": "KP_Enter",
	"tab": "Tab", "backspace": "BackSpace", "up": "Up", "down": "Down", "left": "Left", "right": "Right",
	"shift": "Shift_L", "ctrl": "Control_L", "control": "Control_L", "alt": "Alt_L", "capslock": "Caps_Lock", "caps": "Caps_Lock",
	"pageup": "Prior", "pagedown": "Next", "home": "Home", "end": "End", "insert": "Insert", "delete": "Delete",
	"print": "Print", "printscreen": "Print", "semicolon": "semicolon", "equal": "equal", "comma": "comma", "minus": "minus",
	"period": "period", "slash": "slash", "quoteleft": "grave", "bracketleft": "bracketleft", "backslash": "backslash",
	"bracketright": "bracketright", "apostrophe": "apostrophe",
	"zero": "0", "one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7", "eight": "8", "nine": "9",
}

// Keysym gives the X name of a Godot key name, or "" for an unknown key.
func Keysym(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	n = strings.TrimPrefix(n, "key_")
	if s, ok := keysyms[n]; ok {
		return s
	}
	if len(n) == 1 && ((n[0] >= 'a' && n[0] <= 'z') || (n[0] >= '0' && n[0] <= '9')) {
		return n
	}
	if len(n) >= 2 && n[0] == 'f' {
		var i int
		if _, err := fmt.Sscanf(n[1:], "%d", &i); err == nil && i >= 1 && i <= 12 && fmt.Sprint(i) == n[1:] {
			return "F" + n[1:]
		}
	}
	return ""
}

// mouseButton gives xdotool's number for a button name.
func mouseButton(name string) string {
	switch strings.ToLower(name) {
	case "", "left", "lb":
		return "1"
	case "middle", "mb":
		return "2"
	case "right", "rb":
		return "3"
	}
	return ""
}

// Build drives one exported game.
type Build struct {
	Root, Exe, Engine string
	Args              []string
	Display           string
	W, H              int
	LogPath           string // the game's output, which the watcher reads as the "game" log
	X                 X
	Note              func(string)

	mu       sync.Mutex
	cmd      *exec.Cmd
	running  bool
	exitCode int
	how      string // the signal that ended it, e.g. "segmentation fault"
	exited   bool
	stopping *exec.Cmd // the game Stop is ending: its exit is not a crash
	frozen   bool
	lines    []string
	deaths   []time.Time
	held     map[string]bool // keysyms and mouse buttons ("mouse1") held down
	runs     int
}

func (b *Build) Tools() []mcp.Tool {
	schema := func(s string) json.RawMessage { return json.RawMessage(s) }
	return []mcp.Tool{
		{Name: "run_project", Description: "Start the game (an exported " + b.Engine + " build) on the run's screen. A game already running is stopped first. Returns once its window is up.", InputSchema: schema(`{"type":"object","properties":{}}`)},
		{Name: "stop_project", Description: "Stop the game.", InputSchema: schema(`{"type":"object","properties":{}}`)},
		{Name: "take_screenshot", Description: "A PNG of the screen. responseMode: preview (default, fits 960x540), full, path_only. Returns size and stats {dominant, distinct, likelyBlank}.", InputSchema: schema(`{"type":"object","properties":{"responseMode":{"type":"string","enum":["preview","full","path_only"]},"previewMaxWidth":{"type":"number"},"previewMaxHeight":{"type":"number"}}}`)},
		{Name: "simulate_input", Description: "Send keys and mouse input to the game, in order, like a person at the keyboard. Types: key (key = Godot key name like W, Space, Escape, Enter, Up, Shift, F1; omit pressed to tap, set it to hold or release; hold_ms for a longer tap), mouse_button (button left/right/middle at x, y; pressed, double_click), mouse_motion (x, y, or relative_x, relative_y), text (type a string), wait (ms). x and y are screen pixels from the top left. There are no node paths or input actions in a build: use keys and screen positions.", InputSchema: schema(`{"type":"object","properties":{"actions":{"type":"array","items":{"type":"object","properties":{"type":{"type":"string","enum":["key","mouse_button","mouse_motion","text","wait"]},"key":{"type":"string"},"pressed":{"type":"boolean"},"hold_ms":{"type":"number"},"shift":{"type":"boolean"},"ctrl":{"type":"boolean"},"alt":{"type":"boolean"},"button":{"type":"string","enum":["left","right","middle"]},"x":{"type":"number"},"y":{"type":"number"},"relative_x":{"type":"number"},"relative_y":{"type":"number"},"double_click":{"type":"boolean"},"text":{"type":"string"},"ms":{"type":"number"}},"required":["type"]}}},"required":["actions"]}`)},
		{Name: "get_debug_output", Description: "The game's own output (stdout and stderr): errors, exceptions, crash reports and [bmo] lines. Returns output, errors, running and exitCode.", InputSchema: schema(`{"type":"object","properties":{"limit":{"type":"integer","minimum":1}}}`)},
		{Name: "bmo_bot", Description: "B.M.O's playtest bot for builds (used by B.M.O itself).", InputSchema: schema(`{"type":"object","properties":{"job":{"type":"string"},"config":{"type":"object"}},"required":["job"]}`)},
	}
}

func asResult(v any, images ...mcp.Content) json.RawMessage {
	b, _ := json.Marshal(v)
	res := mcp.CallResult{Content: append([]mcp.Content{{Type: "text", Text: string(b)}}, images...), StructuredContent: b}
	out, _ := json.Marshal(res)
	return out
}

func errResult(format string, a ...any) json.RawMessage {
	out, _ := json.Marshal(mcp.ErrorResult(fmt.Sprintf(format, a...)))
	return out
}

// CallTool runs one tool; Build is the runner Server's Caller in build mode.
func (b *Build) CallTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	switch name {
	case "run_project":
		if err := b.Start(ctx); err != nil {
			return errResult("%v", err), nil
		}
		return asResult(map[string]any{"message": "the game started", "engine": b.Engine, "program": b.rel(b.Exe)}), nil
	case "stop_project":
		code, was := b.Stop()
		if !was {
			return errResult("the game is not running"), nil
		}
		return asResult(map[string]any{"message": "the game stopped", "exitCode": code}), nil
	case "take_screenshot":
		var a struct {
			Mode string  `json:"responseMode"`
			MW   float64 `json:"previewMaxWidth"`
			MH   float64 `json:"previewMaxHeight"`
		}
		_ = json.Unmarshal(args, &a)
		return b.screenshot(a.Mode, int(a.MW), int(a.MH)), nil
	case "simulate_input":
		var a struct {
			Actions []InputAction `json:"actions"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return errResult("bad actions: %v", err), nil
		}
		res, err := b.Input(ctx, a.Actions)
		if err != nil {
			return errResult("%v", err), nil
		}
		return asResult(map[string]any{"success": true, "results": res}), nil
	case "get_debug_output":
		var a struct {
			Limit int `json:"limit"`
		}
		_ = json.Unmarshal(args, &a)
		return asResult(b.Output(a.Limit)), nil
	case "bmo_bot":
		var a struct {
			Job    string         `json:"job"`
			Config map[string]any `json:"config"`
		}
		if err := json.Unmarshal(args, &a); err != nil {
			return errResult("bad job: %v", err), nil
		}
		out, err := b.Job(ctx, a.Job, a.Config)
		if err != nil {
			return errResult("%v", err), nil
		}
		return asResult(map[string]any{"result": out}), nil
	}
	return errResult("%s needs a Godot project; this run is an exported %s build, which offers %s", name, b.Engine, strings.Join(BuildTools[:5], ", ")), nil
}

func (b *Build) rel(p string) string {
	r, err := filepath.Rel(b.Root, p)
	if err != nil {
		return filepath.Base(p)
	}
	return filepath.ToSlash(r)
}

// Start starts the game, stopping one that runs.
func (b *Build) Start(ctx context.Context) error {
	b.Stop()
	args := append(GameArgs(b.Engine, b.W, b.H), b.Args...)
	cmd := exec.Command(b.Exe, args...)
	cmd.Dir = filepath.Dir(b.Exe)
	cmd.Env = append(os.Environ(), "DISPLAY="+b.Display, "SDL_AUDIODRIVER=dummy")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	logf, err := os.OpenFile(b.LogPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		logf.Close()
		pw.Close()
		return fmt.Errorf("the game didn't start: %v", err)
	}
	b.mu.Lock()
	b.cmd, b.running, b.exited, b.exitCode, b.how, b.frozen, b.lines, b.deaths = cmd, true, false, 0, "", false, nil, nil
	b.held = map[string]bool{}
	b.runs++
	b.mu.Unlock()
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			line := sc.Text()
			_, _ = logf.WriteString(line + "\n")
			b.addLine(line)
		}
		logf.Close()
	}()
	go func(c *exec.Cmd) {
		err := c.Wait()
		pw.Close()
		code, how := 0, ""
		if err != nil {
			code = -1
			if ee, ok := err.(*exec.ExitError); ok {
				code = ee.ExitCode()
				if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
					code = 128 + int(ws.Signal())
					how = ws.Signal().String()
				}
			}
		}
		b.mu.Lock()
		stopped := b.cmd != c || b.stopping == c // Stop ended it: not a crash
		if !stopped {
			b.running, b.exited, b.exitCode, b.how = false, true, code, how
		}
		b.mu.Unlock()
		if b.Note != nil && !stopped {
			if how != "" {
				b.Note(fmt.Sprintf("ERROR: the game crashed (%s, code %d)%s", how, code, b.crashHint(how)))
			} else {
				b.Note(fmt.Sprintf("the game exited (code %d)", code))
			}
		}
	}(cmd)
	// Wait for a window, then put the pointer on it so keys go to it.
	end := time.Now().Add(60 * time.Second)
	for time.Now().Before(end) {
		if !b.alive() {
			return fmt.Errorf("the game exited as it started (code %s); see the game log", b.code())
		}
		if b.X.Do("search", "--onlyvisible", "--name", ".") == nil || b.X.Do("search", "--onlyvisible", "--class", ".") == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
	_ = b.X.Do("mousemove", fmt.Sprint(b.W/2), fmt.Sprint(b.H/2))
	time.Sleep(time.Second)
	return nil
}

func (b *Build) addLine(line string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lines = append(b.lines, line)
	if len(b.lines) > 4000 {
		b.lines = b.lines[len(b.lines)-3000:]
	}
	if i := strings.Index(line, "[bmo] "); i >= 0 {
		var ev struct {
			Bmo string `json:"bmo"`
		}
		if json.Unmarshal([]byte(line[i+6:]), &ev) == nil && ev.Bmo == "death" {
			b.deaths = append(b.deaths, time.Now())
		}
	}
}

func (b *Build) alive() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.running
}

func (b *Build) code() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.how != "" {
		return fmt.Sprintf("%d, %s", b.exitCode, b.how)
	}
	return fmt.Sprint(b.exitCode)
}

// exitWhy says how the game ended, with what to try when it may not be
// the game's fault.
func (b *Build) exitWhy() string {
	b.mu.Lock()
	how := b.how
	b.mu.Unlock()
	return "the game exited (code " + b.code() + ")" + b.crashHint(how)
}

// Stop ends the game (its whole process group) and says whether one ran.
func (b *Build) Stop() (int, bool) {
	b.mu.Lock()
	c, running := b.cmd, b.running
	b.mu.Unlock()
	if c == nil || c.Process == nil {
		return 0, false
	}
	b.releaseAll()
	if running {
		b.mu.Lock()
		b.stopping = c
		b.mu.Unlock()
		pg := -c.Process.Pid
		_ = syscall.Kill(pg, syscall.SIGCONT)
		_ = syscall.Kill(pg, syscall.SIGTERM)
		for i := 0; i < 30 && b.alive(); i++ {
			time.Sleep(100 * time.Millisecond)
		}
		if b.alive() {
			_ = syscall.Kill(pg, syscall.SIGKILL)
			for i := 0; i < 20 && b.alive(); i++ {
				time.Sleep(100 * time.Millisecond)
			}
		}
	}
	b.mu.Lock()
	b.cmd = nil
	code := b.exitCode
	b.mu.Unlock()
	return code, running
}

// Freeze pauses the whole game (SIGSTOP), so a slow model can look at a
// frame while no game time passes; Thaw lets it run again.
func (b *Build) Freeze() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cmd != nil && b.running && !b.frozen {
		_ = syscall.Kill(-b.cmd.Process.Pid, syscall.SIGSTOP)
		b.frozen = true
	}
}

func (b *Build) Thaw() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.cmd != nil && b.frozen {
		_ = syscall.Kill(-b.cmd.Process.Pid, syscall.SIGCONT)
		b.frozen = false
	}
}

// Output is what get_debug_output gives back.
func (b *Build) Output(limit int) map[string]any {
	if limit <= 0 {
		limit = 200
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	lines := b.lines
	if len(lines) > limit {
		lines = lines[len(lines)-limit:]
	}
	var errs []string
	for _, l := range b.lines {
		if store.Level(l) == "error" {
			errs = append(errs, l)
		}
	}
	if len(errs) > limit {
		errs = errs[len(errs)-limit:]
	}
	out := map[string]any{"output": append([]string{}, lines...), "errors": errs, "running": b.running, "engine": b.Engine}
	if b.exited {
		out["exitCode"] = b.exitCode
		if b.how != "" {
			out["crash"] = b.how
		}
	}
	return out
}

func (b *Build) grab() (*image.RGBA, error) {
	if !b.alive() {
		return nil, fmt.Errorf("the game is not running (it exited with code %s)", b.code())
	}
	return b.X.Shot()
}

func (b *Build) screenshot(mode string, mw, mh int) json.RawMessage {
	img, err := b.grab()
	if err != nil {
		return errResult("%v", err)
	}
	info := map[string]any{"size": map[string]int{"width": img.Bounds().Dx(), "height": img.Bounds().Dy()}, "stats": Stats(img)}
	if mode == "path_only" {
		return asResult(info)
	}
	if mode != "full" {
		if mw <= 0 || mw > 1920 {
			mw = 960
		}
		if mh <= 0 || mh > 1080 {
			mh = 540
		}
		img = Fit(img, mw, mh)
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return asResult(info, mcp.Content{Type: "image", Data: base64.StdEncoding.EncodeToString(buf.Bytes()), MimeType: "image/png"})
}

// InputAction is one simulate_input action.
type InputAction struct {
	Type   string   `json:"type"`
	Key    string   `json:"key"`
	Press  *bool    `json:"pressed"`
	HoldMS float64  `json:"hold_ms"`
	Shift  bool     `json:"shift"`
	Ctrl   bool     `json:"ctrl"`
	Alt    bool     `json:"alt"`
	Button string   `json:"button"`
	X      *float64 `json:"x"`
	Y      *float64 `json:"y"`
	RelX   float64  `json:"relative_x"`
	RelY   float64  `json:"relative_y"`
	Double bool     `json:"double_click"`
	Text   string   `json:"text"`
	MS     float64  `json:"ms"`
}

// Plan turns actions into xdotool calls (nil = a wait of that many ms),
// checking every action first so a bad batch sends nothing.
func (b *Build) Plan(actions []InputAction) ([][]string, []time.Duration, error) {
	var calls [][]string
	var waits []time.Duration
	add := func(args ...string) { calls, waits = append(calls, args), append(waits, 0) }
	wait := func(ms float64) { calls, waits = append(calls, nil), append(waits, time.Duration(ms)*time.Millisecond) }
	total := 0.0
	for i, a := range actions {
		switch a.Type {
		case "key":
			sym := Keysym(a.Key)
			if sym == "" {
				return nil, nil, fmt.Errorf("action %d: unknown key %q (use Godot key names: W, Space, Escape, Enter, Up, Shift, F1)", i, a.Key)
			}
			if a.Shift {
				sym = "shift+" + sym
			}
			if a.Ctrl {
				sym = "ctrl+" + sym
			}
			if a.Alt {
				sym = "alt+" + sym
			}
			switch {
			case a.Press != nil && *a.Press:
				add("keydown", sym)
			case a.Press != nil:
				add("keyup", sym)
			default:
				hold := a.HoldMS
				if hold <= 0 {
					hold = 50
				}
				add("keydown", sym)
				wait(hold)
				add("keyup", sym)
				total += hold
			}
		case "mouse_button":
			btn := mouseButton(a.Button)
			if btn == "" {
				return nil, nil, fmt.Errorf("action %d: unknown mouse button %q", i, a.Button)
			}
			if a.X != nil && a.Y != nil {
				add("mousemove", fmt.Sprint(int(*a.X)), fmt.Sprint(int(*a.Y)))
			}
			switch {
			case a.Press != nil && *a.Press:
				add("mousedown", btn)
			case a.Press != nil:
				add("mouseup", btn)
			case a.Double:
				add("click", "--repeat", "2", btn)
			default:
				add("mousedown", btn)
				wait(max(a.HoldMS, 30))
				add("mouseup", btn)
			}
		case "mouse_motion":
			if a.X != nil && a.Y != nil {
				add("mousemove", fmt.Sprint(int(*a.X)), fmt.Sprint(int(*a.Y)))
			} else {
				add("mousemove_relative", "--", fmt.Sprint(int(a.RelX)), fmt.Sprint(int(a.RelY)))
			}
		case "text":
			if len(a.Text) > 2000 {
				return nil, nil, fmt.Errorf("action %d: text is over 2000 characters", i)
			}
			add("type", "--delay", "30", "--", a.Text)
		case "wait":
			if a.MS < 0 || a.MS > 60000 {
				return nil, nil, fmt.Errorf("action %d: wait must be 0 to 60000 ms", i)
			}
			wait(a.MS)
			total += a.MS
		case "action", "click_element":
			return nil, nil, fmt.Errorf("action %d: %s needs a Godot project; in a build use key presses and mouse clicks at screen positions", i, a.Type)
		default:
			return nil, nil, fmt.Errorf("action %d: unknown type %q", i, a.Type)
		}
	}
	if total > 600000 {
		return nil, nil, fmt.Errorf("the batch would take over 600 s; split it")
	}
	return calls, waits, nil
}

// Input runs actions on the game.
func (b *Build) Input(ctx context.Context, actions []InputAction) ([]map[string]any, error) {
	calls, waits, err := b.Plan(actions)
	if err != nil {
		return nil, err
	}
	if !b.alive() {
		return nil, fmt.Errorf("the game is not running (it exited with code %s)", b.code())
	}
	for i, c := range calls {
		if c == nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(waits[i]):
			}
			continue
		}
		if err := b.X.Do(c...); err != nil {
			return nil, err
		}
	}
	res := make([]map[string]any, len(actions))
	for i, a := range actions {
		res[i] = map[string]any{"index": i, "type": a.Type, "ok": true}
	}
	return res, nil
}

func (b *Build) releaseAll() {
	b.mu.Lock()
	held := b.held
	b.held = map[string]bool{}
	b.mu.Unlock()
	for k := range held {
		if strings.HasPrefix(k, "mouse") {
			_ = b.X.Do("mouseup", strings.TrimPrefix(k, "mouse"))
		} else {
			_ = b.X.Do("keyup", k)
		}
	}
}

// hold makes exactly these keys (Godot names, or LB/RB/MB) held down.
func (b *Build) hold(keys []string) {
	want := map[string]bool{}
	for _, k := range keys {
		if btn := mouseButton(k); btn != "" && (strings.EqualFold(k, "lb") || strings.EqualFold(k, "rb") || strings.EqualFold(k, "mb")) {
			want["mouse"+btn] = true
		} else if s := Keysym(k); s != "" {
			want[s] = true
		}
	}
	b.mu.Lock()
	if b.held == nil {
		b.held = map[string]bool{}
	}
	var up, down []string
	for k := range b.held {
		if !want[k] {
			up = append(up, k)
			delete(b.held, k)
		}
	}
	for k := range want {
		if !b.held[k] {
			down = append(down, k)
			b.held[k] = true
		}
	}
	b.mu.Unlock()
	sort.Strings(up)
	sort.Strings(down)
	for _, k := range up {
		if strings.HasPrefix(k, "mouse") {
			_ = b.X.Do("mouseup", strings.TrimPrefix(k, "mouse"))
		} else {
			_ = b.X.Do("keyup", k)
		}
	}
	for _, k := range down {
		if strings.HasPrefix(k, "mouse") {
			_ = b.X.Do("mousedown", strings.TrimPrefix(k, "mouse"))
		} else {
			_ = b.X.Do("keydown", k)
		}
	}
}

func (b *Build) deathsSince(t time.Time) []time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []time.Time
	for _, d := range b.deaths {
		if d.After(t) {
			out = append(out, d)
		}
	}
	return out
}

// mashKeys are what a new player tries first in any game.
var mashKeys = []string{"W", "A", "S", "D", "Up", "Down", "Left", "Right", "Space", "Enter", "Shift", "Ctrl", "E", "Q", "F", "R", "Tab", "1", "2", "3", "Escape"}

func cfgFloat(c map[string]any, k string, def float64) float64 {
	if v, ok := c[k].(float64); ok {
		return v
	}
	return def
}

func cfgInt(c map[string]any, k string, def int) int {
	return int(cfgFloat(c, k, float64(def)))
}

// Job runs one bot job, answering like the in-game GDScript bot does, so
// the lab's playtests work on builds too: scan, mash, vstart, vstep, vstop.
func (b *Build) Job(ctx context.Context, job string, cfg map[string]any) (map[string]any, error) {
	if cfg == nil {
		cfg = map[string]any{}
	}
	switch job {
	case "scan":
		img, err := b.grab()
		if err != nil {
			return nil, err
		}
		issues := []map[string]any{} // a blank screen is noted from take_screenshot's stats
		return map[string]any{"viewport": map[string]int{"w": img.Bounds().Dx(), "h": img.Bounds().Dy()}, "scene": "",
			"buttons": []any{}, "actions": []any{}, "player": map[string]any{}, "health": []any{}, "resources": []any{},
			"issues": issues, "tests": []any{}, "build": true, "engine": b.Engine}, nil
	case "mash":
		return b.mash(ctx, cfg)
	case "vstart":
		if err := b.X.NoRepeat(); err != nil && b.Note != nil {
			b.Note("couldn't turn key repeat off, so held keys may repeat while the game is paused: " + err.Error())
		}
		b.releaseAll()
		b.Freeze()
		frame, err := b.frame(cfgInt(cfg, "width", 640))
		if err != nil {
			return nil, err
		}
		name := strings.TrimSuffix(filepath.Base(b.Exe), filepath.Ext(b.Exe))
		return map[string]any{"controls": []any{}, "frame": frame, "game": name + " (" + b.Engine + " build)", "buttons": 0}, nil
	case "vstep":
		return b.vstep(ctx, cfg)
	case "vstop":
		b.releaseAll()
		b.Thaw()
		return map[string]any{"ok": true}, nil
	}
	return nil, fmt.Errorf("%s needs a Godot project; a build can be playtested with the basic level, an agent, or by sight (vision)", job)
}

// frame is the screen as a JPEG, width pixels wide, in base64.
func (b *Build) frame(width int) (string, error) {
	img, err := b.X.Shot()
	if err != nil {
		return "", err
	}
	if width <= 0 {
		width = 640
	}
	img = Fit(img, width, width*img.Bounds().Dy()/max(1, img.Bounds().Dx()))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}

// vstep lets the frozen game run 200 ms with the model's keys, in six 33 ms
// slices, then freezes it again and returns the new frame.
func (b *Build) vstep(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	if !b.alive() {
		return nil, errors.New(b.exitWhy())
	}
	var chunks [6][]string
	if cs, ok := cfg["chunks"].([]any); ok {
		for i, c := range cs {
			if i >= 6 {
				break
			}
			if ks, ok := c.([]any); ok {
				for _, k := range ks {
					if s, ok := k.(string); ok {
						chunks[i] = append(chunks[i], s)
					}
				}
			}
		}
	}
	dx, dy, wheel := cfgInt(cfg, "dx", 0), cfgInt(cfg, "dy", 0), cfgInt(cfg, "wheel", 0)
	_ = b.X.NoRepeat()
	b.Thaw()
	// "at" puts the cursor at a share of the screen before this step's keys.
	if at, ok := cfg["at"].([]any); ok && len(at) == 2 {
		x, okx := at[0].(float64)
		y, oky := at[1].(float64)
		if img, err := b.X.Shot(); okx && oky && err == nil && x >= 0 && x <= 1 && y >= 0 && y <= 1 {
			_ = b.X.Do("mousemove", fmt.Sprint(int(x*float64(img.Bounds().Dx()-1))), fmt.Sprint(int(y*float64(img.Bounds().Dy()-1))))
		}
	}
	for i := 0; i < 6; i++ {
		b.hold(chunks[i])
		if i == 0 {
			if dx != 0 || dy != 0 {
				_ = b.X.Do("mousemove_relative", "--", fmt.Sprint(dx), fmt.Sprint(dy))
			}
			for w := 0; w < abs(wheel) && w < 10; w++ {
				_ = b.X.Do("click", map[bool]string{true: "4", false: "5"}[wheel > 0])
			}
		}
		time.Sleep(33 * time.Millisecond)
	}
	b.Freeze()
	if !b.alive() {
		return nil, errors.New(b.exitWhy())
	}
	frame, err := b.frame(cfgInt(cfg, "width", 640))
	if err != nil {
		return nil, err
	}
	b.mu.Lock()
	deaths := len(b.deaths)
	b.mu.Unlock()
	return map[string]any{"frame": frame, "issues": []any{}, "deaths": deaths}, nil
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// mash presses random keys and clicks for a while, and watches for the
// game closing, a screen that stops changing, and [bmo] deaths.
func (b *Build) mash(ctx context.Context, cfg map[string]any) (map[string]any, error) {
	secs := cfgFloat(cfg, "seconds", 10)
	if secs <= 0 || secs > 120 {
		secs = 10
	}
	softlock := cfgFloat(cfg, "softlock_s", 8)
	rng := rand.New(rand.NewSource(int64(cfgFloat(cfg, "seed", 1))))
	clicks := cfg["clicks"] != false
	start := time.Now()
	end := start.Add(time.Duration(secs * float64(time.Second)))
	inputs := 0
	var trace []map[string]any
	var issues []map[string]any
	var lastSig uint64
	still := start
	nextLook := start
	stuck := false
	for time.Now().Before(end) {
		if ctx.Err() != nil {
			break
		}
		if !b.alive() {
			b.releaseAll()
			return nil, fmt.Errorf("%s %.0f s into mashing", b.exitWhy(), time.Since(start).Seconds())
		}
		t := time.Since(start).Seconds()
		r := rng.Float64()
		switch {
		case r < 0.65 || !clicks:
			k := mashKeys[rng.Intn(len(mashKeys))]
			if k == "Escape" && rng.Float64() < 0.7 {
				k = "Space"
			}
			hold := 40 + rng.Intn(400)
			sym := Keysym(k)
			_ = b.X.Do("keydown", sym)
			time.Sleep(time.Duration(hold) * time.Millisecond)
			_ = b.X.Do("keyup", sym)
			trace = append(trace, map[string]any{"t": round2(t), "key": k, "ms": hold})
		case r < 0.85:
			x, y := rng.Intn(b.W), rng.Intn(b.H)
			_ = b.X.Do("mousemove", fmt.Sprint(x), fmt.Sprint(y), "click", "1")
			trace = append(trace, map[string]any{"t": round2(t), "click": []int{x, y}})
		default:
			dx, dy := rng.Intn(200)-100, rng.Intn(120)-60
			_ = b.X.Do("mousemove_relative", "--", fmt.Sprint(dx), fmt.Sprint(dy))
			trace = append(trace, map[string]any{"t": round2(t), "move": []int{dx, dy}})
		}
		inputs++
		if len(trace) > 400 {
			trace = trace[len(trace)-400:]
		}
		if time.Now().After(nextLook) {
			nextLook = time.Now().Add(time.Second)
			if img, err := b.X.Shot(); err == nil {
				sig := Signature(img)
				if sig != lastSig {
					lastSig, still = sig, time.Now()
				} else if !stuck && time.Since(still).Seconds() > softlock {
					stuck = true
					issues = append(issues, map[string]any{"kind": "glitch", "text": fmt.Sprintf("the screen didn't change for %.0f s while keys and clicks went in; stuck or frozen?", softlock), "trace": trace})
				}
			}
		}
		time.Sleep(time.Duration(30+rng.Intn(90)) * time.Millisecond)
	}
	b.releaseAll()
	var deaths []map[string]any
	for _, d := range b.deathsSince(start) {
		deaths = append(deaths, map[string]any{"t": round2(d.Sub(start).Seconds()), "how": "the game said the player died"})
	}
	return map[string]any{"inputs": inputs, "issues": issues, "deaths": deaths, "scenes": []any{}, "seconds": round2(time.Since(start).Seconds()), "trace": trace}, nil
}

func round2(f float64) float64 { return float64(int(f*100+0.5)) / 100 }
