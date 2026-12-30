package lab

// GameScaling (THUSI-Lab/GameScaling, a Qwen3.5 game-playing finetune in
// 0.8B to 27B) is the second model family the vision playtest speaks. It does
// the same job as Lumine2 with its own words: another system prompt, keys
// separated by ";", mouse movement in per-mille of the screen, and F1..F12
// written One..Twelve (digits are zero..nine). A model whose name has
// "gamescaling" in it gets this format, on an OpenAI-compatible server only.

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// gsUserText goes with every frame, as in the model's own client.
const gsUserText = "current game screen"

// gsHistory is the most frames sent: 5 past turns and the current one.
const gsHistory = 6

func isGameScaling(model, server string) bool {
	return server != "lumine" && strings.Contains(strings.ToLower(model), "gamescaling")
}

var gsDigits = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine"}
var gsFunctions = []string{"One", "Two", "Three", "Four", "Five", "Six", "Seven", "Eight", "Nine", "Ten", "Eleven", "Twelve"}

// gsKeys maps the model's key names (case matters: "one" is the 1 key, "One"
// is F1) to Godot's. Nothing outside this list can be pressed.
var gsKeys = func() map[string]string {
	m := map[string]string{
		"LB": "LB", "RB": "RB", "MB": "MB",
		"Up": "Up", "Down": "Down", "Left": "Left", "Right": "Right",
		"Shift": "Shift", "Ctrl": "Ctrl", "Alt": "Alt", "Tab": "Tab", "Caps": "CapsLock",
		"Esc": "Escape", "Space": "Space", "Enter": "Enter", "Back": "Backspace",
		"Delete": "Delete", "Insert": "Insert", "Home": "Home", "End": "End", "Pause": "Pause",
		"Equal": "Equal", "Minus": "Minus", "Period": "Period", "Slash": "Slash", "Quote": "Apostrophe",
	}
	for c := 'A'; c <= 'Z'; c++ {
		m[string(c)] = string(c)
	}
	for i, n := range gsDigits {
		m[n] = strconv.Itoa(i)
	}
	for i, n := range gsFunctions {
		m[n] = "F" + strconv.Itoa(i+1)
	}
	return m
}()

var godotToGS = func() map[string]string {
	m := map[string]string{}
	for k, v := range gsKeys {
		m[strings.ToLower(v)] = k
	}
	m["kp enter"] = "Enter"
	return m
}()

// parseGameScaling reads "X Y Z ; k ; k ; k ; k ; k ; k" from the one action
// block after the last </think>. Text before it is the model's reasoning: an
// action quoted in there is never run.
func parseGameScaling(reply string) (string, VisionAction, error) {
	var a VisionAction
	thought, tail := "", strings.TrimSpace(reply)
	if i := strings.LastIndex(tail, "</think>"); i >= 0 {
		thought, tail = tail[:i], tail[i+len("</think>"):]
	} else if strings.Contains(tail, "<think>") {
		return "", a, fmt.Errorf("the reply stopped before it finished thinking")
	}
	thought = strings.TrimSpace(strings.ReplaceAll(thought, "<think>", ""))
	if strings.Count(tail, tStart) != 1 {
		return thought, a, fmt.Errorf("the reply needs exactly one %s ... %s block", tStart, tEnd)
	}
	before, body, _ := strings.Cut(tail, tStart)
	body, after, _ := strings.Cut(body, tEnd) // a server may strip the closing tag
	for _, tok := range []string{"<|im_end|>", "<|endoftext|>", "</s>"} {
		body, after = strings.ReplaceAll(body, tok, ""), strings.ReplaceAll(after, tok, "")
	}
	if strings.TrimSpace(before) != "" || strings.TrimSpace(after) != "" {
		return thought, a, fmt.Errorf("text around the action block")
	}
	parts := strings.Split(body, ";")
	if len(parts) < 2 {
		return thought, a, fmt.Errorf("an action has the mouse part and key slices")
	}
	// A trailing ";" leaves one empty part more than the six slices.
	for len(parts) > 7 && strings.TrimSpace(parts[len(parts)-1]) == "" {
		parts = parts[:len(parts)-1]
	}
	if len(parts) > 7 {
		return thought, a, fmt.Errorf("an action has at most 6 key slices, not %d", len(parts)-1)
	}
	nums := strings.Fields(parts[0])
	if len(nums) != 3 {
		return thought, a, fmt.Errorf("the mouse part needs X Y Z")
	}
	var v [3]float64
	for i, s := range nums {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return thought, a, fmt.Errorf("mouse value %q isn't a number", clip(s, 20))
		}
		v[i] = f
	}
	clamp := func(f, limit float64) float64 { return math.Max(-limit, math.Min(limit, f)) }
	// Per-mille of the screen, to counts on the 1920x1080 screen the bot
	// scales from.
	a.DX = int(math.Round(clamp(v[0], 1000) * 1.92))
	a.DY = int(math.Round(clamp(v[1], 1000) * 1.08))
	a.Wheel = int(math.Round(clamp(v[2], 5)))
	for i, p := range parts[1:] {
		seen := map[string]bool{}
		for _, k := range strings.Fields(p) {
			g, ok := gsKeys[k]
			if !ok {
				return thought, a, fmt.Errorf("unknown key %q", clip(k, 20))
			}
			if !seen[g] {
				seen[g] = true
				a.Chunks[i] = append(a.Chunks[i], g)
			}
		}
		if len(a.Chunks[i]) > 4 {
			a.Chunks[i] = a.Chunks[i][:4]
		}
	}
	return thought, a, nil
}

// gameScalingAction writes an action back in the model's format, for history.
func gameScalingAction(a VisionAction) string {
	groups := make([]string, len(a.Chunks))
	for i, c := range a.Chunks {
		names := []string{}
		for _, k := range c {
			names = append(names, godotToGS[strings.ToLower(k)])
		}
		groups[i] = strings.Join(names, " ")
	}
	return fmt.Sprintf("%s%d %d %d ; %s%s", tStart, int(math.Round(float64(a.DX)/1.92)), int(math.Round(float64(a.DY)/1.08)), a.Wheel, strings.Join(groups, " ; "), tEnd)
}

const gsOpening = "You are a gaming expert, and you are currently playing %s. You are proficient in keyboard and mouse operations. You understand game mechanics and combat pacing, can quickly extract key information from the current screen, and can think and make precise decisions at critical moments. Based on the current screen, plan the next 200ms of actions, consisting of 6 steps spaced 33ms apart. Each step lasts 33ms, until the next step begins. If the current situation continues the previous strategy, output the action directly. Think only when the situation changes significantly, the previous analysis is no longer valid, or a new objective appears."

// gsFormat is the Output Format and naming rules, word for word: the model
// keys its tags off these sections.
const gsFormat = `**Output Format**
**Action only (usual)**
<think></think><|action_start|>X Y Z ; k1 k2 k3 ; k4 k5 ; k6 ; k7 ; k8 ; k9 k10<|action_end|>
**Thinking + action (when necessary)**
<think>reasoning</think><|action_start|>X Y Z ; k1 k2 k3 ; k4 k5 ; k6 ; k7 ; k8 ; k9 k10<|action_end|>
**Explanation**
1. **Mouse Movement**: First, specify the relative displacement X, Y (X>0 means move right, Y>0 means move down) and scroll amount Z (Z>0 means scroll up).
2. **Key Sequence**: Then list 6 groups of keys; within each group, keys are separated by spaces, and groups are separated by semicolons.
- Each group can contain up to 4 keys.
- If a group has no keys, leave it empty but keep the ` + "`;`" + `.
3. Only output a plain string that conforms to the above format — no line breaks and no quotation marks.
**Key Naming Rules**
- Number keys ` + "`0-9`" + `: use lowercase English words, e.g., ` + "`zero`" + ` for ` + "`0`" + `, ` + "`one`" + ` for ` + "`1`" + `, ... ` + "`nine`" + ` for ` + "`9`" + `.
- Function keys ` + "`F1-F12`" + `: use capitalized English words, e.g., ` + "`One`" + ` represents ` + "`F1`" + `, ` + "`Two`" + ` represents ` + "`F2`" + `, and so on.
- Mouse buttons: use ` + "`LB`, `RB`, `MB`" + ` for the left, right, and middle mouse button.
- Letters: use the uppercase letter, e.g., ` + "`A`, `D`, `W`, `S`" + `.
- Arrow keys: use ` + "`Up`, `Down`, `Left`, `Right`" + `.
- Modifier/special keys: ` + "`Shift`, `Ctrl`, `Alt`, `Tab`, `Caps`, `Esc`, `Space`, `Enter`, `Back`" + ` (backspace), ` + "`Delete`, `Insert`, `Home`, `End`, `Pause`" + `.`

// gameScalingSystem builds the system prompt from the game's own InputMap.
func gameScalingSystem(game string, cs []visionControl, buttons int, goal string) string {
	game = oneLine(game, 120)
	var keys []string
	for _, c := range controlBindings(cs, godotToGS) {
		for _, k := range c.keys {
			keys = append(keys, "- "+k+" -> "+c.what)
		}
	}
	if buttons > 0 {
		keys = append(keys, "- LB -> Press the button under the mouse cursor")
	}
	keys = append(keys, "- Mouse X Y -> aim / rotate the camera (X>0 right, Y>0 down)")
	return strings.Join([]string{
		fmt.Sprintf(gsOpening, game),
		"**Game Rules**",
		oneLine(goal, 600),
		"**Common Keys in " + game + "**",
		strings.Join(keys, "\n"),
		gsFormat,
	}, "\n")
}
