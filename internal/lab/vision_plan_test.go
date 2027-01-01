package lab

import (
	"strings"
	"testing"
)

func TestLab_PlanReply(t *testing.T) {
	r, err := parsePlan("sure!\n```json\n{\"think\":\"dig\",\"do\":[{\"click\":\"b2\"},{\"click\":[500,250]}],\"wait\":5}\n```")
	if err != nil || len(r.Do) != 2 || r.Wait != 5 {
		t.Fatalf("got %+v, %v", r, err)
	}
	if _, err := parsePlan("I would click Dig"); err == nil {
		t.Fatal("prose was taken as a turn")
	}
}

func TestLab_PlanOnlyListedActions(t *testing.T) {
	items := []screenItem{
		{Kind: "text", Text: "Day 1"},
		{Kind: "button", Text: "x", Tip: "Quit", X: 0.9, Y: 0, W: 0.1, H: 0.1},
		{Kind: "button", Text: "Dig 30", X: 0.1, Y: 0.1, W: 0.2, H: 0.1},
		{Kind: "button", Text: "Up 90", X: 0.1, Y: 0.5, W: 0.2, H: 0.1, Off: true},
	}
	p := &planner{same: map[string]int{}}
	do := []planAct{
		{Click: "b1"},                 // Quit
		{Click: []any{950.0, 50.0}},   // Quit, by its place
		{Click: "b3"},                 // off
		{Click: "b9"},                 // not there
		{Click: []any{5000.0, 1.0}},   // off the screen
		{Key: "F8"},                   // not allowed
		{Click: "b2"}, {Key: "Space"}, // fine
		{Drag: []float64{0, 0, 10, 2000}}, // off the screen
	}
	acts, words, refused := p.acts(planReply{Do: do}, items)
	if len(acts) != 2 || words[0] != "click Dig 30" || words[1] != "press Space" {
		t.Fatalf("acts %v words %v", acts, words)
	}
	if len(refused) != 6 {
		t.Fatalf("refused %v", refused)
	}
}

func TestLab_PlanStopsRepeats(t *testing.T) {
	items := []screenItem{{Kind: "button", Text: "Up 90", W: 0.1, H: 0.1}}
	p := &planner{same: map[string]int{}}
	for i := 0; i < planSame; i++ {
		acts, words, refused := p.acts(planReply{Do: []planAct{{Click: "b1"}}}, items)
		if len(acts) != 1 {
			t.Fatalf("try %d was refused: %v", i, refused)
		}
		s := planScreen{}
		s.Did = append(s.Did, struct {
			New  []string `json:"new"`
			Gone []string `json:"gone"`
		}{})
		p.remember(0, words, refused, acts, s)
	}
	if acts, _, refused := p.acts(planReply{Do: []planAct{{Click: "b1"}}}, items); len(acts) != 0 || !strings.Contains(refused[0], "did nothing") {
		t.Fatalf("a click with no effect was repeated: %v %v", acts, refused)
	}
}

func TestLab_PlanRequest(t *testing.T) {
	r := PlaytestRequest{Level: "vision", Mode: "plan", Seconds: 1800, Speed: 4, WinText: "Demo complete"}
	if _, err := checkPlaytest(&r); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []PlaytestRequest{
		{Level: "vision", Mode: "adaptive", Seconds: 1800},
		{Level: "vision", Mode: "plan", Seconds: 9000},
		{Level: "vision", Mode: "plan", Speed: 50},
	} {
		if _, err := checkPlaytest(&bad); err == nil {
			t.Fatalf("took %+v", bad)
		}
	}
}
