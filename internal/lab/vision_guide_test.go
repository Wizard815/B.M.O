package lab

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGuide(t *testing.T) {
	var asked string
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		asked = string(b)
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"<think>x</think>\nClick \"Bake\"\nat the bottom left."}}]}`))
	}))
	defer s.Close()
	m := &Manager{}
	m.cfg.VisionURL = s.URL
	g := &guide{m: m, model: "big", system: "coach"}
	now, err := g.ask(context.Background(), 5, "abc", []string{"I see a shop"})
	if err != nil || now != `Click "Bake" at the bottom left.` || g.plans != 1 {
		t.Fatalf("got %q, %v, %d", now, err, g.plans)
	}
	if !strings.Contains(asked, `"model":"big"`) || !strings.Contains(asked, "I see a shop") {
		t.Fatalf("asked %s", asked)
	}
	long := guidedGoal(strings.Repeat("goal ", 300), now)
	if !strings.Contains(oneLine(long, 600), now) {
		t.Fatal("the instruction was clipped away")
	}
}
