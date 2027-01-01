package lab

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// NoteKind is one kind of playtester feedback.
type NoteKind struct {
	Name     string `json:"name"`
	Label    string `json:"label"`
	Severity string `json:"severity"` // the usual severity when none is given
}

// NoteKinds are the kinds of feedback a playtester gives, in the order the
// dashboard lists them.
var NoteKinds = []NoteKind{
	{"crash", "Error or crash", "blocker"},
	{"control", "Button or control doesn't work", "major"},
	{"glitch", "Glitch, stuck or fell through", "major"},
	{"animation", "Animation or model broken (hands, rigs)", "major"},
	{"numbers", "Numbers off (health, damage, score)", "major"},
	{"too_hard", "Died too fast or too hard", "minor"},
	{"cramped", "Cramped, no room to move", "minor"},
	{"looks_bad", "Looks bad", "minor"},
	{"slow", "Laggy here", "minor"},
	{"other", "Something else", "minor"},
}

// Severities from least to most.
var Severities = []string{"minor", "major", "blocker"}

func noteKind(name string) (NoteKind, bool) {
	for _, k := range NoteKinds {
		if k.Name == name {
			return k, true
		}
	}
	return NoteKind{}, false
}

func kindNames() string {
	names := make([]string, len(NoteKinds))
	for i, k := range NoteKinds {
		names[i] = k.Name
	}
	return strings.Join(names, ", ")
}

// AddNote checks and files a playtester note. It returns the note as kept;
// added is false when the same note was already on the run.
func (m *Manager) AddNote(nt store.Note) (store.Note, bool, error) {
	if _, err := m.db.GetRun(nt.RunID); err != nil {
		return nt, false, fmt.Errorf("no run %s", nt.RunID)
	}
	nt.Kind = strings.TrimSpace(strings.ToLower(nt.Kind))
	if nt.Kind == "" {
		nt.Kind = "other"
	}
	k, ok := noteKind(nt.Kind)
	if !ok {
		return nt, false, fmt.Errorf("kind must be one of %s", kindNames())
	}
	nt.Text = strings.TrimSpace(nt.Text)
	if nt.Text == "" {
		return nt, false, fmt.Errorf("say what happened in text, e.g. \"died 3 seconds after spawning to the spikes\"")
	}
	nt.Severity = strings.TrimSpace(strings.ToLower(nt.Severity))
	if nt.Severity == "" {
		nt.Severity = k.Severity
	}
	if !contains(Severities, nt.Severity) {
		return nt, false, fmt.Errorf("severity must be minor, major or blocker")
	}
	nt.Text, nt.Where, nt.By = clip(nt.Text, 2000), clip(strings.TrimSpace(nt.Where), 300), clip(nt.By, 60)
	if nt.At.IsZero() {
		nt.At = time.Now()
	}
	// What B.M.O's bot, a script or the game found reproduces by itself.
	// A person's or an agent's note waits until someone sees it too
	// (playtest-lab's rule for persona playtesters).
	switch nt.Source {
	case "bot", "script", "game":
		nt.Verified = true
	}
	if len(nt.Repro) > 64<<10 {
		nt.Repro = ""
	}
	n, added, err := m.db.AddNote(nt)
	if err != nil {
		return nt, false, err
	}
	nt.N = n
	return nt, added, nil
}

// Note returns one note.
func (m *Manager) Note(id string, n int) (store.Note, bool) {
	notes, _ := m.db.Notes(id)
	for _, x := range notes {
		if x.N == n {
			return x, true
		}
	}
	return store.Note{}, false
}

// gameEvent is a line a game prints for B.M.O:
//
//	print("[bmo] ", JSON.stringify({"bmo": "damage", "who": "player", "before": 100, "amount": 10, "after": 90}))
//
// Outside B.M.O it is only a log line, so games need nothing extra.
type gameEvent struct {
	Event    string   `json:"bmo"`
	Who      string   `json:"who"`
	Kind     string   `json:"kind"`
	Text     string   `json:"text"`
	Severity string   `json:"severity"`
	Where    string   `json:"where"`
	By       string   `json:"by"`
	Before   *float64 `json:"before"`
	Amount   *float64 `json:"amount"`
	After    *float64 `json:"after"`
	Value    *float64 `json:"value"`
	Max      *float64 `json:"max"`
	Min      *float64 `json:"min"`
	Item     string   `json:"item"`
	Cost     *float64 `json:"cost"`
	Changed  *bool    `json:"changed"`
	What     string   `json:"what"`
	Needs    string   `json:"needs"`
	Has      *bool    `json:"has"`
}

const gamePrefix = "[bmo] "

var unrealPrefix = regexp.MustCompile(`^(?:\[[^\]]*\])*Log[A-Za-z0-9_]+: (?:(?:Display|Log|Warning|Verbose): )?$`)

// gameLines picks game events out of new log lines and turns them into
// notes: health math that doesn't add up, health out of bounds, deaths
// soon after spawning, and notes the game files about itself.
func (m *Manager) gameLines(id string, l *live, lines []store.LogLine) {
	for _, ln := range lines {
		t := strings.TrimSpace(ln.Text)
		// At the start of the line, or after Unreal's own log prefix
		// ("LogTemp: Display: [bmo] ..."); anywhere else it is only text.
		i := strings.Index(t, gamePrefix)
		if i < 0 || (i > 0 && !unrealPrefix.MatchString(t[:i])) {
			continue
		}
		var ev gameEvent
		if json.Unmarshal([]byte(t[i+len(gamePrefix):]), &ev) != nil {
			continue
		}
		for _, nt := range m.judge(l, ev, ln.At) {
			nt.RunID, nt.By, nt.Source, nt.At = id, "game", "game", ln.At
			if nt.Where == "" {
				nt.Where = ev.Where
			}
			_, _, _ = m.AddNote(nt)
		}
	}
}

func orDefault(s, d string) string {
	if strings.TrimSpace(s) == "" {
		return d
	}
	return s
}

// goalCheck notes a goal the game reported without a win soon after
// (playtest-agent's goal-without-win).
func (m *Manager) goalCheck(id string, l *live, now time.Time) {
	m.mu.Lock()
	g := l.goalAt
	if p := m.tests[id]; p != nil && p.Level == "vision" && p.State == "running" {
		// Lockstep play stretches the wall clock; the win may come late.
		g = time.Time{}
	} else if !g.IsZero() && now.Sub(g) > 5*time.Second {
		l.goalAt = time.Time{}
	} else {
		g = time.Time{}
	}
	m.mu.Unlock()
	if !g.IsZero() {
		_, _, _ = m.AddNote(store.Note{RunID: id, By: "game", Source: "game", Kind: "glitch", At: now,
			Text: "reached the goal but the game didn't finish the level (no win within 5 s)"})
	}
}

// Comparison is how a run's notes differ from the run of the same game
// before it.
type Comparison struct {
	Previous string   `json:"previous"`
	New      []int    `json:"new"`  // note numbers on this run not on the last one
	Gone     []string `json:"gone"` // notes the last run had that this one doesn't
}

var digits = regexp.MustCompile(`[0-9]+(\.[0-9]+)?`)

func noteKey(n store.Note) string {
	return n.Kind + "|" + n.Where + "|" + digits.ReplaceAllString(strings.ToLower(n.Text), "#")
}

// Compare lines this run's notes up with the last run of the same game.
// Numbers in the text are ignored, so "fell to 12 FPS" matches "fell to 14 FPS".
func (m *Manager) Compare(id string) (Comparison, bool) {
	r, err := m.db.GetRun(id)
	if err != nil {
		return Comparison{}, false
	}
	prev, ok := m.db.PreviousRun(r)
	if !ok {
		return Comparison{}, false
	}
	now, _ := m.db.Notes(id)
	before, _ := m.db.Notes(prev.ID)
	c := Comparison{Previous: prev.ID, New: []int{}, Gone: []string{}}
	had := map[string]bool{}
	for _, n := range before {
		had[noteKey(n)] = true
	}
	has := map[string]bool{}
	for _, n := range now {
		has[noteKey(n)] = true
		if !had[noteKey(n)] {
			c.New = append(c.New, n.N)
		}
	}
	for _, n := range before {
		// Only what a bot or the game finds is expected to come back.
		if !has[noteKey(n)] && n.Source != "person" && n.Source != "agent" {
			c.Gone = append(c.Gone, n.Text)
		}
	}
	return c, true
}

func num(f *float64) string {
	return strings.TrimSuffix(strings.TrimRight(fmt.Sprintf("%.3f", *f), "0"), ".")
}

// judge checks one game event. l keeps when each character last spawned.
func (m *Manager) judge(l *live, ev gameEvent, at time.Time) []store.Note {
	who := strings.TrimSpace(ev.Who)
	if who == "" {
		who = "player"
	}
	who = clip(who, 60)
	switch ev.Event {
	case "note":
		return []store.Note{{Kind: ev.Kind, Text: ev.Text, Severity: ev.Severity}}
	case "damage", "heal":
		if ev.Before == nil || ev.Amount == nil || ev.After == nil {
			return nil
		}
		want := *ev.Before - *ev.Amount
		verb := "-"
		if ev.Event == "heal" {
			want, verb = *ev.Before+*ev.Amount, "+"
		}
		lo, hi := 0.0, math.Inf(1)
		if ev.Min != nil {
			lo = *ev.Min
		}
		if ev.Max != nil {
			hi = *ev.Max
		}
		want = math.Max(lo, math.Min(hi, want))
		if math.Abs(*ev.After-want) > 0.001 {
			w := want
			return []store.Note{{Kind: "numbers", Text: fmt.Sprintf("%s's health math is off: %s %s %s should be %s, the game says %s",
				who, num(ev.Before), verb, num(ev.Amount), num(&w), num(ev.After))}}
		}
	case "health":
		if ev.Value == nil {
			return nil
		}
		if *ev.Value < 0 {
			return []store.Note{{Kind: "numbers", Text: fmt.Sprintf("%s's health went below zero (%s)", who, num(ev.Value))}}
		}
		if ev.Max != nil && *ev.Value > *ev.Max {
			return []store.Note{{Kind: "numbers", Text: fmt.Sprintf("%s's health is %s, over its max of %s", who, num(ev.Value), num(ev.Max))}}
		}
	case "buy":
		item := clip(orDefault(ev.Item, "something"), 60)
		if ev.Cost == nil || ev.Before == nil {
			return nil
		}
		if *ev.Cost > *ev.Before {
			return []store.Note{{Kind: "numbers", Text: fmt.Sprintf("bought %s for %s with only %s", item, num(ev.Cost), num(ev.Before))}}
		}
		if ev.After != nil && math.Abs(*ev.After-(*ev.Before-*ev.Cost)) > 0.001 {
			w := *ev.Before - *ev.Cost
			return []store.Note{{Kind: "numbers", Text: fmt.Sprintf("buying %s: %s - %s should leave %s, the game says %s", item, num(ev.Before), num(ev.Cost), num(&w), num(ev.After))}}
		}
	case "use":
		if ev.Changed != nil && !*ev.Changed {
			return []store.Note{{Kind: "glitch", Text: fmt.Sprintf("used %s and nothing changed (wasted)", clip(orDefault(ev.Item, "an item"), 60))}}
		}
	case "open":
		if ev.Needs != "" && ev.Has != nil && !*ev.Has {
			return []store.Note{{Kind: "glitch", Text: fmt.Sprintf("opened %s without %s", clip(orDefault(ev.What, "something"), 60), clip(ev.Needs, 60))}}
		}
	case "try", "done", "fail":
		m.mu.Lock()
		l.countChallenge(ev.Event, ev.What)
		m.mu.Unlock()
	case "goal":
		m.mu.Lock()
		l.goalAt = at
		m.mu.Unlock()
	case "win":
		m.mu.Lock()
		l.goalAt = time.Time{}
		l.wonAt = at
		m.mu.Unlock()
	case "spawn":
		m.mu.Lock()
		if l.spawned == nil {
			l.spawned = map[string]time.Time{}
		}
		l.spawned[who] = at
		m.mu.Unlock()
	case "death":
		m.mu.Lock()
		l.deaths++
		since, ok := l.spawned[who]
		if l.lockstep {
			ok = false // the vision playtest stretches the wall clock: no fair timing
		}
		m.mu.Unlock()
		fast := m.cfg.DieFast
		if fast <= 0 {
			fast = 15 * time.Second
		}
		if ok && at.Sub(since) < fast {
			by := ""
			if ev.By != "" {
				by = " (" + clip(ev.By, 80) + ")"
			}
			return []store.Note{{Kind: "too_hard", Text: fmt.Sprintf("%s died %.0f s after spawning%s", who, at.Sub(since).Seconds(), by)}}
		}
	}
	return nil
}
