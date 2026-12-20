package lab

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/wizard815/bmo/internal/store"
)

// Challenges: a game says when a player tries something and when they make
// it, and B.M.O counts, in any playtest level and any engine:
//
//	[bmo] {"bmo": "try", "what": "big jump"}
//	[bmo] {"bmo": "done", "what": "big jump"}
//	[bmo] {"bmo": "fail", "what": "big jump"}   (optional)
//
// That answers "did the jump work?" and "was this room too hard?" with
// numbers: "big jump: made it 2 of 14 tries".

// Challenge is one thing the game asked the player to do.
type Challenge struct {
	What  string  `json:"what"`
	Tries int     `json:"tries"`
	Done  int     `json:"done"`
	Fails int     `json:"fails"`
	Rate  float64 `json:"rate"` // done / tries
	Hard  bool    `json:"hard"` // under the pass rate after enough tries
}

const challengeMinTries = 5

func (m *Manager) passRate() float64 {
	if m.cfg.ChallengePass > 0 {
		return m.cfg.ChallengePass
	}
	return 0.3
}

// countChallenge adds one try, done or fail. m.mu must be held.
func (l *live) countChallenge(kind, what string) {
	what = clip(strings.TrimSpace(what), 80)
	if what == "" {
		what = "unnamed challenge"
	}
	if l.challenges == nil {
		l.challenges = map[string]*Challenge{}
	}
	c := l.challenges[what]
	if c == nil {
		if len(l.challenges) >= 100 {
			return
		}
		c = &Challenge{What: what}
		l.challenges[what] = c
	}
	switch kind {
	case "try":
		c.Tries++
	case "done":
		c.Done++
	case "fail":
		c.Fails++
	}
}

func (m *Manager) finishChallenges(list []Challenge) []Challenge {
	for i := range list {
		c := &list[i]
		// A done or a fail the game didn't announce with a try is a try too.
		c.Tries = max(c.Tries, c.Done+c.Fails)
		if c.Tries > 0 {
			c.Rate = math.Round(float64(c.Done)/float64(c.Tries)*100) / 100
		}
		c.Hard = c.Tries >= challengeMinTries && float64(c.Done)/float64(c.Tries) < m.passRate()
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].Hard != list[j].Hard {
			return list[i].Hard
		}
		if list[i].Rate != list[j].Rate {
			return list[i].Rate < list[j].Rate
		}
		return list[i].What < list[j].What
	})
	return list
}

// Challenges returns a run's challenges, hardest first.
func (m *Manager) Challenges(id string) []Challenge {
	m.mu.Lock()
	l := m.active[id]
	var list []Challenge
	if l != nil {
		for _, c := range l.challenges {
			list = append(list, *c)
		}
	}
	m.mu.Unlock()
	if l == nil {
		_, _ = m.db.GetKV("challenges:"+id, &list)
	}
	if list == nil {
		return []Challenge{}
	}
	return m.finishChallenges(list)
}

// saveChallenges keeps a run's counts once it ends.
func (m *Manager) saveChallenges(id string, l *live) {
	m.mu.Lock()
	var list []Challenge
	for _, c := range l.challenges {
		list = append(list, *c)
	}
	m.mu.Unlock()
	if len(list) > 0 {
		_ = m.db.PutKV("challenges:"+id, list)
	}
}

// challengeNotes files a "too hard" note for each challenge under the pass
// rate, once per challenge per run, and returns how many it filed.
func (m *Manager) challengeNotes(id, by string) int {
	notes, _ := m.db.Notes(id)
	had := map[string]bool{}
	for _, n := range notes {
		had[n.Where] = true
	}
	filed := 0
	for _, c := range m.Challenges(id) {
		where := "challenge: " + c.What
		if !c.Hard || had[where] {
			continue
		}
		text := fmt.Sprintf("%s: made it %d of %d tries (%.0f%%); under the %.0f%% pass rate, players may get stuck here", c.What, c.Done, c.Tries, c.Rate*100, m.passRate()*100)
		if _, added, _ := m.AddNote(store.Note{RunID: id, By: by, Source: "game", Kind: "too_hard", Text: text, Where: where}); added {
			filed++
		}
	}
	return filed
}

// challengeLines says how each challenge went, for a playtest's log.
func challengeLines(list []Challenge) []string {
	var out []string
	for i, c := range list {
		if i == 10 {
			out = append(out, fmt.Sprintf("… and %d more challenges", len(list)-10))
			break
		}
		mark := "✓"
		switch {
		case c.Hard:
			mark = "✗"
		case c.Done == 0:
			mark = "·"
		}
		out = append(out, fmt.Sprintf("%s %s: made it %d of %d tries", mark, c.What, c.Done, c.Tries))
	}
	return out
}
