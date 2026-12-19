package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// Test plans: a game plus the playtests to run on it and their settings,
// saved under a name and run with one call: the dashboard's Run button,
// an agent (bmo_run_plan), or a Forgejo runner on push
// (scripts/bmo-plan.sh). Nothing runs on a timer. Plan runs wait in one
// queue and start one at a time, only when the server isn't busy. After
// each one the watcher decides what happens next: code rules rerun a test
// that broke for the lab's reasons (not the game's), and an optional watch
// model (BMO_WATCH_MODEL) may pick one follow-up from a fixed list. Its
// pick is data; anything off the list means "done".

// Plan is a saved set of playtests for one game.
type Plan struct {
	ID   string `json:"id"`
	Name string `json:"name"`

	// What to run: the same fields as POST /api/runs (no uploads in a
	// saved plan: they expire; a run can pass one).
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

	Retries int  `json:"retries"` // reruns when the lab broke (0 to 3, default 1)
	Watch   bool `json:"watch"`   // let the watch model pick a follow-up
	// SendTo: where the fix list goes after a plan run that found
	// something: "issue" (the game's repo) or BMO_FIX_TARGETS names.
	SendTo []string `json:"send_to,omitempty"`

	LastAt time.Time `json:"last_at"`
	Last   string    `json:"last"` // the last plan run's result
}

// RunOptions change one plan run: a branch or commit (a CI runner passes
// the pushed commit), or a build link or upload (a CI runner's export).
type RunOptions struct {
	// The game, when the plan is a preset for any game (or to test
	// another one): a repo, branch and folder, or a build.
	Repo  string `json:"repo"`
	Ref   string `json:"ref"`
	Path  string `json:"path"`
	Build string `json:"build"`
	// Game-specific parts a preset leaves empty: the to-do steps and
	// the vision goal for this game.
	Todo string `json:"todo"`
	Goal string `json:"goal"`
	By   string `json:"by"`
}

// PlanRun is one time a plan ran.
type PlanRun struct {
	ID       string     `json:"id"`
	Plan     string     `json:"plan"`
	Name     string     `json:"name"`
	By       string     `json:"by"`
	Why      string     `json:"why"` // asked, follow-up: ...
	Ref      string     `json:"ref,omitempty"`
	Build    string     `json:"build,omitempty"`
	Queued   time.Time  `json:"queued"`
	Started  time.Time  `json:"started"`
	Ended    time.Time  `json:"ended"`
	Waiting  string     `json:"waiting,omitempty"` // why it hasn't started yet
	Runs     []string   `json:"runs"`              // run ids, the first try first
	Game     string     `json:"game"`              // what it played, in plain words
	Repo     string     `json:"repo,omitempty"`
	Path     string     `json:"path,omitempty"`
	Tests    []FireTest `json:"tests"`
	Result   string     `json:"result"` // queued, running, passed, found, failed
	Notes    int        `json:"notes"`  // new notes in all
	Blocker  int        `json:"blockers"`
	Log      []string   `json:"log"` // what the watcher did, in plain words
	Watch    *WatchPick `json:"watch,omitempty"`
	FollowUp string     `json:"follow_up,omitempty"` // the follow-up plan run's id
	Issue    string     `json:"issue,omitempty"`     // the issue its fix list opened
	Sent     []string   `json:"sent,omitempty"`      // where its fix list went

	tests []PlaytestRequest
	depth int
}

// FireTest is one playtest of a plan run.
type FireTest struct {
	Run   string `json:"run"`
	Level string `json:"level"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
	Found int    `json:"found"`
	Video string `json:"video,omitempty"`
	// Steps is a to-do list's checklist: "✓ step 1: click Start".
	Steps []string `json:"steps,omitempty"`
	// Feedback is the notes this test filed, with their screenshots.
	Feedback []store.Note `json:"feedback,omitempty"`
	// Writeup is the model's write-up: the summary and the 🔧 lines.
	Writeup []string `json:"writeup,omitempty"`
}

// WatchPick is the watch model's choice after a plan run.
type WatchPick struct {
	Model string `json:"model"`
	Pick  string `json:"pick"`
	Why   string `json:"why"`
	Goal  string `json:"goal,omitempty"`
}

// StarterPlans are the presets a new lab starts with. They work on any
// game: Run asks which one. People change or delete them like their own.
func StarterPlans() []Plan {
	return []Plan{
		{Name: "Quick check", Profile: "server", Retries: 1, Tests: []PlaytestRequest{{Level: "basic", Seconds: 20, Rounds: 1}}},
		{Name: "Full check", Profile: "server", Retries: 1, Tests: []PlaytestRequest{{Level: "basic", Seconds: 20, Rounds: 3}, {Level: "advanced", Seconds: 20, Preset: "auto"}}},
		{Name: "Low-end PC check", Profile: "low-end", Retries: 1, Tests: []PlaytestRequest{{Level: "basic", Seconds: 30, Rounds: 2}}},
		{Name: "My steps", Profile: "server", Retries: 1, Tests: []PlaytestRequest{{Level: "todo"}}},
	}
}

// WatchChoices are the only things the watch model may pick.
var WatchChoices = []string{"done", "rerun", "more_rounds", "advanced", "vision", "todo"}

// checkPlan fills in defaults and refuses a bad plan.
func (m *Manager) checkPlan(s *Plan) error {
	s.Name = clip(oneLine(strings.TrimSpace(s.Name), 80), 80)
	if s.Name == "" {
		s.Name = labelFor(StartRequest{Repo: s.Repo, Build: s.Build})
	}
	if strings.HasPrefix(s.Build, "upload:") {
		return fmt.Errorf("uploads are kept 7 days, so a saved plan can't use one; give a link to the build, put it in the repo, or pass the upload when you run the plan")
	}
	if err := m.checkStart(s.start("", RunOptions{})); err != nil {
		return err
	}
	if len(s.Tests) == 0 {
		s.Tests = []PlaytestRequest{{Level: "basic"}}
	}
	if len(s.Tests) > 6 {
		return fmt.Errorf("a plan runs at most 6 playtests")
	}
	for i := range s.Tests {
		t := &s.Tests[i]
		t.HelperGoal = clip(oneLine(strings.TrimSpace(t.HelperGoal), 500), 500)
		if t.Level == "todo" && strings.TrimSpace(t.Todo) == "" {
			continue // a preset: the steps come with Run, or from the helper
		}
		if _, err := checkPlaytest(t); err != nil {
			return fmt.Errorf("test %d: %v", i+1, err)
		}
		if s.Tests[i].Level == "vision" && m.cfg.VisionURL == "" {
			return fmt.Errorf("test %d is a vision playtest but BMO_VISION_URL isn't set", i+1)
		}
		if s.Build != "" && !buildLevels[s.Tests[i].Level] {
			return fmt.Errorf("test %d: an exported build can have the basic or vision playtest only", i+1)
		}
	}
	for _, t := range s.SendTo {
		if _, ok := m.fixTarget(t); !ok && !strings.EqualFold(t, "issue") {
			return fmt.Errorf("send the fix list to %q: no such target (issue, or a name in BMO_FIX_TARGETS)", t)
		}
	}
	if len(s.SendTo) > 5 {
		return fmt.Errorf("send the fix list to 5 places at most")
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

// checkStart checks what a run would be started with.
func (m *Manager) checkStart(req StartRequest) error {
	if err := m.CheckRepo(req.Repo); err != nil {
		return err
	}
	if err := m.checkBuild(req); err != nil {
		return err
	}
	if strings.Contains(req.Ref, "..") || strings.HasPrefix(req.Ref, "-") || strings.ContainsAny(req.Ref, " \r\n") {
		return fmt.Errorf("ref %q is not a branch, tag or commit name", req.Ref)
	}
	_, _, _, err := m.Hardware(req.Profile, req.CPUs, req.MemoryMB)
	return err
}

func (s Plan) start(by string, o RunOptions) StartRequest {
	req := StartRequest{Repo: s.Repo, Ref: s.Ref, Path: s.Path, Label: s.Name, By: by, Build: s.Build, Exe: s.Exe, Args: s.Args,
		Profile: s.Profile, CPUs: s.CPUs, MemoryMB: s.MemoryMB, FPSCap: s.FPSCap}
	switch {
	case o.Build != "": // another build: no repo
		req.Repo, req.Ref, req.Path, req.Build, req.Exe, req.Args = "", "", "", o.Build, "", nil
	case o.Repo != "": // another game: its own branch and folder
		req.Repo, req.Ref, req.Path, req.Build, req.Exe, req.Args = o.Repo, o.Ref, o.Path, "", "", nil
	case o.Ref != "":
		req.Ref = o.Ref
	}
	if o.Repo != "" || o.Build != "" {
		req.Label = s.Name + ": " + labelFor(StartRequest{Repo: req.Repo, Build: req.Build})
	}
	return req
}

// gameOf names what a run of the plan plays, in plain words.
func gameOf(req StartRequest) string {
	switch {
	case req.Build != "":
		return req.Build
	case req.Repo == "":
		return "demo game"
	}
	g := req.Repo
	if req.Ref != "" {
		g += " @ " + req.Ref
	}
	if req.Path != "" {
		g += " / " + req.Path
	}
	return g
}

// Plans lists the plans, by name.
func (m *Manager) Plans() []Plan {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	return m.loadPlans()
}

func (m *Manager) loadPlans() []Plan {
	list := []Plan{}
	if found, err := m.db.GetKV("plans", &list); err == nil && !found {
		list = StarterPlans()
		for i := range list {
			list[i].ID = newID()
		}
		_ = m.db.PutKV("plans", list)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list
}

func (m *Manager) plan(id string) (Plan, bool) {
	for _, p := range m.Plans() {
		if p.ID == id || strings.EqualFold(p.Name, id) {
			return p, true
		}
	}
	return Plan{}, false
}

// SavePlan adds or changes a plan.
func (m *Manager) SavePlan(s Plan) (Plan, error) {
	if err := m.checkPlan(&s); err != nil {
		return Plan{}, err
	}
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list := m.loadPlans()
	found := false
	for i := range list {
		if s.ID != "" && list[i].ID == s.ID {
			s.LastAt, s.Last = list[i].LastAt, list[i].Last
			list[i], found = s, true
		} else if strings.EqualFold(list[i].Name, s.Name) {
			return Plan{}, fmt.Errorf("a plan is already called %q", s.Name)
		}
	}
	if !found {
		if len(list) >= 100 {
			return Plan{}, fmt.Errorf("100 plans at most")
		}
		s.ID = newID()
		list = append(list, s)
	}
	return s, m.db.PutKV("plans", list)
}

// DeletePlan removes a plan (its past runs stay).
func (m *Manager) DeletePlan(id string) bool {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list := m.loadPlans()
	for i := range list {
		if list[i].ID == id {
			list = append(list[:i], list[i+1:]...)
			_ = m.db.PutKV("plans", list)
			return true
		}
	}
	return false
}

func (m *Manager) setPlan(id string, f func(*Plan)) {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	list := m.loadPlans()
	for i := range list {
		if list[i].ID == id {
			f(&list[i])
		}
	}
	_ = m.db.PutKV("plans", list)
}

// PlanRuns are the newest plan runs first, limit at most.
func (m *Manager) PlanRuns(limit int) []PlanRun {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	var list []PlanRun
	_, _ = m.db.GetKV("plan_runs", &list)
	out := []PlanRun{}
	for i := len(list) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, list[i])
	}
	return out
}

// PlanRunOf is one plan run.
func (m *Manager) PlanRunOf(id string) (PlanRun, bool) {
	for _, f := range m.PlanRuns(300) {
		if f.ID == id {
			return f, true
		}
	}
	return PlanRun{}, false
}

func (m *Manager) putRun(f PlanRun) {
	m.schedMu.Lock()
	defer m.schedMu.Unlock()
	var list []PlanRun
	_, _ = m.db.GetKV("plan_runs", &list)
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
	_ = m.db.PutKV("plan_runs", list)
}

// RunPlan queues a plan run and gives it back; it starts when the ones
// before it are done and the server isn't busy.
func (m *Manager) RunPlan(id string, o RunOptions) (PlanRun, error) {
	p, ok := m.plan(id)
	if !ok {
		return PlanRun{}, fmt.Errorf("no plan %s", id)
	}
	req := p.start("", o)
	if err := m.checkStart(req); err != nil {
		return PlanRun{}, err
	}
	tests, err := m.fillTests(p, req, o)
	if err != nil {
		return PlanRun{}, err
	}
	by := clip(oneLine(o.By, 60), 60)
	if by == "" {
		by = "dashboard"
	}
	return m.queue(PlanRun{Plan: p.ID, Name: p.Name, By: by, Why: "asked", Game: gameOf(req), Repo: o.Repo, Path: o.Path,
		Ref: o.Ref, Build: o.Build, tests: tests})
}

// fillTests gives one plan run its tests: the preset's, with this game's
// to-do steps and vision goal where the preset left them empty.
func (m *Manager) fillTests(p Plan, req StartRequest, o RunOptions) ([]PlaytestRequest, error) {
	tests := append([]PlaytestRequest(nil), p.Tests...)
	for i := range tests {
		t := &tests[i]
		if req.Build != "" && !buildLevels[t.Level] {
			return nil, fmt.Errorf("plan %s has a %s playtest, which needs a Godot project, not an exported build", p.Name, t.Level)
		}
		switch t.Level {
		case "todo":
			if strings.TrimSpace(o.Todo) != "" {
				t.Todo = o.Todo
			}
			if strings.TrimSpace(t.Todo) == "" {
				if t.HelperGoal == "" {
					return nil, fmt.Errorf("plan %s has a to-do test with no steps: write this game's steps when you press Run, or give the helper a goal in the plan", p.Name)
				}
				continue
			}
		case "vision":
			if t.Goal == "" {
				t.Goal = clip(strings.TrimSpace(o.Goal), 2000)
			}
		}
		if _, err := checkPlaytest(t); err != nil {
			return nil, fmt.Errorf("test %d (%s): %v", i+1, t.Level, err)
		}
	}
	return tests, nil
}

func (m *Manager) queue(f PlanRun) (PlanRun, error) {
	f.ID, f.Queued, f.Result, f.Runs, f.Tests, f.Log = newID(), time.Now(), "queued", []string{}, []FireTest{}, []string{}
	m.putRun(f)
	select {
	case m.schedPoke <- f:
		return f, nil
	default:
		f.Result, f.Ended = "failed", time.Now()
		f.Log = append(f.Log, "the queue is full (50 plan runs); try again later")
		m.putRun(f)
		return f, fmt.Errorf("the queue is full (50 plan runs); try again later")
	}
}

// RunPlans works through queued plan runs, one at a time, until ctx ends.
func (m *Manager) RunPlans(ctx context.Context) {
	// Plan runs from before a restart can't go on.
	m.schedMu.Lock()
	var list []PlanRun
	_, _ = m.db.GetKV("plan_runs", &list)
	for i := range list {
		if list[i].Result == "queued" || list[i].Result == "running" {
			list[i].Result, list[i].Ended = "failed", time.Now()
			list[i].Log = append(list[i].Log, "B.M.O restarted before this finished; run it again")
		}
	}
	_ = m.db.PutKV("plan_runs", list)
	m.schedMu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case f := <-m.schedPoke:
			m.work(ctx, f)
		}
	}
}

// work waits for a free server, then runs the plan run.
func (m *Manager) work(ctx context.Context, f PlanRun) {
	p, ok := m.plan(f.Plan)
	if !ok {
		f.Result, f.Ended = "failed", time.Now()
		f.Log = append(f.Log, "the plan was deleted before it ran")
		m.putRun(f)
		return
	}
	for {
		busy := m.busyWhy()
		if busy == "" {
			break
		}
		if f.Waiting != busy {
			f.Waiting = busy + "; waiting"
			m.putRun(f)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(planBusyWait):
		}
	}
	f.Waiting = ""
	f = m.fire(ctx, p, f)
	m.autoSend(ctx, p, f)
	m.setPlan(p.ID, func(x *Plan) { x.LastAt, x.Last = time.Now(), f.Result })
}

// planBusyWait is how often a waiting plan run looks again (tests make it short).
var planBusyWait = 30 * time.Second

// busyWhy says why B.M.O shouldn't start a plan run now ("" = go): the
// server's load, or runs people started.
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

// fire runs the tests on a fresh run, reruns them when the lab broke, and
// lets the watcher pick a follow-up (queued as its own plan run).
func (m *Manager) fire(ctx context.Context, s Plan, f PlanRun) PlanRun {
	f.Started, f.Result = time.Now(), "running"
	tests := f.tests
	if len(tests) == 0 {
		tests = s.Tests
	}
	logf := func(format string, a ...any) {
		f.Log = append(f.Log, time.Now().Format("15:04")+" "+fmt.Sprintf(format, a...))
		m.putRun(f)
	}
	m.putRun(f)
	for try := 0; ; {
		res, labErr := m.fireOnce(ctx, s, tests, &f)
		if labErr == errBusy {
			f.Waiting = "the server got busy; waiting"
			m.putRun(f)
			select {
			case <-ctx.Done():
				return f
			case <-time.After(planBusyWait):
			}
			continue
		}
		f.Waiting = ""
		f.Tests = append(f.Tests, res...)
		if labErr == nil {
			break
		}
		if try >= s.Retries {
			f.Result = "failed"
			logf("✗ %s; gave up after %d tries", labErr, try+1)
			break
		}
		try++
		logf("↻ the lab broke (%s), not the game: trying again (%d of %d)", clip(labErr.Error(), 200), try, s.Retries)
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
			if t.State == "failed" || t.State == "skipped" {
				f.Result = "found"
			}
		}
		if f.Notes > 0 {
			f.Result = "found"
		}
	}
	if len(f.Runs) > 0 {
		notes, _ := m.db.Notes(f.Runs[len(f.Runs)-1])
		for _, n := range notes {
			if n.Severity == "blocker" {
				f.Blocker++
			}
		}
	}
	f.Ended = time.Now()
	logf("%s: %d tests, %d new notes (%d blockers)", f.Result, len(f.Tests), f.Notes, f.Blocker)
	if f.Result == "passed" || f.Result == "found" {
		if pick := m.watchPick(ctx, s, f); pick != nil {
			f.Watch = pick
			logf("👀 %s picked %q: %s", pick.Model, pick.Pick, pick.Why)
			if next := m.followUp(tests, *pick); next != nil {
				nf, err := m.queue(PlanRun{Plan: s.ID, Name: s.Name, By: "watcher", Why: "follow-up: " + pick.Pick, Game: f.Game, Repo: f.Repo, Path: f.Path, Ref: f.Ref, Build: f.Build, tests: next, depth: f.depth + 1})
				if err != nil {
					logf("couldn't queue the follow-up: %v", err)
				} else {
					f.FollowUp = nf.ID
					logf("queued the follow-up")
				}
			}
		}
	}
	return f
}

// fireRetryWait is the pause before a rerun (tests make it short).
var fireRetryWait = 30 * time.Second

var errBusy = fmt.Errorf("busy")

// fireOnce runs the tests on one new run. It returns the lab's error when
// the run or a test broke for reasons that aren't the game's.
func (m *Manager) fireOnce(ctx context.Context, s Plan, tests []PlaytestRequest, f *PlanRun) ([]FireTest, error) {
	r, err := m.Start(s.start("plan: "+s.Name, RunOptions{Repo: f.Repo, Ref: f.Ref, Path: f.Path, Build: f.Build}))
	if err != nil {
		if strings.Contains(err.Error(), "busy") || strings.Contains(err.Error(), "are free") {
			return nil, errBusy
		}
		return nil, fmt.Errorf("the run didn't start: %v", err)
	}
	f.Runs = append(f.Runs, r.ID)
	m.putRun(*f)
	defer func() { _, _ = m.Stop(r.ID, "plan tests done") }()
	if _, err := m.WaitReady(ctx, r.ID, 15*time.Minute); err != nil {
		if rr, _ := m.db.GetRun(r.ID); rr.Status != "running" {
			return nil, fmt.Errorf("the run didn't get ready: %v", err)
		}
	}
	var out []FireTest
	for _, t := range tests {
		if strings.TrimSpace(t.Todo) == "" && t.HelperGoal != "" {
			t.helperGoal = t.HelperGoal
		}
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
		before := 0
		old, _ := m.db.Notes(r.ID)
		for _, n := range old {
			before = max(before, n.N)
		}
		done, err := m.StartPlaytest(r.ID, t, "plan: "+s.Name)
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
		for _, d := range p.Did {
			switch {
			case p.Level == "todo" && (strings.HasPrefix(d, "✓ step") || strings.HasPrefix(d, "✗ step")):
				ft.Steps = append(ft.Steps, d)
			case strings.HasPrefix(d, "📝 ") && !strings.HasPrefix(d, "📝 Asking"), strings.HasPrefix(d, "🔧 "):
				ft.Writeup = append(ft.Writeup, d)
			}
		}
		if notes, _ := m.db.Notes(r.ID); len(notes) > 0 {
			for _, n := range notes {
				if n.N > before {
					n.Repro = ""
					ft.Feedback = append(ft.Feedback, n)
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

const watchSystem = `You watch B.M.O, a lab that playtests games. A test plan run just finished. Decide what B.M.O should do next. Pick exactly one:
- done: nothing more is needed
- rerun: run the same tests again, when the results look flaky or surprising
- more_rounds: mash buttons 5 rounds, when deaths or frame drops need more data
- advanced: look inside the game with the advanced checks
- vision: let the vision model play (only if it is offered below)
- todo: write and run a to-do list for a goal you name (Godot games only)
Prefer done unless something in the record needs a closer look. Don't pick the same follow-up twice in a row.
Answer with JSON only: {"pick": "<one>", "why": "one plain sentence", "goal": "for todo: what to test"}`

// watchPick asks the watch model what to do after a fire, if it may.
func (m *Manager) watchPick(ctx context.Context, s Plan, f PlanRun) *WatchPick {
	base, _ := m.cfg.chatURL()
	if !s.Watch || m.cfg.WatchModel == "" || base == "" || f.depth > 0 {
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
	for _, old := range m.PlanRuns(6) {
		if old.Plan == s.ID && old.ID != f.ID && old.Watch != nil {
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

func kindOf(s Plan) string {
	if s.Build != "" {
		return "exported build"
	}
	return "Godot project"
}

// followUp turns the watch model's pick into playtests (nil = none).
func (m *Manager) followUp(tests []PlaytestRequest, p WatchPick) []PlaytestRequest {
	switch p.Pick {
	case "rerun":
		return tests
	case "more_rounds":
		return []PlaytestRequest{{Level: "basic", Rounds: 5, Seconds: 20, NoReport: true}}
	case "advanced":
		return []PlaytestRequest{{Level: "advanced"}}
	case "vision":
		goal := p.Goal
		for _, t := range tests {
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
