package lab

import (
	"strings"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

func TestLab_ChallengesCountTriesAndNoteTheHardOnes(t *testing.T) {
	m, _, _ := setup(t, Config{})
	id := startRun(t, m)
	m.mu.Lock()
	l := m.active[id]
	m.mu.Unlock()
	var lines []store.LogLine
	add := func(n int, text string) {
		for i := 0; i < n; i++ {
			lines = append(lines, store.LogLine{At: time.Now(), Src: "game", Text: text})
		}
	}
	add(6, `[bmo] {"bmo":"try","what":"big jump"}`)
	add(1, `[bmo] {"bmo":"done","what":"big jump"}`)
	add(3, `LogTemp: Display: [bmo] {"bmo":"done","what":"door puzzle"}`) // an Unreal line, no try first
	add(2, `[bmo] {"bmo":"try","what":"boss"}`)
	add(1, `[bmo] {"bmo":"fail","what":"boss"}`)
	m.gameLines(id, l, lines)

	got := map[string]Challenge{}
	for _, c := range m.Challenges(id) {
		got[c.What] = c
	}
	if c := got["big jump"]; c.Tries != 6 || c.Done != 1 || !c.Hard || c.Rate != 0.17 {
		t.Fatalf("big jump: %+v", c)
	}
	if c := got["door puzzle"]; c.Tries != 3 || c.Done != 3 || c.Hard {
		t.Fatalf("door puzzle: %+v", c)
	}
	if c := got["boss"]; c.Tries != 2 || c.Fails != 1 || c.Hard {
		t.Fatalf("boss has too few tries to judge: %+v", c)
	}
	if m.Challenges(id)[0].What != "big jump" {
		t.Fatal("hardest first")
	}
	if n := m.challengeNotes(id, "test"); n != 1 {
		t.Fatalf("one too-hard note, got %d", n)
	}
	if n := m.challengeNotes(id, "test"); n != 0 {
		t.Fatal("the note must not be filed twice")
	}
	notes, _ := m.db.Notes(id)
	if len(notes) != 1 || notes[0].Kind != "too_hard" || !strings.Contains(notes[0].Text, "made it 1 of 6 tries") || !notes[0].Verified {
		t.Fatalf("note: %+v", notes)
	}
	lines2 := challengeLines(m.Challenges(id))
	if !strings.HasPrefix(lines2[0], "✗ big jump") || !strings.Contains(strings.Join(lines2, "|"), "✓ door puzzle: made it 3 of 3") {
		t.Fatalf("lines: %v", lines2)
	}

	if _, err := m.Stop(id, "done"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && len(m.ActiveIDs()) > 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if len(m.Challenges(id)) != 3 {
		t.Fatal("challenges should outlast the run")
	}
}
