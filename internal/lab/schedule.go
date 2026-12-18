package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Schedules run a game's tests by themselves: every few hours, once a day,
// or after each push to its branch, only inside a time window and never
// while the server is busy. One scheduled run at a time, so tests never
// pile up. After each one the watcher decides what happens next: code rules
// rerun a test that broke for the lab's reasons (not the game's), and an
// optional watch model (BMO_WATCH_MODEL) may pick one follow-up from a
// fixed list. Its pick is data; anything off the list means "done".

// Schedule is one game's tests on a timer.
type Schedule struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Enabled bool   `json:"enabled"`

	// What to run: the same fields as POST /api/runs (no uploads: they
	// expire; use a link or the repo).
	Repo     string   `json:"repo"`
	Ref      string   `json:"ref"`
	Path     string   `json:"path"`
	Build    string   `json:"build"`
	Exe      string   `json:"exe"`
	Args     []string `json:"args"`
	Profile  string   `json:"profile"`
	CPUs     float64  `json:"cpus"`
	MemoryMB int64    `json:"memory_mb"`
	FPSCap   int      `json:"fps_cap"`

	// The playtests, in order, on one run.
	Tests []PlaytestRequest `json:"tests"`

	// When: Every ("6h"), Daily ("03:00", the lab's local time), or OnPush
	// (B.M.O checks the branch every 10 minutes). From/To ("01:00",
	// "06:00") is the window runs may start in; empty = any time.
	Every  string `json:"every"`
	Daily  string `json:"daily"`
	OnPush bool   `json:"on_push"`
	From   string `json:"from"`
	To     string `json:"to"`

	Retries int  `json:"retries"` // reruns when the lab broke (0 to 3, default 1)
	Watch   bool `json:"watch"`   // let the watch model pick a follow-up

	NextAt     time.Time `json:"next_at"`
	LastAt     time.Time `json:"last_at"`
	LastCommit string    `json:"last_commit"`
	Waiting    string    `json:"waiting,omitempty"` // why it hasn't started yet
}

// Fire is one time a schedule ran.
type Fire struct {
	ID       string     `json:"id"`
	Schedule string     `json:"schedule"`
	Name     string     `json:"name"`
	Why      string     `json:"why"` // timer, push abc1234, by hand, follow-up: ...
	Started  time.Time  `json:"started"`
	Ended    time.Time  `json:"ended"`
	Runs     []string   `json:"runs"` // run ids, the first try first
	Tests    []FireTest `json:"tests"`
	Result   string     `json:"result"` // passed, found, failed, running
	Notes    int        `json:"notes"`  // new notes in all
	Log      []string   `json:"log"`    // what the watcher did, in plain words
	Watch    *WatchPick `json:"watch,omitempty"`
}

// FireTest is one playtest of a fire.
type FireTest struct {
	Run   string `json:"run"`
	Level string `json:"level"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	Found int    `json:"found"`
	Video string `json:"video,omitempty"`
	// Steps is a to-do list's checklist: "✓ step 1: click Start".
	Steps []string `json:"steps,omitempty"`
}

// WatchPick is the watch model's choice after a fire.
type WatchPick struct {
	Model string `json:"model"`
	Pick  string `json:"pick"`
	Why   string `json:"why"`
	Goal  string `json:"goal,omitempty"`
}

// WatchChoices are the only things the watch model may pick.
var WatchChoices = []string{"done", "rerun", "more_rounds", "advanced", "vision", "todo"}

// checkSchedule fills in defaults and refuses a bad schedule.
func (m *Manager) checkSchedule(s *Schedule) error {
	s.Name = clip(oneLine(strings.TrimSpace(s.Name), 80), 80)
	if s.Name == "" {
		s.Name = labelFor(StartRequest{Repo: s.Repo, Build: s.Build})
	}
	if strings.HasPrefix(s.Build, "upload:") {
		return fmt.Errorf("uploads are kept 7 days, so a schedule can't use one; give a link to the build or put it in the repo")
	}
	req := s.start("")
	if err := m.CheckRepo(req.Repo); err != nil {
		return err
	}
	if err := m.checkBuild(req); err != nil {
		return err
	}
	if _, _, _, err := m.Hardware(s.Profile, s.CPUs, s.MemoryMB); err != nil {
		return err
	}
	if len(s.Tests) == 0 {
		s.Tests = []PlaytestRequest{{Level: "basic"}}
	}
	if len(s.Tests) > 6 {
		return fmt.Errorf("a schedule runs at most 6 playtests")
	}
	for i := range s.Tests {
		if _, err := checkPlaytest(&s.Tests[i]); err != nil {
			return fmt.Errorf("test %d: %v", i+1, err)
		}
		if s.Tests[i].Level == "vision" && m.cfg.VisionURL == "" {
			return fmt.Errorf("test %d is a vision playtest but BMO_VISION_URL isn't set", i+1)
		}
		if s.Build != "" && !buildLevels[s.Tests[i].Level] {
			return fmt.Errorf("test %d: an exported build can have the basic or vision playtest only", i+1)
		}
	}
	n := 0
	if s.Every != "" {
		d, err := time.ParseDuration(s.Every)
		if err != nil || d < 15*time.Minute || d > 30*24*time.Hour {
			return fmt.Errorf("every must be a time from 15m to 720h, e.g. 6h")
		}
		n++
	}
	if s.Daily != "" {
		if _, err := clock(s.Daily); err != nil {
			return fmt.Errorf("daily: %v", err)
		}
		n++
	}
	if s.OnPush {
		if s.Repo == "" || (s.Build != "" && s.Build != "repo") {
			return fmt.Errorf("on_push needs a repo")
		}
		n++
	}
	if n != 1 {
		return fmt.Errorf("pick one of every, daily or on_push")
	}
	if (s.From == "") != (s.To == "") {
		return fmt.Errorf("give both from and to, or neither")
	}
	if s.From != "" {
		if _, err := clock(s.From); err != nil {
			return fmt.Errorf("from: %v", err)
		}
		if _, err := clock(s.To); err != nil {
			return fmt.Errorf("to: %v", err)
		}
	}
	if s.Retries == 0 {
		s.Retries = 1
	}
	if s.Retries < 0 {
		s.Retries = 0
	}
	if s.Retries > 3 {
		return fmt.Errorf("retries is at most 3")
	}
	return nil
}

// clock reads "HH:MM" as minutes after midnight.
func clock(v string) (int, error) {
	h, mm, ok := strings.Cut(strings.TrimSpace(v), ":")
	hh, e1 := strconv.Atoi(h)
	mi, e2 := strconv.Atoi(mm)
	if !ok || e1 != nil || e2 != nil || hh < 0 || hh > 23 || mi < 0 || mi > 59 {
		return 0, fmt.Errorf("%q is not a time like 03:00", v)
	}
	return hh*60 + mi, nil
}

// inWindow says whether t is inside the schedule's start window.
func (s Schedule) inWindow(t time.Time) bool {
	if s.From == "" {
		return true
	}
	from, _ := clock(s.From)
	to, _ := clock(s.To)
	now := t.Hour()*60 + t.Minute()
	if from <= to {
		return now >= from && now < to
	}
	return now >= from || now < to // over midnight
}

// next is when the schedule is due after t (for on_push: the next check).
func (s Schedule) next(t time.Time) time.Time {
	switch {
	case s.Every != "":
		d, _ := time.ParseDuration(s.Every)
		return t.Add(d)
	case s.Daily != "":
		c, _ := clock(s.Daily)
		day := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
		at := day.Add(time.Duration(c) * time.Minute)
		if !at.After(t) {
			at = at.AddDate(0, 0, 1)
		}
		return at
	default:
		return t.Add(10 * time.Minute)
	}
}

func (s Schedule) start(by string) StartRequest {
	return StartRequest{Repo: s.Repo, Ref: s.Ref, Path: s.Path, Label: s.Name, By: by, Build: s.Build, Exe: s.Exe, Args: s.Args,
		Profile: s.Profile, CPUs: s.CPUs, MemoryMB: s.MemoryMB, FPSCap: s.FPSCap}
}

// Schedules lists the schedules, by name.
func (m *Manager) Schedules() []Schedule {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	return m.loadSchedules()
}

func (m *Manager) loadSchedules() []Schedule {
	var list []Schedule
	_, _ = m.db.GetKV("schedules", &list)
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

// SaveSchedule adds or changes a schedule.
func (m *Manager) SaveSchedule(s Schedule) (Schedule, error) {
	if err := m.checkSchedule(&s); err != nil {
		return Schedule{}, err
	}
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list := m.loadSchedules()
	found := false
	for i := range list {
		if list[i].ID == s.ID && s.ID != "" {
			s.LastAt, s.LastCommit = list[i].LastAt, list[i].LastCommit
			list[i], found = s, true
		}
	}
	if !found {
		if len(list) >= 50 {
			return Schedule{}, fmt.Errorf("50 schedules at most")
		}
		s.ID = newID()
		list = append(list, s)
	}
	s.NextAt = s.next(time.Now())
	if s.OnPush {
		s.NextAt = time.Now()
	}
	for i := range list {
		if list[i].ID == s.ID {
			list[i] = s
		}
	}
	return s, m.db.PutKV("schedules", list)
}

// DeleteSchedule removes a schedule (its past fires stay).
func (m *Manager) DeleteSchedule(id string) bool {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list := m.loadSchedules()
	for i := range list {
		if list[i].ID == id {
			list = append(list[:i], list[i+1:]...)
			_ = m.db.PutKV("schedules", list)
			return true
		}
	}
	return false
}

func (m *Manager) setSchedule(id string, f func(*Schedule)) {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list := m.loadSchedules()
	for i := range list {
		if list[i].ID == id {
			f(&list[i])
		}
	}
	_ = m.db.PutKV("schedules", list)
}

// Fires are the newest scheduled runs first, limit at most.
func (m *Manager) Fires(limit int) []Fire {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	var list []Fire
	_, _ = m.db.GetKV("fires", &list)
	out := []Fire{}
	for i := len(list) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, list[i])
	}
	return out
}

func (m *Manager) putFire(f Fire) {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	var list []Fire
	_, _ = m.db.GetKV("fires", &list)
	done := false
	for i := range list {
		if list[i].ID == f.ID {
			list[i], done = f, true
		}
	}
	if !done {
		list = append(list, f)
	}
	if len(list) > 300 {
		list = list[len(list)-300:]
	}
	_ = m.db.PutKV("fires", list)
}

// FireNow runs a schedule as soon as the server isn't busy.
func (m *Manager) FireNow(id string) error {
	for _, s := range m.Schedules() {
		if s.ID == id {
			m.setSchedule(id, func(s *Schedule) { s.NextAt = time.Now(); s.Waiting = "asked to run now" })
			m.pokeSchedules()
			return nil
		}
	}
	return fmt.Errorf("no schedule %s", id)
}

func (m *Manager) pokeSchedules() {
	select {
	case m.schedPoke <- struct{}{}:
	default:
	}
}

// RunSchedules starts due schedules until ctx ends.
func (m *Manager) RunSchedules(ctx context.Context) {
	tk := time.NewTicker(30 * time.Second)
	defer tk.Stop()
	for {
		m.scheduleTick(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		case <-m.schedPoke:
		}
	}
}

// scheduleTick runs at most one due schedule, to the end.
func (m *Manager) scheduleTick(ctx context.Context, now time.Time) {
	for _, s := range m.Schedules() {
		if !s.Enabled && s.Waiting != "asked to run now" {
			continue
		}
		if s.NextAt.After(now) {
			continue
		}
		byHand := s.Waiting == "asked to run now"
		if !byHand && !s.inWindow(now) {
			m.setSchedule(s.ID, func(x *Schedule) { x.Waiting = "outside its window (" + s.From + " to " + s.To + ")" })
			continue
		}
		why := "timer"
		if byHand {
			why = "by hand"
		}
		commit := ""
		if s.OnPush && !byHand {
			c, err := m.headCommit(ctx, s.Repo, s.Ref)
			if err != nil {
				m.setSchedule(s.ID, func(x *Schedule) {
					x.NextAt = s.next(now)
					x.Waiting = "couldn't check the branch: " + clip(err.Error(), 200)
				})
				continue
			}
			if c == s.LastCommit {
				m.setSchedule(s.ID, func(x *Schedule) { x.NextAt = s.next(now); x.Waiting = "no new push since " + short(c) })
				continue
			}
			commit, why = c, "push "+short(c)
		}
		if busy := m.busyWhy(); busy != "" {
			m.setSchedule(s.ID, func(x *Schedule) {
				x.NextAt = now.Add(5 * time.Minute)
				x.Waiting = busy + "; trying again in 5 minutes"
			})
			continue
		}
		f := m.fire(ctx, s, why, s.Tests, 0)
		m.setSchedule(s.ID, func(x *Schedule) {
			x.LastAt, x.NextAt, x.Waiting = time.Now(), x.next(time.Now()), ""
			if commit != "" {
				x.LastCommit = commit
			}
			if f.Result == "waiting" {
				x.NextAt = time.Now().Add(5 * time.Minute)
				x.Waiting = "the server got busy; trying again in 5 minutes"
			}
		})
		return
	}
}

func short(c string) string {
	if len(c) > 7 {
		return c[:7]
	}
	return c
}

// busyWhy says why B.M.O shouldn't start a scheduled run now ("" = go):
// the server's load, or runs people started.
func (m *Manager) busyWhy() string {
	if m.cfg.BusyLoad > 0 && m.load != nil {
		if l, ok := m.load(); ok && l > m.cfg.BusyLoad*0.8 {
			return fmt.Sprintf("the server is busy (load %.2f per core)", l)
		}
	}
	m.mu.Lock()
	n := len(m.active)
	m.mu.Unlock()
	if n >= m.cfg.MaxRuns {
		return "all run slots are in use"
	}
	return ""
}

// headCommit asks the git host for the branch's newest commit.
func (m *Manager) headCommit(ctx context.Context, repo, ref string) (string, error) {
	if ref == "" {
		ref = "HEAD"
	}
	if strings.HasPrefix(ref, "-") || strings.Contains(ref, "..") {
		return "", fmt.Errorf("bad ref")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(m.gitBase(repo), "ls-remote", "--", repo, ref)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("%s", scrub(string(out), m.cfg.GitToken))
	}
	f := strings.Fields(string(out))
	if len(f) == 0 {
		return "", fmt.Errorf("no branch %s", ref)
	}
	return f[0], nil
}

// fire runs the tests on a fresh run, reruns them when the lab broke, and
// lets the watcher pick a follow-up. depth counts follow-ups.
func (m *Manager) fire(ctx context.Context, s Schedule, why string, tests []PlaytestRequest, depth int) Fire {
	f := Fire{ID: newID(), Schedule: s.ID, Name: s.Name, Why: why, Started: time.Now(), Result: "running", Runs: []string{}}
	logf := func(format string, a ...any) {
		f.Log = append(f.Log, time.Now().Format("15:04")+" "+fmt.Sprintf(format, a...))
		m.putFire(f)
	}
	m.putFire(f)
	for try := 0; ; try++ {
		res, labErr := m.fireOnce(ctx, s, tests, &f)
		if labErr == errBusy {
			f.Result = "waiting"
			logf("the server got busy before the run started; trying later")
			break
		}
		f.Tests = append(f.Tests, res...)
		if labErr == nil {
			break
		}
		if try >= s.Retries {
			f.Result = "failed"
			logf("✗ %s; gave up after %d tries", labErr, try+1)
			break
		}
		logf("↻ the lab broke (%s), not the game: trying again (%d of %d)", clip(labErr.Error(), 200), try+1, s.Retries)
		select {
		case <-ctx.Done():
			return f
		case <-time.After(fireRetryWait):
		}
	}
	if f.Result == "running" {
		f.Result = "passed"
		for _, t := range f.Tests {
			f.Notes += t.Found
		}
		if f.Notes > 0 {
			f.Result = "found"
		}
		for _, t := range f.Tests {
			if t.State == "failed" {
				f.Result = "found"
			}
		}
	}
	f.Ended = time.Now()
	logf("%s: %d tests, %d new notes", f.Result, len(f.Tests), f.Notes)
	if f.Result == "passed" || f.Result == "found" {
		if pick := m.watchPick(ctx, s, f, depth); pick != nil {
			f.Watch = pick
			logf("👀 %s picked %q: %s", pick.Model, pick.Pick, pick.Why)
			m.putFire(f)
			if next := m.followUp(s, *pick, f); next != nil {
				if busy := m.waitNotBusy(ctx, followUpWait); busy != "" {
					logf("skipped the follow-up: %s for %s", busy, followUpWait)
				} else {
					m.fire(ctx, s, "follow-up: "+pick.Pick, next, depth+1)
				}
			}
		}
	}
	return f
}

// followUpWait is how long a follow-up waits for the server to calm down.
var followUpWait = 15 * time.Minute

// waitNotBusy waits up to max for the server to be free; it gives back why
// it is still busy ("" = free).
func (m *Manager) waitNotBusy(ctx context.Context, max time.Duration) string {
	end := time.Now().Add(max)
	for {
		busy := m.busyWhy()
		if busy == "" || !time.Now().Before(end) {
			return busy
		}
		select {
		case <-ctx.Done():
			return "B.M.O is stopping"
		case <-time.After(30 * time.Second):
		}
	}
}

// fireRetryWait is the pause before a rerun (tests make it short).
var fireRetryWait = 30 * time.Second

var errBusy = fmt.Errorf("busy")

// fireOnce runs the tests on one new run. It returns the lab's error when
// the run or a test broke for reasons that aren't the game's.
func (m *Manager) fireOnce(ctx context.Context, s Schedule, tests []PlaytestRequest, f *Fire) ([]FireTest, error) {
	r, err := m.Start(s.start("schedule: " + s.Name))
	if err != nil {
		if strings.Contains(err.Error(), "busy") || strings.Contains(err.Error(), "are free") {
			return nil, errBusy
		}
		return nil, fmt.Errorf("the run didn't start: %v", err)
	}
	f.Runs = append(f.Runs, r.ID)
	m.putFire(*f)
	defer func() { _, _ = m.Stop(r.ID, "scheduled tests done") }()
	if _, err := m.WaitReady(ctx, r.ID, 15*time.Minute); err != nil {
		if rr, _ := m.db.GetRun(r.ID); rr.Status != "running" {
			return nil, fmt.Errorf("the run didn't get ready: %v", err)
		}
	}
	var out []FireTest
	for _, t := range tests {
		if t.helperGoal != "" {
			help, err := m.TodoHelp(ctx, r.ID, t.helperGoal, "")
			if err != nil || help.Todo == "" {
				why := "no lines that parse"
				if err != nil {
					why = err.Error()
				}
				out = append(out, FireTest{Run: r.ID, Level: "todo", State: "skipped", Error: "the helper wrote no to-do list: " + clip(why, 200)})
				continue
			}
			t.Todo = help.Todo
		}
		done, err := m.StartPlaytest(r.ID, t, "schedule: "+s.Name)
		if err != nil {
			return out, fmt.Errorf("the %s playtest didn't start: %v", t.Level, err)
		}
		select {
		case <-done:
		case <-ctx.Done():
			return out, ctx.Err()
		}
		p, _ := m.PlaytestOf(r.ID)
		ft := FireTest{Run: r.ID, Level: p.Level, State: p.State, Error: p.Error, Found: p.Found, Video: p.Video}
		if p.Level == "todo" {
			for _, d := range p.Did {
				if strings.HasPrefix(d, "✓ step") || strings.HasPrefix(d, "✗ step") {
					ft.Steps = append(ft.Steps, d)
				}
			}
		}
		out = append(out, ft)
		if p.State == "failed" && labFault(p.Error) {
			return out, fmt.Errorf("the %s playtest broke: %s", p.Level, clip(p.Error, 200))
		}
	}
	return out, nil
}

// labFault says whether a playtest error is the lab's (rerun it) rather
// than the game's (a finding). Crashes and a game that won't start are the
// game's: B.M.O already filed notes for those.
func labFault(e string) bool {
	e = strings.ToLower(e)
	for _, w := range []string{"keeps closing", "didn't start", "game closed"} {
		if strings.Contains(e, w) {
			return false
		}
	}
	return e != ""
}

const watchSystem = `You watch B.M.O, a lab that playtests games on a schedule. A scheduled run just finished. Decide what B.M.O should do next. Pick exactly one:
- done: nothing more is needed
- rerun: run the same tests again, when the results look flaky or surprising
- more_rounds: mash buttons 5 rounds, when deaths or frame drops need more data
- advanced: look inside the game with the advanced checks
- vision: let the vision model play (only if it is offered below)
- todo: write and run a to-do list for a goal you name (Godot games only)
Prefer done unless something in the record needs a closer look. Don't pick the same follow-up twice in a row.
Answer with JSON only: {"pick": "<one>", "why": "one plain sentence", "goal": "for todo: what to test"}`

// watchPick asks the watch model what to do after a fire, if it may.
func (m *Manager) watchPick(ctx context.Context, s Schedule, f Fire, depth int) *WatchPick {
	base, _ := m.cfg.chatURL()
	if !s.Watch || m.cfg.WatchModel == "" || base == "" || depth > 0 {
		return nil // one follow-up per fire at most
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Game: %s (%s)\nWhy it ran: %s\nResult: %s, %d new notes\n", s.Name, kindOf(s), f.Why, f.Result, f.Notes)
	for _, t := range f.Tests {
		fmt.Fprintf(&b, "- %s playtest: %s, %d new notes", t.Level, t.State, t.Found)
		if t.Error != "" {
			fmt.Fprintf(&b, ", stopped: %s", clip(t.Error, 200))
		}
		b.WriteString("\n")
		for _, st := range t.Steps {
			b.WriteString("    " + clip(st, 200) + "\n")
		}
	}
	if len(f.Runs) > 0 {
		last := f.Runs[len(f.Runs)-1]
		notes, _ := m.db.Notes(last)
		for i, n := range notes {
			if i == 25 {
				break
			}
			fmt.Fprintf(&b, "  note %s/%s: %s\n", n.Kind, n.Severity, clip(oneLine(n.Text, 200), 200))
		}
		for _, l := range challengeLines(m.Challenges(last)) {
			b.WriteString("  challenge " + l + "\n")
		}
		if c, ok := m.Compare(last); ok {
			cj, _ := json.Marshal(c)
			fmt.Fprintf(&b, "Compared with the run before: %s\n", clip(string(cj), 1500))
		}
	}
	for _, old := range m.Fires(6) {
		if old.Schedule == s.ID && old.ID != f.ID && old.Watch != nil {
			fmt.Fprintf(&b, "An earlier follow-up picked: %s\n", old.Watch.Pick)
			break
		}
	}
	offered := []string{"done", "rerun", "more_rounds"}
	if s.Build == "" {
		offered = append(offered, "advanced", "todo")
	}
	if m.cfg.VisionURL != "" {
		offered = append(offered, "vision")
	}
	fmt.Fprintf(&b, "Offered: %s\n", strings.Join(offered, ", "))
	cctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	text, err := m.chat(cctx, m.cfg.WatchModel, watchSystem, []any{map[string]any{"type": "text", "text": b.String()}})
	if err != nil {
		return &WatchPick{Model: m.cfg.WatchModel, Pick: "done", Why: "no answer: " + clip(err.Error(), 160)}
	}
	var rep WatchPick
	if i, j := strings.Index(text, "{"), strings.LastIndex(text, "}"); i >= 0 && j > i {
		_ = json.Unmarshal([]byte(text[i:j+1]), &rep)
	}
	rep.Model = m.cfg.WatchModel
	rep.Pick = strings.ToLower(strings.TrimSpace(rep.Pick))
	rep.Why = clip(oneLine(rep.Why, 300), 300)
	rep.Goal = clip(oneLine(strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rep.Goal), "for todo:")), 300), 300)
	if !contains(offered, rep.Pick) {
		rep.Why = fmt.Sprintf("picked %q, which isn't on the list; treated as done", clip(rep.Pick, 40))
		rep.Pick = "done"
	}
	return &rep
}

func kindOf(s Schedule) string {
	if s.Build != "" {
		return "exported build"
	}
	return "Godot project"
}

// followUp turns the watch model's pick into playtests (nil = none).
func (m *Manager) followUp(s Schedule, p WatchPick, f Fire) []PlaytestRequest {
	switch p.Pick {
	case "rerun":
		return s.Tests
	case "more_rounds":
		return []PlaytestRequest{{Level: "basic", Rounds: 5, Seconds: 20, NoReport: true}}
	case "advanced":
		return []PlaytestRequest{{Level: "advanced"}}
	case "vision":
		goal := p.Goal
		for _, t := range s.Tests {
			if t.Level == "vision" && t.Goal != "" {
				goal = t.Goal
			}
		}
		return []PlaytestRequest{{Level: "vision", Goal: goal}}
	case "todo":
		return []PlaytestRequest{{Level: "todo", helperGoal: orDefault(p.Goal, "the main things a player does")}}
	}
	return nil
}
