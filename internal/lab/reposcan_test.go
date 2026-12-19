package lab

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLab_RepoScanReadsTheGameWithoutRunningIt(t *testing.T) {
	s, err := scanGodot("../../runner/demo")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("main %s, actions %v, values %v, texts %v", s.MainScene, s.Actions, s.Values, s.Texts)
	names := []string{}
	for _, b := range s.Buttons {
		names = append(names, b.Name+"="+b.Text)
	}
	t.Logf("buttons %v", names)
	if s.MainScene == "" || len(s.Scenes) == 0 || !s.Scenes[0].Main {
		t.Fatalf("main scene first: %+v", s.Scenes)
	}
	if !strings.Contains(strings.Join(names, ","), "Shop") {
		t.Fatalf("the Shop button: %v", names)
	}
	if len(s.Values) == 0 {
		t.Fatal("script vars should be checkable values")
	}

	// A made-up game: input actions, nested nodes, private vars left out,
	// and a folder without project.godot is refused.
	dir := t.TempDir()
	write := func(name, body string) {
		_ = os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("project.godot", "[application]\nrun/main_scene=\"res://menu.tscn\"\n\n[input]\njump={\n\"deadzone\": 0.5\n}\nmove_left={\n}\n")
	write("hero.gd", "extends Node\n@export var health := 100\nvar coins = 0\nvar _secret = 1\nfunc f():\n\tvar inner = 2\n")
	write("menu.tscn", "[gd_scene format=3]\n\n[ext_resource type=\"Script\" path=\"res://hero.gd\" id=\"1_h\"]\n\n[node name=\"Menu\" type=\"Control\"]\n\n[node name=\"Box\" type=\"VBoxContainer\" parent=\".\"]\n\n[node name=\"Play\" type=\"Button\" parent=\"Box\"]\ntext = \"Play \\\"now\\\"\"\n\n[node name=\"Title\" type=\"Label\" parent=\".\"]\ntext = \"My Game\"\n\n[node name=\"Hero\" type=\"Node2D\" parent=\".\"]\nscript = ExtResource(\"1_h\")\n")
	write(".godot/imported/x.tscn", "[node name=\"Hidden\" type=\"Button\"]\n")
	g, err := scanGodot(dir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(g.Actions, ",") != "jump,move_left" || g.MainScene != "res://menu.tscn" {
		t.Fatalf("project: %+v", g)
	}
	if len(g.Buttons) != 1 || g.Buttons[0].Text != `Play "now"` || g.Buttons[0].Path != "res://menu.tscn:Menu/Box/Play" {
		t.Fatalf("buttons: %+v", g.Buttons)
	}
	if strings.Join(g.Values, ",") != "Hero:health,Hero:coins" || strings.Join(g.Texts, ",") != "My Game" {
		t.Fatalf("values %v texts %v", g.Values, g.Texts)
	}
	if n := g.Scenes[0].Nodes; len(n) != 5 || n[2].Depth != 2 {
		t.Fatalf("tree: %+v", n)
	}
	if _, err := scanGodot(t.TempDir()); err == nil {
		t.Fatal("no project.godot should be an error")
	}
}
