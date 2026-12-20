package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wizard815/bmo/internal/mcp"
)

func TestRunner_SetINIAddsReplacesAndCreates(t *testing.T) {
	in := "config_version=5\n\n[application]\n\nconfig/name=\"G\"\n\n[autoload]\n\nGame=\"*res://game.gd\"\n\n[display]\n\nwindow/size/viewport_width=640\n"
	out := SetINI(in, "autoload", "BmoProbe", `"*res://.bmo/bmo_probe.gd"`)
	if !strings.Contains(out, "Game=\"*res://game.gd\"\nBmoProbe=\"*res://.bmo/bmo_probe.gd\"\n\n[display]") {
		t.Fatalf("probe not added at the end of [autoload]:\n%s", out)
	}
	out = SetINI(out, "display", "window/size/viewport_width", "800")
	if !strings.Contains(out, "window/size/viewport_width=800") || strings.Contains(out, "=640") {
		t.Fatalf("key not replaced:\n%s", out)
	}
	out = SetINI(out, "debug", "file_logging/enable_file_logging", "true")
	if !strings.HasSuffix(out, "[debug]\n\nfile_logging/enable_file_logging=true\n") {
		t.Fatalf("section not created:\n%s", out)
	}
}

func TestRunner_PrepareAddsProbeAndLogging(t *testing.T) {
	dir := t.TempDir()
	probe := filepath.Join(dir, "probe.gd")
	_ = os.WriteFile(probe, []byte("extends Node\n"), 0o644)
	proj := filepath.Join(dir, "game")
	_ = os.MkdirAll(proj, 0o755)
	_ = os.WriteFile(filepath.Join(proj, "project.godot"), []byte("config_version=5\n"), 0o644)
	if err := Prepare(proj, probe, "/work/logs/godot.log"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(proj, "project.godot"))
	for _, want := range []string{`BmoProbe="*res://.bmo/bmo_probe.gd"`, "file_logging/enable_file_logging=true", `file_logging/log_path="/work/logs/godot.log"`} {
		if !strings.Contains(string(b), want) {
			t.Errorf("project.godot lacks %s:\n%s", want, b)
		}
	}
	if _, err := os.Stat(filepath.Join(proj, ".bmo", "bmo_probe.gd")); err != nil {
		t.Error("probe script not copied")
	}
}

func TestRunner_FindProject(t *testing.T) {
	dir := t.TempDir()
	if _, err := FindProject(dir); err == nil {
		t.Fatal("empty folder should fail")
	}
	_ = os.MkdirAll(filepath.Join(dir, "game"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "game", "project.godot"), nil, 0o644)
	got, err := FindProject(dir)
	if err != nil || got != filepath.Join(dir, "game") {
		t.Fatalf("got %q, %v", got, err)
	}
	_ = os.MkdirAll(filepath.Join(dir, "tools"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "tools", "project.godot"), nil, 0o644)
	if _, err := FindProject(dir); err == nil || !strings.Contains(err.Error(), "several") {
		t.Fatalf("two projects should ask for a path, got %v", err)
	}
}

func TestRunner_FeedPagesAndDropsOld(t *testing.T) {
	f := NewFeed[int](3)
	for i := 1; i <= 5; i++ {
		f.Add(i)
	}
	got, next := f.After(0, 0)
	if len(got) != 3 || got[0] != 3 || next != 5 {
		t.Fatalf("got %v next %d", got, next)
	}
	got, next = f.After(4, 0)
	if len(got) != 1 || got[0] != 5 || next != 5 {
		t.Fatalf("got %v next %d", got, next)
	}
	got, next = f.After(5, 0)
	if len(got) != 0 || next != 5 {
		t.Fatalf("got %v next %d", got, next)
	}
}

func TestRunner_TailStartsOverWhenFileIsReplaced(t *testing.T) {
	p := filepath.Join(t.TempDir(), "godot.log")
	_ = os.WriteFile(p, []byte("one\ntwo\npart"), 0o644)
	tl := &Tail{Path: p}
	if got := tl.Read(); strings.Join(got, ",") != "one,two" {
		t.Fatalf("got %v", got)
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	_, _ = f.WriteString("ial\n")
	f.Close()
	if got := tl.Read(); strings.Join(got, ",") != "partial" {
		t.Fatalf("got %v", got)
	}
	// Godot rewrites the log on the next launch.
	_ = os.Remove(p)
	_ = os.WriteFile(p, []byte("fresh\n"), 0o644)
	if got := tl.Read(); strings.Join(got, ",") != "fresh" {
		t.Fatalf("got %v", got)
	}
}

func TestRunner_WatcherCountsLaunches(t *testing.T) {
	dir := t.TempDir()
	perf := filepath.Join(dir, "perf.jsonl")
	_ = os.WriteFile(perf, []byte(`{"t":0.5,"fps":10}`+"\n"+`{"t":1.0,"fps":60}`+"\n"+`{"t":0.5,"fps":5}`+"\n"), 0o644)
	w := NewWatcher(map[string]string{}, perf)
	w.Poll()
	s, _ := w.Samples.After(0, 0)
	if len(s) != 3 || s[0].Launch != 1 || s[1].Launch != 1 || s[2].Launch != 2 {
		t.Fatalf("launches wrong: %+v", s)
	}
}

type fakeCaller struct{ gotName, gotArgs string }

func (f *fakeCaller) CallTool(_ context.Context, name string, args json.RawMessage) (json.RawMessage, error) {
	f.gotName, f.gotArgs = name, string(args)
	return json.Marshal(mcp.TextResult("ok"))
}

func TestRunner_CallForcesProjectAndBlocksEditor(t *testing.T) {
	fc := &fakeCaller{}
	s := &Server{ProjectDir: "/work/project", Watcher: NewWatcher(nil, "/nonexistent")}
	s.SetReady(fc, []mcp.Tool{
		{Name: "check_project", InputSchema: json.RawMessage(`{"type":"object","properties":{"projectPath":{"type":"string"}}}`)},
		{Name: "take_screenshot", InputSchema: json.RawMessage(`{"type":"object","properties":{}}`)},
		{Name: "launch_editor", InputSchema: json.RawMessage(`{"type":"object","properties":{"projectPath":{"type":"string"}}}`)},
	})
	srv := httptest.NewServer(s.Handler())
	defer srv.Close()
	post := func(body string) mcp.CallResult {
		resp, err := http.Post(srv.URL+"/call", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var r mcp.CallResult
		_ = json.NewDecoder(resp.Body).Decode(&r)
		return r
	}
	post(`{"name":"check_project","arguments":{"projectPath":"/etc"}}`)
	if fc.gotArgs != `{"projectPath":"/work/project"}` {
		t.Fatalf("projectPath not forced: %s", fc.gotArgs)
	}
	post(`{"name":"take_screenshot","arguments":{}}`)
	if fc.gotArgs != `{}` {
		t.Fatalf("projectPath added to a tool without it: %s", fc.gotArgs)
	}
	if r := post(`{"name":"launch_editor","arguments":{}}`); !r.IsError || fc.gotName == "launch_editor" {
		t.Fatal("launch_editor should be refused")
	}
}

func TestRunner_CapFPS(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "project.godot"), []byte("config_version=5\n\n[application]\n\nconfig/name=\"G\"\n"), 0o644)
	if err := CapFPS(dir, "30"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "project.godot"))
	if !strings.Contains(string(b), "run/max_fps=30") {
		t.Fatalf("no cap:\n%s", b)
	}
	if CapFPS(dir, "lots") == nil || CapFPS(dir, "0") == nil {
		t.Fatal("bad caps should be refused")
	}
}

func TestRunner_SpotsCSharpProjects(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "project.godot"), []byte("config_version=5\n\n[application]\nconfig/name=\"x\"\n"), 0o644)
	if UsesCSharp(dir) {
		t.Fatal("a GDScript project isn't C#")
	}
	_ = os.WriteFile(filepath.Join(dir, "Game.csproj"), []byte("<Project/>"), 0o644)
	if !UsesCSharp(dir) {
		t.Fatal("a .csproj means C#")
	}
	dir2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir2, "project.godot"), []byte("config_version=5\n\n[dotnet]\nproject/assembly_name=\"Game\"\n"), 0o644)
	if !UsesCSharp(dir2) {
		t.Fatal("a [dotnet] section means C#")
	}
}

func TestRunner_GoEnvTakesOnlyGPUSettings(t *testing.T) {
	p := filepath.Join(t.TempDir(), ".bmo-go")
	_ = os.WriteFile(p, []byte("BMO_GPU_KIND=mi50\nMESA_VK_WSI_DEBUG=sw\nLD_PRELOAD=/evil.so\nnot a line\n"), 0o644)
	got := GoEnv(p)
	if len(got) != 2 || got["MESA_VK_WSI_DEBUG"] != "sw" || got["BMO_GPU_KIND"] != "mi50" {
		t.Fatalf("go env %v", got)
	}
	if GoEnv(filepath.Join(t.TempDir(), "missing")) != nil {
		t.Fatal("a missing file should give nothing")
	}
}
