package lab

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestLab_VisionWriteUpFilesUnverifiedNotes(t *testing.T) {
	fl := &fakeLumine{}
	var mu sync.Mutex
	var report map[string]any
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(raw, &body)
		if body["model"] != "gemma-report" {
			r.Body = io.NopCloser(bytes.NewReader(raw))
			fl.ServeHTTP(w, r)
			return
		}
		mu.Lock()
		report, calls = body, calls+1
		n := calls
		mu.Unlock()
		if n == 1 { // the first try has pictures; say this model can't take them
			http.Error(w, "image input is not supported", 400)
			return
		}
		reply := "```json\n" + `{"summary":"The player ran right and kept falling into the gap.",` +
			`"worked":["running right"],` +
			`"notes":[{"kind":"too_hard","severity":"minor","text":"The gap looks jumpable but the player fell in every time.","at_s":0.6},` +
			`{"kind":"<script>","text":"made-up kind"},` +
			`{"kind":"looks_bad","severity":"huge","text":"bad severity"},` +
			`{"kind":"control","text":"Space didn't seem to jump."}]}` + "\n```"
		b, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"content": reply}}}})
		_, _ = w.Write(b)
	}))
	defer srv.Close()
	m, _, _ := setup(t, Config{VisionURL: srv.URL + "/v1", VisionKey: "model-key", VisionReportModel: "gemma-report"})
	id := startRun(t, m)
	p := waitPlaytest(t, m, id, PlaytestRequest{Level: "vision", Seconds: 1, Goal: "jump the gap"})
	if p.State != "done" {
		t.Fatalf("playtest: %+v", p)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls != 2 {
		t.Fatalf("a refused picture should be retried as text once; calls %d", calls)
	}
	msgs := report["messages"].([]any)
	user := msgs[1].(map[string]any)["content"].([]any)
	text := user[0].(map[string]any)["text"].(string)
	if len(user) != 1 || !strings.Contains(text, "A gap ahead; jump it.") || !strings.Contains(text, "jump the gap") {
		t.Fatalf("the write-up should get the thoughts and goal: %s", text)
	}
	did := strings.Join(p.Did, "\n")
	if !strings.Contains(did, "📝 The player ran right") || !strings.Contains(did, "✓ worked: running right") {
		t.Fatalf("did: %s", did)
	}
	var mine []string
	notes, _ := m.db.Notes(id)
	for _, n := range notes {
		if n.Source == "model" {
			if n.Verified {
				t.Fatal("a model's note must wait for a person")
			}
			mine = append(mine, n.Kind+": "+n.Text)
		}
	}
	want := "too_hard: The gap looks jumpable but the player fell in every time. (0.6 s in)|control: Space didn't seem to jump."
	if strings.Join(mine, "|") != want {
		t.Fatalf("model notes:\n%s\nwant\n%s", strings.Join(mine, "|"), want)
	}

	// Off when asked.
	calls = 0
	mu.Unlock()
	p = waitPlaytest(t, m, id, PlaytestRequest{Level: "vision", Seconds: 1, NoReport: true})
	mu.Lock()
	if calls != 0 || p.State != "done" {
		t.Fatalf("no_report still asked: %d %+v", calls, p.State)
	}
}
