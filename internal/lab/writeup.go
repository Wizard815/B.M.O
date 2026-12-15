package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// The vision playtest's write-up. Lumine2 only plays: it answers with key
// presses and short thoughts. After it plays, a chat model on the same
// server (BMO_VISION_REPORT_MODEL, e.g. Gemma on Argos) reads what happened
// (its thoughts, deaths, errors, challenges, B.M.O's own notes and a few
// frames) and writes notes like a playtester would. Its notes are data: a
// listed kind and plain text, filed unverified until a person sees them too.

// playRecord is what a vision playtest saw, for the write-up.
type playRecord struct {
	Game, Goal, Model, Stop string
	Seconds                 float64
	Steps, Idle             int
	Thoughts                []string // "12.4 s: I need to jump the gap"
	Deaths                  []float64
	Keys                    string
	Frames                  []string // JPEG base64, oldest first
}

type writeupReply struct {
	Summary string   `json:"summary"`
	Worked  []string `json:"worked"`
	Notes   []struct {
		Kind     string  `json:"kind"`
		Severity string  `json:"severity"`
		Text     string  `json:"text"`
		At       float64 `json:"at_s"`
	} `json:"notes"`
}

const writeupSystem = `You are a game playtester writing feedback for the game's developer.
An AI player (a vision model) just played the game. You get the record of that session: the player's own thoughts with game times, deaths, errors, challenge counts, notes B.M.O's checks already made, and a few screenshots (start, middle, end).

Write what a careful human tester would tell the developer: what worked, what was confusing, where the player got stuck or died, visual problems you can see in the screenshots, controls that seemed not to respond, and challenges that look too hard or too easy.
Only write what the record or the screenshots show. Don't repeat B.M.O's notes. If the player clearly didn't understand the game at all, say so once instead of blaming the game.

Answer with JSON only, no other text:
{"summary": "2 to 4 plain sentences", "worked": ["short things that worked"], "notes": [{"kind": "<kind>", "severity": "minor|major|blocker", "text": "one or two plain sentences", "at_s": <game seconds or 0>}]}
At most 8 notes. Kinds:
%s`

// writeUp asks the report model about a vision playtest and files its notes.
func (t *tester) writeUp(rec playRecord) {
	cfg := t.m.cfg
	if cfg.VisionReportModel == "" || cfg.VisionURL == "" || t.req.NoReport {
		return
	}
	var kinds []string
	for _, k := range NoteKinds {
		kinds = append(kinds, fmt.Sprintf("- %s: %s", k.Name, k.Label))
	}
	system := fmt.Sprintf(writeupSystem, strings.Join(kinds, "\n"))

	var b strings.Builder
	fmt.Fprintf(&b, "Game: %s\nGoal given to the player: %s\nPlayer model: %s\nPlayed %.1f s of game time in %d steps of 200 ms; %d steps pressed nothing.\n", rec.Game, rec.Goal, rec.Model, rec.Seconds, rec.Steps, rec.Idle)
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
	b.WriteString("The player's thoughts:\n")
	if len(rec.Thoughts) == 0 {
		b.WriteString("  (none)\n")
	}
	for i, th := range rec.Thoughts {
		if i == 120 {
			fmt.Fprintf(&b, "  … %d more\n", len(rec.Thoughts)-120)
			break
		}
		b.WriteString("  " + th + "\n")
	}
	content := []any{map[string]any{"type": "text", "text": b.String()}}
	for _, f := range rec.Frames {
		content = append(content, map[string]any{"type": "image_url", "image_url": map[string]any{"url": "data:image/jpeg;base64," + f}})
	}

	ctx, cancel := context.WithTimeout(t.ctx, 10*time.Minute)
	defer cancel()
	t.did("📝 Asking %s to write up what %s went through…", cfg.VisionReportModel, rec.Model)
	text, err := t.m.chat(ctx, cfg.VisionReportModel, system, content)
	if err != nil && len(rec.Frames) > 0 {
		// A text-only model refuses pictures: try once more without them.
		text, err = t.m.chat(ctx, cfg.VisionReportModel, system, content[:1])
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
	by := clip("write-up by "+cfg.VisionReportModel, 60)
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
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(m.cfg.VisionURL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Argos-Priority", "low")
	if m.cfg.VisionKey != "" {
		req.Header.Set("Authorization", "Bearer "+m.cfg.VisionKey)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Minute}).Do(req)
	if err != nil {
		return "", fmt.Errorf("the model server didn't answer: %v", scrubKey(err.Error(), m.cfg.VisionKey))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("the model server said %d: %s", resp.StatusCode, clip(scrubKey(string(raw), m.cfg.VisionKey), 300))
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
