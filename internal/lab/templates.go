package lab

import (
	"embed"
	"strings"
)

//go:embed templates/*
var templateFS embed.FS

// Template is a starter file for one playtest level.
type Template struct {
	Name  string `json:"name"`
	Level string `json:"level"` // which playtest level it is for
	File  string `json:"file"`  // where it goes, or what it is
	What  string `json:"what"`
	Body  string `json:"body,omitempty"`
}

// Templates are the starter files for each level (docs/tests-guide.md).
var Templates = func() map[string]Template {
	list := []Template{
		{Name: "todo", Level: "2 · to-do list", File: "todo.txt", What: "A to-do list to paste into level 2 (or turn into a game test)"},
		{Name: "game_test", Level: "3 · advanced (and every playtest)", File: "game_test.gd", What: "A game test for res://bmo/tests/"},
		{Name: "bmo_events", Level: "all levels", File: "bmo_events.gd", What: "An autoload (Bmo) the game calls so B.M.O can check health, shop, door and goal math"},
		{Name: "agent", Level: "4 · an agent plays it", File: "agent.md", What: "The message to send an agent connected over MCP"},
		{Name: "vision_goals", Level: "5 · a model plays by sight", File: "vision_goals.md", What: "How to write a goal for the game-playing model"},
	}
	out := map[string]Template{}
	for _, t := range list {
		b, err := templateFS.ReadFile("templates/" + t.File)
		if err != nil {
			panic(err)
		}
		t.Body = string(b)
		out[t.Name] = t
	}
	return out
}()

// templateList is the list without the bodies, in level order.
func templateList() []Template {
	var out []Template
	for _, n := range []string{"todo", "game_test", "bmo_events", "agent", "vision_goals"} {
		t := Templates[n]
		t.Body = ""
		out = append(out, t)
	}
	return out
}

func templateType(file string) string {
	if strings.HasSuffix(file, ".md") {
		return "text/markdown; charset=utf-8"
	}
	return "text/plain; charset=utf-8"
}
