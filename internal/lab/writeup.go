package lab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// Write-ups. The bots and Lumine2 only play: they press keys and B.M.O's
// checks file notes. After a playtest, a chat model (BMO_REPORT_MODEL, e.g.
// Gemma on Argos) reads what happened (what the tester did, step results,
// deaths, errors, challenges, B.M.O's own notes, a few screenshots, and for
// level 5 the player's thoughts) and writes notes like a playtester would.
// Its notes are data: a listed kind and plain text, filed unverified until
// a person sees them too.

// playRecord is what a playtest saw, for the write-up.
type playRecord struct {
	Level, Game, Goal, Model, Stop string
	Seconds                        float64
	Steps, Idle                    int
	Thoughts                       []string // "12.4 s: I need to jump the gap"
	Deaths                         []float64
	Keys                           string
	Frames                         []string  // JPEG base64, oldest first
	FrameAt                        []float64 // game seconds of each frame (level 5)
	Did                            []string  // what the tester did (levels 1 to 3)
	Metrics                        map[string]any
}

type writeupReply struct {
	Summary string   `json:"summary"`
	Worked  []string `json:"worked"`
	TestFix []string `json:"test_fixes"`
	Notes   []struct {
		Kind     string  `json:"kind"`
		Severity string  `json:"severity"`
		Text     string  `json:"text"`
		At       float64 `json:"at_s"`
	} `json:"notes"`
}

// levelWords says to the model what kind of tester played.
var levelWords = map[string]string{
	"basic":    "a button masher: a bot pressed random keys and buttons, then B.M.O's checks looked for crashes, errors, frame drops and stuck screens",
	"todo":     "a to-do list: a bot followed fixed steps someone wrote; each step passed (✓) or failed (✗)",
	"advanced": "advanced checks: a bot looked inside the game (buttons, player, health, resources), mashed buttons and ran the game's own test scripts",
	"vision":   "a vision model playing by sight; you also get the player's own thoughts with game times",
}

const writeupSystem = `You are a game playtester writing feedback for the game's developer.
An automated tester just played the game. It was %s. You get the record of that session: what the tester did, deaths, errors, challenge counts, notes B.M.O's checks already made, and screenshots from the start to the end, oldest first.

First look at every screenshot in order and at the last one most: it shows how the session ended (for example a game over, a win or a menu). Say that in the summary. The screenshots are the truth when the player's thoughts disagree with them.

Write what a careful human tester would tell the developer: what worked, what was confusing, where the player got stuck or died, visual problems you can see in the screenshots, controls that seemed not to respond, and challenges that look too hard or too easy.
Only write what the record or the screenshots show. Don't repeat B.M.O's notes. A bot or model that clearly didn't understand the game is not the game's fault: say so once.
When a test step failed, say in test_fixes whether it looks like a game bug or a wrong test (a wrong button name, a wait that is too short, a check on the wrong node), and how to fix the test line.

Answer with JSON only, no other text:
{"summary": "2 to 4 plain sentences", "worked": ["short things that worked"], "test_fixes": ["step 3: the button is called Start, not Play"], "notes": [{"kind": "<kind>", "severity": "minor|major|blocker", "text": "one or two plain sentences", "at_s": <game seconds or 0>}]}
At most 8 notes. Kinds:
%s`

// writeupFrames is the most screenshots a level 5 write-up gets.
const writeupFrames = 8

// smallJPEG scales a base64 JPEG down to width, so that many screenshots fit
// a small model. A frame it cannot read stays as it is.
func smallJPEG(b64 string, width int) string {
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return b64
	}
	src, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil || src.Bounds().Dx() <= width {
		return b64
	}
	out, err := scaledJPEG(src, width)
	if err != nil {
		return b64
	}
	return out
}

// writeUp asks the report model about a playtest and files its notes.
func (t *tester) writeUp(rec playRecord) {
	cfg := t.m.cfg
	if base, _ := cfg.chatURL(); cfg.ReportModel == "" || base == "" || t.req.NoReport {
		return
	}
	if rec.Level == "" {
		rec.Level = t.req.Level
	}
	var kinds []string
	for _, k := range NoteKinds {
		kinds = append(kinds, fmt.Sprintf("- %s: %s", k.Name, k.Label))
	}
	words := levelWords[rec.Level]
	if words == "" {
		words = "a bot"
	}
	system := fmt.Sprintf(writeupSystem, words, strings.Join(kinds, "\n"))

	var b strings.Builder
	fmt.Fprintf(&b, "Game: %s\n", rec.Game)
	if rec.Level == "vision" {
		fmt.Fprintf(&b, "Goal given to the player: %s\nPlayer model: %s\nPlayed %.1f s of game time in %d steps of 200 ms; %d steps pressed nothing.\n", rec.Goal, rec.Model, rec.Seconds, rec.Steps, rec.Idle)
	}
	if rec.Stop != "" {
		fmt.Fprintf(&b, "How it ended: %s\n", rec.Stop)
	}
	if rec.Keys != "" {
		fmt.Fprintf(&b, "Keys it held most: %s\n", rec.Keys)
	}
	if len(rec.Deaths) > 0 {
		var d []string
		for _, x := range rec.Deaths {
			d = append(d, fmt.Sprintf("%.1f s", x))
		}
		fmt.Fprintf(&b, "Died at: %s\n", strings.Join(d, ", "))
	}
	if ch := t.m.Challenges(t.id); len(ch) > 0 {
		b.WriteString("Challenges (from the game's own events):\n")
		for _, l := range challengeLines(ch) {
			b.WriteString("  " + l + "\n")
		}
	}
	notes, _ := t.m.db.Notes(t.id)
	if len(notes) > 0 {
		b.WriteString("Notes B.M.O already has (don't repeat them):\n")
		for i, n := range notes {
			if i == 30 {
				break
			}
			fmt.Fprintf(&b, "  - %s: %s\n", n.Kind, clip(oneLine(n.Text, 200), 200))
		}
	}
	if len(rec.Did) > 0 {
		b.WriteString("What the tester did, in order:\n")
		for i, d := range rec.Did {
			if i == 150 {
				fmt.Fprintf(&b, "  … %d more\n", len(rec.Did)-150)
				break
			}
			b.WriteString("  " + clip(oneLine(d, 300), 300) + "\n")
		}
	}
	if len(rec.Metrics) > 0 {
		mb, _ := json.Marshal(rec.Metrics)
		fmt.Fprintf(&b, "Numbers: %s\n", clip(string(mb), 600))
	}
	if errs, _ := t.m.db.Logs(t.id, t.logStart, "error", 20); len(errs) > 0 {
		b.WriteString("Error lines from the game's log during this playtest (first 20 at most):\n")
		for _, l := range errs {
			b.WriteString("  " + clip(oneLine(l.Text, 200), 200) + "\n")
		}
	}
	if rec.Level == "vision" {
		b.WriteString("The player's thoughts:\n")
		if len(rec.Thoughts) == 0 {
			b.WriteString("  (none)\n")
		}
	}
	for i, th := range rec.Thoughts {
		if i == 120 {
			fmt.Fprintf(&b, "  … %d more\n", len(rec.Thoughts)-120)
			break
		}
		b.WriteString("  " + th + "\n")
	}
	content := []any{map[string]any{"type": "text", "text": b.String()}}
	for i, f := range rec.Frames {
		if i < len(rec.FrameAt) {
			content = append(content, map[string]any{"type": "text", "text": fmt.Sprintf("Screenshot %d of %d, %.1f s in:", i+1, len(rec.Frames), rec.FrameAt[i])})
		}
		content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64," + f}})
	}

	ctx, cancel := context.WithTimeout(t.ctx, 10*time.Minute)
	defer cancel()
	who := rec.Model
	if who == "" {
		who = map[string]string{"basic": "the button masher", "todo": "the to-do list bot", "advanced": "the advanced checks bot"}[rec.Level]
		if who == "" {
			who = "the bot"
		}
	}
	t.did("📝 Asking %s to write up what %s went through…", cfg.ReportModel, who)
	text, err := t.m.chat(ctx, cfg.ReportModel, system, content)
	if err != nil && len(rec.Frames) > 0 {
		// A text-only model refuses pictures: try once more without them.
		text, err = t.m.chat(ctx, cfg.ReportModel, system, content[:1])
	}
	if err != nil {
		t.did("✗ no write-up: %s", clip(err.Error(), 200))
		return
	}
	var rep writeupReply
	if i, j := strings.Index(text, "{"), strings.LastIndex(text, "}"); i >= 0 && j > i {
		err = json.Unmarshal([]byte(text[i:j+1]), &rep)
	} else {
		err = fmt.Errorf("no JSON")
	}
	if err != nil {
		t.did("✗ the write-up wasn't readable: %s", clip(oneLine(text, 160), 160))
		return
	}
	if s := strings.TrimSpace(rep.Summary); s != "" {
		t.did("📝 %s", clip(oneLine(s, 800), 800))
	}
	for i, w := range rep.Worked {
		if i == 8 {
			break
		}
		if w = strings.TrimSpace(w); w != "" {
			t.did("✓ worked: %s", clip(oneLine(w, 200), 200))
		}
	}
	for i, f := range rep.TestFix {
		if i == 8 {
			break
		}
		if f = strings.TrimSpace(f); f != "" {
			t.did("🔧 test: %s", clip(oneLine(f, 300), 300))
		}
	}
	by := clip("write-up by "+cfg.ReportModel, 60)
	filed := 0
	for i, n := range rep.Notes {
		if i == 8 {
			break
		}
		text := clip(oneLine(n.Text, 600), 600)
		if n.At > 0 && n.At <= rec.Seconds+1 {
			text = fmt.Sprintf("%s (%.1f s in)", text, n.At)
		}
		// Source "model": unverified until a person sees it too. An unknown
		// kind or severity is refused by AddNote.
		if _, added, err := t.m.AddNote(store.Note{RunID: t.id, By: by, Source: "model", Kind: n.Kind, Severity: n.Severity, Text: text}); err == nil && added {
			filed++
		}
	}
	if filed > 0 {
		t.m.mu.Lock()
		t.p.Found += filed
		t.m.mu.Unlock()
	}
	t.did("The write-up added %d notes (unverified until you see them too)", filed)
}

// chat asks a chat model on the vision server (Argos) one question.
func (m *Manager) chat(ctx context.Context, model, system string, content []any) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model":       model,
		"messages":    []any{map[string]any{"role": "system", "content": system}, map[string]any{"role": "user", "content": content}},
		"max_tokens":  1500,
		"temperature": 0.3,
		"stream":      false,
	})
	base, key := m.cfg.chatURL()
	if base == "" {
		return "", fmt.Errorf("no model server: set BMO_MODEL_URL (Argos's /v1)")
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(base, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Argos-Priority", "low")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return "", fmt.Errorf("the model server didn't answer: %v", scrubKey(err.Error(), key))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("the model server said %d: %s", resp.StatusCode, clip(scrubKey(string(raw), key), 300))
	}
	var out struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || len(out.Choices) == 0 {
		return "", fmt.Errorf("the model server gave back something that isn't a chat reply")
	}
	return out.Choices[0].Message.Content, nil
}

// writeUpPlain writes up a level 1 to 3 playtest: what the bot did and the
// screenshots taken since shot0.
func (t *tester) writeUpPlain(shot0 int) {
	if base, _ := t.m.cfg.chatURL(); t.m.cfg.ReportModel == "" || base == "" || t.req.NoReport {
		return
	}
	r, _ := t.m.db.GetRun(t.id)
	t.m.mu.Lock()
	rec := playRecord{Level: t.req.Level, Game: r.Label, Did: append([]string(nil), t.p.Did...), Metrics: t.p.Metrics}
	t.m.mu.Unlock()
	if n := r.Shots - shot0; n > 0 {
		picks := []int{shot0 + 1, shot0 + (n+1)/2, r.Shots}
		seen := map[int]bool{}
		for _, k := range picks {
			if seen[k] {
				continue
			}
			seen[k] = true
			if f, err := shotJPEG(t.m.ShotPath(t.id, k), 640); err == nil {
				rec.Frames = append(rec.Frames, f)
			}
		}
	}
	t.writeUp(rec)
}

// shotJPEG reads a PNG screenshot and gives it back as a smaller JPEG in
// base64, for a model.
func shotJPEG(path string, width int) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	src, err := png.Decode(f)
	if err != nil {
		return "", err
	}
	return scaledJPEG(src, width)
}

// scaledJPEG is src at most width wide, as a base64 JPEG.
func scaledJPEG(src image.Image, width int) (string, error) {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w > width {
		h = h * width / w
		w = width
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			dst.Set(x, y, src.At(b.Min.X+x*b.Dx()/w, b.Min.Y+y*b.Dy()/h))
		}
	}
	var out bytes.Buffer
	if err := jpeg.Encode(&out, dst, &jpeg.Options{Quality: 75}); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(out.Bytes()), nil
}
