package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// The to-do helper: a chat model (BMO_HELPER_MODEL) looks at what B.M.O
// sees in the game (buttons, input actions, player, health, resources, a
// screenshot) and the last to-do playtest's results, and suggests a to-do
// list. Its answer is data: every line must parse as a to-do step, so a
// line it makes up is dropped, never run. A person still presses Run.

// TodoHelp is the helper's answer.
type TodoHelp struct {
	Todo     string        `json:"todo"`     // the lines that parse, one a line
	Why      string        `json:"why"`      // the model's short reasoning
	Dropped  []droppedLine `json:"dropped"`  // lines that didn't parse
	Warnings []string      `json:"warnings"` // lines that parse but look wrong (a button that isn't there)
	Model    string        `json:"model"`
}

type droppedLine struct {
	Line string `json:"line"`
	Why  string `json:"why"`
}

const todoHelpSystem = `You help a game developer write a to-do list test for B.M.O, a playtest bot for Godot games.
A to-do list is one step a line. These are the only steps that exist:
%s
Keys are Godot key names (Space, Enter, Left, W) or the game's input actions. Buttons are named by their text or node name. Waits and holds are in seconds.

You get what B.M.O sees in the game right now: its buttons, input actions, player node, health and resource values, a screenshot, and maybe the last to-do run with its passed (✓) and failed (✗) steps.
Write a to-do list that tests what the developer asked for. Use only buttons, actions and nodes from what B.M.O sees. Add a wait after anything that changes the screen. Use check lines for numbers (health, coins) and see lines for text. Fix lines that failed last time when the failure was the test's fault.

Answer with JSON only: {"todo": ["step", "step"], "why": "one or two plain sentences"}. At most 40 steps.`

// TodoHelp asks the helper model for a to-do list for a live Godot run.
func (m *Manager) TodoHelp(ctx context.Context, id, goal, current string) (TodoHelp, error) {
	model := m.cfg.HelperModel
	if base, _ := m.cfg.chatURL(); model == "" || base == "" {
		return TodoHelp{}, fmt.Errorf("the to-do helper needs a chat model: set BMO_MODEL_URL (Argos's /v1) and BMO_HELPER_MODEL or BMO_REPORT_MODEL")
	}
	if len(goal) > 2000 || len(current) > 16<<10 {
		return TodoHelp{}, fmt.Errorf("goal or to-do list is too long")
	}
	r, err := m.db.GetRun(id)
	if err != nil {
		return TodoHelp{}, fmt.Errorf("no run %s", id)
	}
	if isBuild(r) {
		return TodoHelp{}, fmt.Errorf("to-do lists look inside a Godot game; run %s is an exported build", id)
	}
	scan, err := m.Scan(ctx, id)
	if err != nil {
		return TodoHelp{}, err
	}
	var b strings.Builder
	if strings.TrimSpace(goal) == "" {
		goal = "a short test of the main things a player does on this screen"
	}
	fmt.Fprintf(&b, "The developer wants to test: %s\n", goal)
	sj, _ := json.Marshal(scan)
	fmt.Fprintf(&b, "What B.M.O sees: %s\n", clip(string(sj), 12000))
	if strings.TrimSpace(current) != "" {
		fmt.Fprintf(&b, "The to-do list so far:\n%s\n", clip(current, 8000))
	}
	for _, p := range m.lastTodo(id) {
		b.WriteString("Last to-do run:\n")
		for _, d := range p.Did {
			b.WriteString("  " + clip(oneLine(d, 300), 300) + "\n")
		}
		if p.Error != "" {
			fmt.Fprintf(&b, "  It stopped: %s\n", clip(p.Error, 300))
		}
	}
	content := []any{map[string]any{"type": "text", "text": b.String()}}
	if n := m.SnapShot(ctx, id, "bmo-helper"); n > 0 {
		if f, err := shotJPEG(m.ShotPath(id, n), 640); err == nil {
			content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64," + f}})
		}
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	system := fmt.Sprintf(todoHelpSystem, todoHelpList())
	text, err := m.chat(cctx, model, system, content)
	if err != nil && len(content) > 1 {
		text, err = m.chat(cctx, model, system, content[:1])
	}
	if err != nil {
		return TodoHelp{}, err
	}
	return parseHelper(text, scan, model)
}

// parseHelper reads the helper's JSON answer; only lines that parse stay.
func parseHelper(text string, scan map[string]any, model string) (TodoHelp, error) {
	var rep struct {
		Todo json.RawMessage `json:"todo"`
		Why  string          `json:"why"`
	}
	var err error
	if i, j := strings.Index(text, "{"), strings.LastIndex(text, "}"); i >= 0 && j > i {
		err = json.Unmarshal([]byte(text[i:j+1]), &rep)
	} else {
		err = fmt.Errorf("no JSON")
	}
	if err != nil {
		return TodoHelp{}, fmt.Errorf("the helper's answer wasn't readable: %s", clip(oneLine(text, 200), 200))
	}
	var lines []string
	if json.Unmarshal(rep.Todo, &lines) != nil {
		var one string
		_ = json.Unmarshal(rep.Todo, &one)
		lines = strings.Split(one, "\n")
	}
	out := checkHelperLines(lines, scan)
	out.Why, out.Model = clip(oneLine(rep.Why, 600), 600), model
	return out, nil
}

// checkHelperLines keeps the lines that parse as to-do steps, and warns
// about buttons B.M.O didn't see.
func checkHelperLines(lines []string, scan map[string]any) TodoHelp {
	out := TodoHelp{Dropped: []droppedLine{}, Warnings: []string{}}
	known := map[string]bool{}
	if bs, ok := scan["buttons"].([]any); ok {
		for _, x := range bs {
			if bm, ok := x.(map[string]any); ok {
				for _, k := range []string{"name", "text", "path"} {
					if v, ok := bm[k].(string); ok && v != "" {
						known[strings.ToLower(v)] = true
					}
				}
			}
		}
	}
	var kept []string
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		if len(kept) == 40 {
			out.Dropped = append(out.Dropped, droppedLine{clip(ln, 200), "more than 40 steps"})
			continue
		}
		if strings.ContainsAny(ln, "\r") {
			out.Dropped = append(out.Dropped, droppedLine{clip(ln, 200), "not one line"})
			continue
		}
		if _, err := parseTodo(ln); err != nil {
			why := err.Error()
			if i := strings.Index(why, ". Steps are:"); i > 0 {
				why = why[:i]
			}
			out.Dropped = append(out.Dropped, droppedLine{clip(ln, 200), why})
			continue
		}
		verb, rest, _ := strings.Cut(ln, " ")
		if strings.EqualFold(verb, "check") {
			if m := checkLine.FindStringSubmatch(strings.TrimSpace(rest)); m != nil && strings.ContainsAny(strings.TrimSpace(m[4])[:1], "<>=!|") {
				out.Dropped = append(out.Dropped, droppedLine{clip(ln, 200), "the value after the comparison is another comparison"})
				continue
			}
		}
		if v := strings.ToLower(verb); (v == "click" || v == "tap") && !strings.HasPrefix(strings.ToLower(rest), "at ") && len(known) > 0 {
			if !known[strings.ToLower(unquote(strings.TrimSpace(rest)))] {
				out.Warnings = append(out.Warnings, fmt.Sprintf("%q: B.M.O didn't see that button on this screen (fine if an earlier step opens it)", clip(ln, 120)))
			}
		}
		kept = append(kept, ln)
	}
	out.Todo = strings.Join(kept, "\n")
	return out
}

// todoHelpList is the step list, one a line, for the model.
func todoHelpList() string {
	var b strings.Builder
	for _, s := range strings.Split(todoHelp, ", ") {
		b.WriteString("- " + s + "\n")
	}
	return b.String()
}

// lastTodo is the run's latest finished to-do playtest, if any.
func (m *Manager) lastTodo(id string) []PlaytestStatus {
	list := m.Playtests(id)
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].Level == "todo" {
			return list[i : i+1]
		}
	}
	return nil
}
