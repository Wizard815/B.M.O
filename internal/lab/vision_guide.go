package lab

// A planner beside a game-playing model. The game model (Lumine2,
// GameScaling) presses the buttons but thinks a fraction of a second ahead.
// Every few seconds of game time a general vision model looks at the screen
// and says what to do next; that goes into the game model's goal.

import (
	"context"
	"fmt"
	"strings"
	"time"
)

const (
	guideEvery = 25  // steps between two looks of the planner (5 s of game time)
	guideMax   = 200 // runes of one instruction, so the goal still fits the prompt
	guideKeep  = 6   // earlier instructions and player thoughts the planner sees
)

const guidePrompt = `You coach a second model that is playing the game "%s" with mouse and keyboard. It is quick with its hands but does not plan ahead. The goal: %s
You see the screen now. Reply with ONE short instruction for the next few seconds, at most 25 words, plain text. Name the button or thing to click by the words on it and say where it is. If your last instruction did not work, try something else.`

// guide is the planner's side of a playtest.
type guide struct {
	m             *Manager
	model, system string
	said          []string
	plans, failed int
}

func (t *tester) newGuide(game, goal string) *guide {
	return &guide{m: t.m, model: t.req.Planner, system: fmt.Sprintf(guidePrompt, oneLine(game, 120), oneLine(goal, 1200))}
}

// ask gives the next instruction. thoughts are the game model's latest.
func (g *guide) ask(ctx context.Context, at float64, frame string, thoughts []string) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "Game time so far: %.0f s.\nYour earlier instructions, oldest first:\n", at)
	if len(g.said) == 0 {
		b.WriteString("(none yet)\n")
	}
	for _, s := range lastN(g.said, guideKeep) {
		b.WriteString("- " + s + "\n")
	}
	if len(thoughts) > 0 {
		b.WriteString("What the player last thought:\n")
		for _, s := range lastN(thoughts, guideKeep) {
			b.WriteString("- " + clip(s, 200) + "\n")
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	out, err := g.m.planChat(ctx, g.model, g.system, b.String(), frame, 120)
	if err == nil {
		if _, after, ok := strings.Cut(out, "</think>"); ok {
			out = after
		}
		if out = clip(oneLine(out, guideMax), guideMax); out == "" {
			err = fmt.Errorf("the planner gave an empty answer")
		}
	}
	if err != nil {
		g.failed++
		return "", err
	}
	g.plans++
	g.said = append(g.said, fmt.Sprintf("%.0f s: %s", at, out))
	return out, nil
}

// guidedGoal puts the instruction first, so a clipped goal keeps it.
func guidedGoal(goal, now string) string {
	return "Right now: " + now + " (Overall: " + goal + ")"
}

func lastN(s []string, n int) []string {
	return s[max(0, len(s)-n):]
}
