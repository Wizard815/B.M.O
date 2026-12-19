package runner

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunner_DecodesXWD(t *testing.T) {
	// A 2x1 TrueColor ZPixmap, 32 bits a pixel, LSBFirst: red, then blue.
	h := make([]byte, 100)
	put := func(i int, v uint32) { binary.BigEndian.PutUint32(h[i*4:], v) }
	put(0, 100)
	put(1, 7)
	put(2, 2)
	put(3, 24)
	put(4, 2)
	put(5, 1)
	put(7, 0)
	put(11, 32)
	put(12, 8)
	put(13, 4) // visual class TrueColor, not a mask
	put(14, 0xff0000)
	put(15, 0x00ff00)
	put(16, 0x0000ff)
	put(19, 0)
	data := append(h, 0x00, 0x00, 0xcc, 0x00, 0xee, 0x00, 0x00, 0x00)
	img, err := DecodeXWD(data)
	if err != nil {
		t.Fatal(err)
	}
	if c := img.RGBAAt(0, 0); c != (color.RGBA{0xcc, 0, 0, 255}) {
		t.Fatalf("first pixel %v, want red", c)
	}
	if c := img.RGBAAt(1, 0); c != (color.RGBA{0, 0, 0xee, 255}) {
		t.Fatalf("second pixel %v, want blue", c)
	}
	if _, err := DecodeXWD(data[:104]); err == nil {
		t.Fatal("short pixel data should fail")
	}
}

func writeFile(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

const elf = "\x7fELF fake program"

func TestRunner_FindsTheGameInABuild(t *testing.T) {
	unity := t.TempDir()
	writeFile(t, filepath.Join(unity, "Game.x86_64"), elf, 0o644)
	writeFile(t, filepath.Join(unity, "UnityPlayer.so"), elf, 0o644)
	writeFile(t, filepath.Join(unity, "Game_Data", "globalgamemanagers"), "x", 0o644)
	writeFile(t, filepath.Join(unity, "Game_Data", "Plugins", "lib.so"), elf, 0o644)
	writeFile(t, filepath.Join(unity, "UnityCrashHandler64"), elf, 0o644)

	unreal := t.TempDir()
	writeFile(t, filepath.Join(unreal, "Game.sh"), "#!/bin/sh\n", 0o644)
	writeFile(t, filepath.Join(unreal, "Game", "Binaries", "Linux", "Game-Linux-Shipping"), elf, 0o644)
	writeFile(t, filepath.Join(unreal, "Engine", "Binaries", "Linux", "CrashReportClient"), elf, 0o644)

	godot := t.TempDir()
	writeFile(t, filepath.Join(godot, "mygame.x86_64"), elf, 0o644)
	writeFile(t, filepath.Join(godot, "mygame.pck"), "x", 0o644)

	// A Godot export with the pack embedded in the program (one file).
	embedded := t.TempDir()
	writeFile(t, filepath.Join(embedded, "KillTheWizard.x86_64"), elf+"pack\x00\x00GDPC", 0o644)
	writeFile(t, filepath.Join(embedded, "libsteam_api.so"), elf, 0o644)

	other := t.TempDir()
	writeFile(t, filepath.Join(other, "readme.txt"), "hi", 0o644)
	writeFile(t, filepath.Join(other, "bin", "game"), elf, 0o644)

	for _, c := range []struct{ root, exe, engine string }{
		{unity, "Game.x86_64", "Unity"},
		{unreal, "Game.sh", "Unreal"},
		{godot, "mygame.x86_64", "Godot"},
		{embedded, "KillTheWizard.x86_64", "Godot"},
		{other, "bin/game", "Linux"},
	} {
		exe, engine, err := FindBuild(c.root, "")
		if err != nil {
			t.Fatal(err)
		}
		rel, _ := filepath.Rel(c.root, exe)
		if filepath.ToSlash(rel) != c.exe || engine != c.engine {
			t.Errorf("found %s (%s), want %s (%s)", rel, engine, c.exe, c.engine)
		}
	}

	if exe, _, err := FindBuild(unreal, "../../etc/passwd"); err == nil {
		t.Fatalf("a path outside the build must not be found: %s", exe)
	}
	if _, _, err := FindBuild(unreal, "Game/Binaries/Linux/Game-Linux-Shipping"); err != nil {
		t.Fatal(err)
	}
	win := t.TempDir()
	writeFile(t, filepath.Join(win, "Game.exe"), "MZ", 0o644)
	if _, _, err := FindBuild(win, ""); err == nil || !strings.Contains(err.Error(), "Windows") {
		t.Fatalf("a Windows build should say so: %v", err)
	}
	if _, _, err := FindBuild(t.TempDir(), ""); err == nil || !strings.Contains(err.Error(), "Linux export") {
		t.Fatalf("an empty build should say what's needed: %v", err)
	}

	MakeRunnable(unreal)
	for _, p := range []string{filepath.Join(unreal, "Game.sh"), filepath.Join(unreal, "Game", "Binaries", "Linux", "Game-Linux-Shipping")} {
		if st, _ := os.Stat(p); st.Mode()&0o100 == 0 {
			t.Errorf("%s should be runnable", p)
		}
	}
}

func TestRunner_InputBecomesXdotoolCalls(t *testing.T) {
	b := &Build{}
	tr := true
	x, y := 100.0, 50.0
	calls, waits, err := b.Plan([]InputAction{
		{Type: "key", Key: "Space"},
		{Type: "key", Key: "W", Press: &tr},
		{Type: "mouse_button", Button: "right", X: &x, Y: &y},
		{Type: "text", Text: "hi"},
		{Type: "wait", MS: 250},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for i, c := range calls {
		if c == nil {
			got = append(got, "wait "+waits[i].String())
			continue
		}
		got = append(got, strings.Join(c, " "))
	}
	want := "keydown space|wait 50ms|keyup space|keydown w|mousemove 100 50|mousedown 3|wait 30ms|mouseup 3|type --delay 30 -- hi|wait 250ms"
	if strings.Join(got, "|") != want {
		t.Fatalf("got  %s\nwant %s", strings.Join(got, "|"), want)
	}
	for _, bad := range [][]InputAction{
		{{Type: "key", Key: "Space"}, {Type: "key", Key: "NotAKey"}},
		{{Type: "action", Key: "jump"}},
		{{Type: "click_element"}},
		{{Type: "wait", MS: 70000}},
	} {
		if _, _, err := b.Plan(bad); err == nil {
			t.Errorf("%+v should be refused", bad)
		}
	}
	for name, want := range map[string]string{"Escape": "Escape", "Enter": "Return", "PageUp": "Prior", "F11": "F11", "Ctrl": "Control_L", "a": "a", "7": "7", "F13": "", "rm -rf": ""} {
		if got := Keysym(name); got != want {
			t.Errorf("Keysym(%q) = %q, want %q", name, got, want)
		}
	}
}

// fakeX records xdotool calls and shows a screen that changes when keys
// go down.
type fakeX struct {
	mu    sync.Mutex
	calls []string
	n     int
}

func (f *fakeX) Do(args ...string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(args, " "))
	if args[0] == "keydown" {
		f.n++
	}
	return nil
}
func (f *fakeX) NoRepeat() error { f.Do("norepeat"); return nil }
func (f *fakeX) Shot() (*image.RGBA, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	img := image.NewRGBA(image.Rect(0, 0, 64, 36))
	img.SetRGBA(f.n%64, 5, color.RGBA{255, 255, 255, 255})
	return img, nil
}
func (f *fakeX) has(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if strings.HasPrefix(c, s) {
			return true
		}
	}
	return false
}

func result(t *testing.T, raw json.RawMessage) (map[string]any, bool, string) {
	t.Helper()
	var r struct {
		Content []struct {
			Type, Text, Data string
		}
		IsError bool `json:"isError"`
	}
	_ = json.Unmarshal(raw, &r)
	var obj map[string]any
	_ = json.Unmarshal([]byte(r.Content[0].Text), &obj)
	return obj, r.IsError, r.Content[0].Text
}

func TestRunner_BuildPlaysAGameFromOutside(t *testing.T) {
	dir := t.TempDir()
	game := filepath.Join(dir, "game.sh")
	writeFile(t, game, "#!/bin/sh\necho 'LogTemp: Error: the door is missing'\necho '[bmo] {\"bmo\":\"death\",\"who\":\"player\"}'\nwhile true; do sleep 0.05; done\n", 0o755)
	x := &fakeX{}
	b := &Build{Root: dir, Exe: game, Engine: "Linux", W: 64, H: 36, LogPath: filepath.Join(dir, "game.log"), X: x}
	ctx := context.Background()

	_, isErr, text := result(t, mustCall(t, b, "run_project", `{}`))
	if isErr {
		t.Fatal(text)
	}
	defer b.Stop()
	time.Sleep(200 * time.Millisecond)

	out, _, _ := result(t, mustCall(t, b, "get_debug_output", `{}`))
	if errs, _ := out["errors"].([]any); len(errs) != 1 || out["running"] != true {
		t.Fatalf("debug output: %+v", out)
	}
	if _, isErr, text := result(t, mustCall(t, b, "run_script", `{}`)); !isErr || !strings.Contains(text, "Godot project") {
		t.Fatalf("Godot tools should be refused plainly: %s", text)
	}

	res, err := b.Job(ctx, "mash", map[string]any{"seconds": 1.0, "seed": 3.0})
	if err != nil {
		t.Fatal(err)
	}
	if res["inputs"].(int) < 3 || !x.has("keydown") {
		t.Fatalf("mash pressed too little: %+v", res)
	}

	// Vision: frozen while the model looks, 200 ms of play a step.
	st, err := b.Job(ctx, "vstart", map[string]any{"width": 32.0})
	if err != nil || st["frame"] == "" || !x.has("norepeat") {
		t.Fatalf("vstart: %v %+v", err, st)
	}
	if !b.frozen {
		t.Fatal("the game should be paused after vstart")
	}
	chunks := []any{[]any{"D"}, []any{"D"}, []any{"D", "Space"}, []any{}, []any{}, []any{"LB"}}
	start := time.Now()
	if _, err := b.Job(ctx, "vstep", map[string]any{"chunks": chunks, "dx": 5.0, "width": 32.0}); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d < 190*time.Millisecond {
		t.Fatalf("a step should let the game run 200 ms, took %v", d)
	}
	for _, c := range []string{"keydown d", "keydown space", "keyup d", "keyup space", "mousedown 1", "mousemove_relative -- 5 0"} {
		if !x.has(c) {
			t.Errorf("no %q in %v", c, x.calls)
		}
	}
	if !b.frozen {
		t.Fatal("the game should be paused again after a step")
	}
	if _, err := b.Job(ctx, "vstop", nil); err != nil || b.frozen {
		t.Fatalf("vstop: %v frozen=%v", err, b.frozen)
	}
	if !x.has("mouseup 1") {
		t.Fatal("vstop should let go of held buttons")
	}
	if _, err := b.Job(ctx, "advanced", nil); err == nil {
		t.Fatal("Godot-only jobs should be refused")
	}
}

func TestRunner_BuildNoticesACrash(t *testing.T) {
	dir := t.TempDir()
	game := filepath.Join(dir, "game.sh")
	writeFile(t, game, "#!/bin/sh\nsleep 0.3\nkill -SEGV $$\n", 0o755)
	var notes []string
	var mu sync.Mutex
	b := &Build{Root: dir, Exe: game, Engine: "Linux", W: 64, H: 36, LogPath: filepath.Join(dir, "game.log"), X: &fakeX{},
		Note: func(s string) { mu.Lock(); notes = append(notes, s); mu.Unlock() }}
	if err := b.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, err := b.Job(context.Background(), "mash", map[string]any{"seconds": 3.0})
	if err == nil || !strings.Contains(err.Error(), "exited") || !strings.Contains(err.Error(), "segmentation fault") {
		t.Fatalf("mash should stop on the crash: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(notes) == 0 || !strings.HasPrefix(notes[len(notes)-1], "ERROR: the game crashed") {
		t.Fatalf("the crash should be an error line: %v", notes)
	}
	if b.Output(10)["crash"] != "segmentation fault" {
		t.Fatalf("output: %+v", b.Output(10))
	}
}

func mustCall(t *testing.T, b *Build, name, args string) json.RawMessage {
	t.Helper()
	raw, err := b.CallTool(context.Background(), name, json.RawMessage(args))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestRunner_BuildStopIsNotACrash(t *testing.T) {
	dir := t.TempDir()
	game := filepath.Join(dir, "game.sh")
	writeFile(t, game, "#!/bin/sh\nwhile true; do sleep 0.1; done\n", 0o755)
	var notes []string
	var mu sync.Mutex
	b := &Build{Root: dir, Exe: game, Engine: "Godot", W: 64, H: 36, LogPath: filepath.Join(dir, "game.log"), X: &fakeX{},
		Note: func(s string) { mu.Lock(); notes = append(notes, s); mu.Unlock() }}
	for i := 0; i < 2; i++ { // the second Start stops the first game
		if err := b.Start(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	b.Stop()
	time.Sleep(300 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(notes) != 0 {
		t.Fatalf("B.M.O stopping the game is not a crash: %v", notes)
	}
}

func TestRunner_GodotCrashSaysToTryOpenGL(t *testing.T) {
	b := &Build{Engine: "Godot"}
	if h := b.crashHint("segmentation fault"); !strings.Contains(h, "opengl3") {
		t.Fatalf("a Godot segfault should say to try OpenGL: %q", h)
	}
	b.Args = []string{"--rendering-driver", "opengl3"}
	if h := b.crashHint("segmentation fault"); h != "" {
		t.Fatalf("already on another driver: %q", h)
	}
	if h := (&Build{Engine: "Unity"}).crashHint("segmentation fault"); h != "" {
		t.Fatalf("only Godot: %q", h)
	}
}
