// Package store keeps every run, its steps, logs and frame-rate samples in
// SQLite. Screenshots live as PNG files next to the database.
package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

// Run is one test run.
type Run struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	Repo      string    `json:"repo"`
	Ref       string    `json:"ref"`
	Path      string    `json:"path"`
	By        string    `json:"by"`       // who started it: an MCP client name or "dashboard"
	GPU       string    `json:"gpu"`      // GPU kind the run is on ("" = CPU), e.g. mi50
	GPUMode   string    `json:"gpu_mode"` // what was asked: "" (CPU first), "cpu", "auto" or a kind
	GPUReason string    `json:"gpu_reason"`
	GPUOrder  string    `json:"gpu_order"` // GPU choices in order, comma list ("p4,codebox/mi50")
	CPUNode   string    `json:"cpu_node"`  // machine asked for the CPU part ("" = Workshop's default)
	Node      string    `json:"node"`      // machine Workshop put the run on ("" = its default)
	Renderer  string    `json:"renderer"`  // from Godot's "Using Device" line
	Moved     string    `json:"moved"`     // set when the run moved to a GPU
	MovedAt   time.Time `json:"moved_at"`
	GPUNote   string    `json:"gpu_note"` // the last word on moving to a GPU, e.g. "no free GPU: ..."
	Godot     string    `json:"godot"`
	Status    string    `json:"status"` // queued, starting, running, stopping, done, failed
	Phase     string    `json:"phase"`  // runner state while starting
	Error     string    `json:"error"`
	Container string    `json:"-"`
	RunnerURL string    `json:"-"`
	VNCURL    string    `json:"-"`
	Created   time.Time `json:"created"`
	Started   time.Time `json:"started"`
	Ended     time.Time `json:"ended"`
	LastUsed  time.Time `json:"last_used"`

	// Rolled up as the run goes.
	Steps     int     `json:"steps"`
	Errors    int     `json:"errors"`
	Warnings  int     `json:"warnings"`
	Shots     int     `json:"shots"`
	Samples   int     `json:"samples"`
	AvgFPS    float64 `json:"avg_fps"`
	MinFPS    float64 `json:"min_fps"`
	MaxProcMS float64 `json:"max_process_ms"`

	// Hardware the run was limited to, and what it used.
	Profile  string  `json:"profile"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	FPSCap   int     `json:"fps_cap"`
	AvgCores float64 `json:"avg_cores"`
	MaxCores float64 `json:"max_cores"`
	MaxMemMB float64 `json:"max_mem_mb"`

	// Playtester notes filed on the run.
	Notes int `json:"notes"`
}

// Note is one piece of playtester feedback on a run: "cramped here",
// "died too fast", "this button does nothing". People, agents, B.M.O's
// playtest bot and the game itself file them.
type Note struct {
	RunID    string    `json:"run_id"`
	N        int       `json:"n"`
	At       time.Time `json:"at"`
	By       string    `json:"by"`     // who filed it: "dashboard", an MCP client, "bmo-bot basic", "game"
	Source   string    `json:"source"` // person, agent, bot, script, game
	Kind     string    `json:"kind"`   // cramped, looks_bad, too_hard, glitch, control, animation, numbers, slow, crash, other
	Severity string    `json:"severity"`
	Text     string    `json:"text"`
	Where    string    `json:"where"`           // a node path or spot in the game, when known
	Shot     int       `json:"shot"`            // screenshot number, 0 = none
	Step     int       `json:"step"`            // the tool call it came from, 0 = none
	Repro    string    `json:"repro,omitempty"` // JSON: the inputs that led to it, for a replay test
	Verified bool      `json:"verified"`        // seen by B.M.O's bot, the game, or a second person
	// Video and VideoAt: a note a person tagged on a playtest video, at
	// this many seconds into video number Video (0 = none).
	Video   int     `json:"video,omitempty"`
	VideoAt float64 `json:"video_at,omitempty"`
}

// Usage is one reading of a run container's CPU and memory.
type Usage struct {
	N     int64   `json:"n"`
	At    int64   `json:"at"` // unix ms
	Cores float64 `json:"cores"`
	MemMB float64 `json:"mem_mb"`
}

// Active reports whether the run still has a container.
func (r Run) Active() bool {
	switch r.Status {
	case "queued", "starting", "running", "stopping":
		return true
	}
	return false
}

// Step is one tool call made through B.M.O.
type Step struct {
	RunID   string    `json:"run_id"`
	N       int       `json:"n"`
	At      time.Time `json:"at"`
	By      string    `json:"by"`
	Tool    string    `json:"tool"`
	Args    string    `json:"args"`
	OK      bool      `json:"ok"`
	Summary string    `json:"summary"`
	MS      int64     `json:"ms"`
	Shot    int       `json:"shot"` // screenshot number, 0 = none
}

// LogLine is one line of Godot, import, MCP or runner output.
type LogLine struct {
	N     int64     `json:"n"`
	At    time.Time `json:"at"`
	Src   string    `json:"src"`
	Level string    `json:"level"` // error, warning, info
	Text  string    `json:"text"`
}

// Sample is one probe row.
type Sample struct {
	N         int64   `json:"n"`
	T         float64 `json:"t"`
	Launch    int     `json:"launch"`
	FPS       float64 `json:"fps"`
	ProcessMS float64 `json:"process_ms"`
	PhysicsMS float64 `json:"physics_ms"`
	DrawCalls float64 `json:"draw_calls"`
	Objects   float64 `json:"objects"`
	Nodes     float64 `json:"nodes"`
	MemMB     float64 `json:"mem_mb"`
	VRAMMB    float64 `json:"vram_mb"`
}

// Store is the database.
type Store struct{ db *sql.DB }

const schema = `
CREATE TABLE IF NOT EXISTS runs (
  id TEXT PRIMARY KEY, label TEXT, repo TEXT, ref TEXT, path TEXT, by TEXT, gpu TEXT, godot TEXT,
  status TEXT, phase TEXT, error TEXT, container TEXT, runner_url TEXT, vnc_url TEXT,
  created INTEGER, started INTEGER, ended INTEGER, last_used INTEGER,
  steps INTEGER DEFAULT 0, errors INTEGER DEFAULT 0, warnings INTEGER DEFAULT 0, shots INTEGER DEFAULT 0,
  samples INTEGER DEFAULT 0, avg_fps REAL DEFAULT 0, min_fps REAL DEFAULT 0, max_process_ms REAL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS steps (
  run_id TEXT, n INTEGER, at INTEGER, by TEXT, tool TEXT, args TEXT, ok INTEGER, summary TEXT, ms INTEGER, shot INTEGER,
  PRIMARY KEY (run_id, n)
);
CREATE TABLE IF NOT EXISTS logs (
  run_id TEXT, n INTEGER, at INTEGER, src TEXT, level TEXT, text TEXT, PRIMARY KEY (run_id, n)
);
CREATE TABLE IF NOT EXISTS samples (
  run_id TEXT, n INTEGER, t REAL, launch INTEGER, fps REAL, process_ms REAL, physics_ms REAL,
  draw_calls REAL, objects REAL, nodes REAL, mem_mb REAL, vram_mb REAL, PRIMARY KEY (run_id, n)
);
CREATE TABLE IF NOT EXISTS usage (
  run_id TEXT, n INTEGER, at INTEGER, cores REAL, mem_mb REAL, PRIMARY KEY (run_id, n)
);
CREATE TABLE IF NOT EXISTS notes (
  run_id TEXT, n INTEGER, at INTEGER, by TEXT, source TEXT, kind TEXT, severity TEXT, text TEXT, place TEXT, shot INTEGER, step INTEGER,
  repro TEXT DEFAULT '', verified INTEGER DEFAULT 0, PRIMARY KEY (run_id, n)
);
CREATE TABLE IF NOT EXISTS kv (k TEXT PRIMARY KEY, v TEXT);
`

// Open opens (and creates) the database at path.
func Open(path string) (*Store, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(on)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	// Columns added after the first release.
	for _, col := range []string{"profile TEXT DEFAULT ''", "cpus REAL DEFAULT 0", "memory_mb INTEGER DEFAULT 0", "fps_cap INTEGER DEFAULT 0",
		"avg_cores REAL DEFAULT 0", "max_cores REAL DEFAULT 0", "max_mem_mb REAL DEFAULT 0",
		"gpu_mode TEXT DEFAULT ''", "gpu_reason TEXT DEFAULT ''", "renderer TEXT DEFAULT ''", "moved TEXT DEFAULT ''", "moved_at INTEGER DEFAULT 0", "gpu_note TEXT DEFAULT ''",
		"gpu_order TEXT DEFAULT ''", "cpu_node TEXT DEFAULT ''", "node TEXT DEFAULT ''", "notes INTEGER DEFAULT 0"} {
		name := strings.Fields(col)[0]
		var n int
		_ = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('runs') WHERE name=?`, name).Scan(&n)
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE runs ADD COLUMN ` + col); err != nil {
				return nil, fmt.Errorf("add column %s: %w", name, err)
			}
		}
	}
	for _, col := range []string{"repro TEXT DEFAULT ''", "verified INTEGER DEFAULT 0", "video INTEGER DEFAULT 0", "video_at REAL DEFAULT 0"} {
		name := strings.Fields(col)[0]
		var n int
		_ = db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('notes') WHERE name=?`, name).Scan(&n)
		if n == 0 {
			if _, err := db.Exec(`ALTER TABLE notes ADD COLUMN ` + col); err != nil {
				return nil, fmt.Errorf("add column %s: %w", name, err)
			}
		}
	}
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

func ms(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMilli()
}

func tm(v int64) time.Time {
	if v == 0 {
		return time.Time{}
	}
	return time.UnixMilli(v)
}

// PutRun inserts or replaces a run.
func (s *Store) PutRun(r Run) error {
	_, err := s.db.Exec(`INSERT INTO runs (id,label,repo,ref,path,by,gpu,godot,status,phase,error,container,runner_url,vnc_url,created,started,ended,last_used,
steps,errors,warnings,shots,samples,avg_fps,min_fps,max_process_ms,profile,cpus,memory_mb,fps_cap,
gpu_mode,gpu_reason,renderer,moved,moved_at,gpu_note,gpu_order,cpu_node,node) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(id) DO UPDATE SET label=excluded.label, repo=excluded.repo, ref=excluded.ref, path=excluded.path, by=excluded.by, gpu=excluded.gpu,
godot=excluded.godot, status=excluded.status, phase=excluded.phase, error=excluded.error, container=excluded.container,
runner_url=excluded.runner_url, vnc_url=excluded.vnc_url, created=excluded.created, started=excluded.started, ended=excluded.ended,
last_used=excluded.last_used, profile=excluded.profile, cpus=excluded.cpus, memory_mb=excluded.memory_mb, fps_cap=excluded.fps_cap,
gpu_mode=excluded.gpu_mode, gpu_reason=excluded.gpu_reason, renderer=excluded.renderer, moved=excluded.moved, moved_at=excluded.moved_at, gpu_note=excluded.gpu_note,
gpu_order=excluded.gpu_order, cpu_node=excluded.cpu_node, node=excluded.node`,
		r.ID, r.Label, r.Repo, r.Ref, r.Path, r.By, r.GPU, r.Godot, r.Status, r.Phase, r.Error, r.Container, r.RunnerURL, r.VNCURL,
		ms(r.Created), ms(r.Started), ms(r.Ended), ms(r.LastUsed), r.Steps, r.Errors, r.Warnings, r.Shots, r.Samples, r.AvgFPS, r.MinFPS, r.MaxProcMS, r.Profile, r.CPUs, r.MemoryMB, r.FPSCap,
		r.GPUMode, r.GPUReason, r.Renderer, r.Moved, ms(r.MovedAt), r.GPUNote, r.GPUOrder, r.CPUNode, r.Node)
	return err
}

const runCols = `id,label,repo,ref,path,by,gpu,godot,status,phase,error,container,runner_url,vnc_url,created,started,ended,last_used,
steps,errors,warnings,shots,samples,avg_fps,min_fps,max_process_ms,profile,cpus,memory_mb,fps_cap,avg_cores,max_cores,max_mem_mb,
gpu_mode,gpu_reason,renderer,moved,moved_at,gpu_note,gpu_order,cpu_node,node,notes`

func scanRun(sc interface{ Scan(...any) error }) (Run, error) {
	var r Run
	var c, st, en, lu, mv int64
	err := sc.Scan(&r.ID, &r.Label, &r.Repo, &r.Ref, &r.Path, &r.By, &r.GPU, &r.Godot, &r.Status, &r.Phase, &r.Error, &r.Container,
		&r.RunnerURL, &r.VNCURL, &c, &st, &en, &lu, &r.Steps, &r.Errors, &r.Warnings, &r.Shots, &r.Samples, &r.AvgFPS, &r.MinFPS, &r.MaxProcMS,
		&r.Profile, &r.CPUs, &r.MemoryMB, &r.FPSCap, &r.AvgCores, &r.MaxCores, &r.MaxMemMB,
		&r.GPUMode, &r.GPUReason, &r.Renderer, &r.Moved, &mv, &r.GPUNote, &r.GPUOrder, &r.CPUNode, &r.Node, &r.Notes)
	r.Created, r.Started, r.Ended, r.LastUsed, r.MovedAt = tm(c), tm(st), tm(en), tm(lu), tm(mv)
	return r, err
}

// GetRun reads one run.
func (s *Store) GetRun(id string) (Run, error) {
	return scanRun(s.db.QueryRow(`SELECT `+runCols+` FROM runs WHERE id=?`, id))
}

// ListRuns returns the newest runs first.
func (s *Store) ListRuns(limit int) ([]Run, error) {
	rows, err := s.db.Query(`SELECT `+runCols+` FROM runs ORDER BY created DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Run
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// AddStep records a tool call and returns its number.
func (s *Store) AddStep(st Step) (int, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(n),0)+1 FROM steps WHERE run_id=?`, st.RunID).Scan(&n); err != nil {
		return 0, err
	}
	ok := 0
	if st.OK {
		ok = 1
	}
	if _, err := tx.Exec(`INSERT INTO steps VALUES (?,?,?,?,?,?,?,?,?,?)`, st.RunID, n, ms(st.At), st.By, st.Tool, st.Args, ok, st.Summary, st.MS, st.Shot); err != nil {
		return 0, err
	}
	shots := 0
	if st.Shot > 0 {
		shots = 1
	}
	if _, err := tx.Exec(`UPDATE runs SET steps=steps+1, shots=shots+?, last_used=? WHERE id=?`, shots, ms(st.At), st.RunID); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// Steps returns a run's steps in order.
func (s *Store) Steps(runID string) ([]Step, error) {
	rows, err := s.db.Query(`SELECT run_id,n,at,by,tool,args,ok,summary,ms,shot FROM steps WHERE run_id=? ORDER BY n`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Step
	for rows.Next() {
		var st Step
		var at int64
		var ok int
		if err := rows.Scan(&st.RunID, &st.N, &at, &st.By, &st.Tool, &st.Args, &ok, &st.Summary, &st.MS, &st.Shot); err != nil {
			return nil, err
		}
		st.At, st.OK = tm(at), ok == 1
		out = append(out, st)
	}
	return out, rows.Err()
}

// AddNote files a playtester note and returns its number. A note with the
// same kind, place and text as one already on the run is not filed again
// (the playtest bot finds the same bug every time it runs); its number is
// returned with added false.
func (s *Store) AddNote(nt Note) (n int, added bool, err error) {
	tx, err := s.db.Begin()
	if err != nil {
		return 0, false, err
	}
	defer tx.Rollback()
	err = tx.QueryRow(`SELECT n FROM notes WHERE run_id=? AND kind=? AND place=? AND text=?`, nt.RunID, nt.Kind, nt.Where, nt.Text).Scan(&n)
	if err == nil {
		return n, false, nil
	}
	if err != sql.ErrNoRows {
		return 0, false, err
	}
	if err := tx.QueryRow(`SELECT COALESCE(MAX(n),0)+1 FROM notes WHERE run_id=?`, nt.RunID).Scan(&n); err != nil {
		return 0, false, err
	}
	v := 0
	if nt.Verified {
		v = 1
	}
	if _, err := tx.Exec(`INSERT INTO notes (run_id,n,at,by,source,kind,severity,text,place,shot,step,repro,verified,video,video_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		nt.RunID, n, ms(nt.At), nt.By, nt.Source, nt.Kind, nt.Severity, nt.Text, nt.Where, nt.Shot, nt.Step, nt.Repro, v, nt.Video, nt.VideoAt); err != nil {
		return 0, false, err
	}
	if _, err := tx.Exec(`UPDATE runs SET notes=notes+1 WHERE id=?`, nt.RunID); err != nil {
		return 0, false, err
	}
	return n, true, tx.Commit()
}

// Notes returns a run's playtester notes in the order they were filed.
func (s *Store) Notes(runID string) ([]Note, error) {
	rows, err := s.db.Query(`SELECT run_id,n,at,by,source,kind,severity,text,place,shot,step,repro,verified,video,video_at FROM notes WHERE run_id=? ORDER BY n`, runID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Note
	for rows.Next() {
		var nt Note
		var at int64
		var v int
		if err := rows.Scan(&nt.RunID, &nt.N, &at, &nt.By, &nt.Source, &nt.Kind, &nt.Severity, &nt.Text, &nt.Where, &nt.Shot, &nt.Step, &nt.Repro, &v, &nt.Video, &nt.VideoAt); err != nil {
			return nil, err
		}
		nt.At, nt.Verified = tm(at), v == 1
		out = append(out, nt)
	}
	return out, rows.Err()
}

// VerifyNote marks a note as seen again (by a second person, say).
func (s *Store) VerifyNote(runID string, n int) (bool, error) {
	res, err := s.db.Exec(`UPDATE notes SET verified=1 WHERE run_id=? AND n=?`, runID, n)
	if err != nil {
		return false, err
	}
	k, _ := res.RowsAffected()
	return k > 0, nil
}

// PreviousRun is the run of the same game (repo and folder) started just
// before this one, if any.
func (s *Store) PreviousRun(r Run) (Run, bool) {
	p, err := scanRun(s.db.QueryRow(`SELECT `+runCols+` FROM runs WHERE repo=? AND path=? AND created<? AND id<>? ORDER BY created DESC LIMIT 1`, r.Repo, r.Path, ms(r.Created), r.ID))
	return p, err == nil
}

// DeleteNote removes one note, e.g. one a person filed by mistake.
func (s *Store) DeleteNote(runID string, n int) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM notes WHERE run_id=? AND n=?`, runID, n)
	if err != nil {
		return false, err
	}
	k, _ := res.RowsAffected()
	if k > 0 {
		_, err = s.db.Exec(`UPDATE runs SET notes=MAX(notes-1,0) WHERE id=?`, runID)
	}
	return k > 0, err
}

// LastLogN is the number of a run's newest log line.
func (s *Store) LastLogN(runID string) int64 {
	var n int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(n),0) FROM logs WHERE run_id=?`, runID).Scan(&n)
	return n
}

// LastSampleN is the number of a run's newest probe row.
func (s *Store) LastSampleN(runID string) int64 {
	var n int64
	_ = s.db.QueryRow(`SELECT COALESCE(MAX(n),0) FROM samples WHERE run_id=?`, runID).Scan(&n)
	return n
}

// Level guesses a Godot log line's level.
func Level(text string) string {
	t := strings.TrimSpace(text)
	switch {
	case strings.HasPrefix(t, "ERROR:"), strings.HasPrefix(t, "SCRIPT ERROR:"), strings.HasPrefix(t, "USER ERROR:"),
		strings.Contains(t, "Parse Error:"), strings.HasPrefix(t, "FATAL:"), strings.Contains(t, "Segmentation fault"):
		return "error"
	case strings.HasPrefix(t, "WARNING:"), strings.HasPrefix(t, "USER WARNING:"), strings.HasPrefix(t, "SCRIPT WARNING:"):
		return "warning"
	// Exported builds from other engines (build runs):
	// Unity: "NullReferenceException: ...", native crash reports.
	case unityException.MatchString(t), strings.HasPrefix(t, "Crash!!!"), strings.Contains(t, "Received signal SIGSEGV"),
		strings.Contains(t, "Caught signal"), strings.Contains(t, "Native Crash Reporting"):
		return "error"
	// Unreal: "LogFoo: Error: ...", fatal errors, failed checks.
	case strings.HasPrefix(unrealLevel(t), "Error"), strings.Contains(t, "Fatal error:"),
		strings.Contains(t, "Assertion failed:"), strings.Contains(t, "=== Critical error: ==="):
		return "error"
	case unrealLevel(t) == "Warning":
		return "warning"
	}
	return "info"
}

var (
	unityException = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*Exception(: |$)`)
	unrealLog      = regexp.MustCompile(`^(?:\[[^\]]*\])*Log[A-Za-z0-9_]+: (Error|Warning|Fatal): `)
)

// unrealLevel is the verbosity of an Unreal log line ("LogFoo: Error: ..."),
// or "".
func unrealLevel(t string) string {
	if m := unrealLog.FindStringSubmatch(t); m != nil {
		if m[1] == "Fatal" {
			return "Error"
		}
		return m[1]
	}
	return ""
}

// AddLogs appends log lines and counts errors and warnings on the run.
func (s *Store) AddLogs(runID string, lines []LogLine) error {
	if len(lines) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(n),0) FROM logs WHERE run_id=?`, runID).Scan(&n); err != nil {
		return err
	}
	var errs, warns int
	for _, l := range lines {
		n++
		if l.Level == "" {
			l.Level = Level(l.Text)
		}
		// No sound card and no V-Sync in a container: expected, not a bug.
		if strings.Contains(l.Text, "audio_driver") || strings.Contains(l.Text, "audio drivers failed") || strings.HasPrefix(l.Text, "ALSA lib") ||
			strings.Contains(l.Text, "Could not set V-Sync mode") {
			l.Level = "info"
		}
		switch l.Level {
		case "error":
			errs++
		case "warning":
			warns++
		}
		if _, err := tx.Exec(`INSERT INTO logs VALUES (?,?,?,?,?,?)`, runID, n, ms(l.At), l.Src, l.Level, l.Text); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE runs SET errors=errors+?, warnings=warnings+? WHERE id=?`, errs, warns, runID); err != nil {
		return err
	}
	return tx.Commit()
}

// Logs returns lines after n, optionally only one level and up.
func (s *Store) Logs(runID string, after int64, minLevel string, limit int) ([]LogLine, error) {
	q := `SELECT n,at,src,level,text FROM logs WHERE run_id=? AND n>?`
	args := []any{runID, after}
	switch minLevel {
	case "error":
		q += ` AND level='error'`
	case "warning":
		q += ` AND level IN ('error','warning')`
	}
	q += ` ORDER BY n LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []LogLine
	for rows.Next() {
		var l LogLine
		var at int64
		if err := rows.Scan(&l.N, &at, &l.Src, &l.Level, &l.Text); err != nil {
			return nil, err
		}
		l.At = tm(at)
		out = append(out, l)
	}
	return out, rows.Err()
}

// AddSamples appends probe rows and refreshes the run's frame-rate summary.
// The first second of each launch is left out of the summary: the engine is
// still loading and reports a frame rate near zero.
func (s *Store) AddSamples(runID string, samples []Sample) error {
	if len(samples) == 0 {
		return nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int64
	if err := tx.QueryRow(`SELECT COALESCE(MAX(n),0) FROM samples WHERE run_id=?`, runID).Scan(&n); err != nil {
		return err
	}
	for _, x := range samples {
		n++
		if _, err := tx.Exec(`INSERT INTO samples VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`, runID, n, x.T, x.Launch, x.FPS, x.ProcessMS, x.PhysicsMS,
			x.DrawCalls, x.Objects, x.Nodes, x.MemMB, x.VRAMMB); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(`UPDATE runs SET samples=(SELECT COUNT(*) FROM samples WHERE run_id=?1),
avg_fps=COALESCE((SELECT AVG(fps) FROM samples WHERE run_id=?1 AND t>=1.0),0),
min_fps=COALESCE((SELECT MIN(fps) FROM samples WHERE run_id=?1 AND t>=1.0),0),
max_process_ms=COALESCE((SELECT MAX(process_ms) FROM samples WHERE run_id=?1 AND t>=1.0),0) WHERE id=?1`, runID); err != nil {
		return err
	}
	return tx.Commit()
}

// Samples returns probe rows after n.
func (s *Store) Samples(runID string, after int64, limit int) ([]Sample, error) {
	rows, err := s.db.Query(`SELECT n,t,launch,fps,process_ms,physics_ms,draw_calls,objects,nodes,mem_mb,vram_mb FROM samples WHERE run_id=? AND n>? ORDER BY n LIMIT ?`, runID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Sample
	for rows.Next() {
		var x Sample
		if err := rows.Scan(&x.N, &x.T, &x.Launch, &x.FPS, &x.ProcessMS, &x.PhysicsMS, &x.DrawCalls, &x.Objects, &x.Nodes, &x.MemMB, &x.VRAMMB); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// AddUsage records one CPU and memory reading and refreshes the run's
// averages and peaks.
func (s *Store) AddUsage(runID string, u Usage) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO usage SELECT ?1, COALESCE(MAX(n),0)+1, ?2, ?3, ?4 FROM usage WHERE run_id=?1`, runID, u.At, u.Cores, u.MemMB); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE runs SET avg_cores=(SELECT AVG(cores) FROM usage WHERE run_id=?1),
max_cores=(SELECT MAX(cores) FROM usage WHERE run_id=?1), max_mem_mb=(SELECT MAX(mem_mb) FROM usage WHERE run_id=?1) WHERE id=?1`, runID); err != nil {
		return err
	}
	return tx.Commit()
}

// UsageAfter returns readings after n.
func (s *Store) UsageAfter(runID string, after int64, limit int) ([]Usage, error) {
	rows, err := s.db.Query(`SELECT n,at,cores,mem_mb FROM usage WHERE run_id=? AND n>? ORDER BY n LIMIT ?`, runID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Usage
	for rows.Next() {
		var u Usage
		if err := rows.Scan(&u.N, &u.At, &u.Cores, &u.MemMB); err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

// GetKV reads a JSON value saved with PutKV.
func (s *Store) GetKV(k string, out any) (bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT v FROM kv WHERE k=?`, k).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal([]byte(v), out)
}

// PutKV saves a JSON value.
func (s *Store) PutKV(k string, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(`INSERT INTO kv VALUES (?,?) ON CONFLICT(k) DO UPDATE SET v=excluded.v`, k, string(b))
	return err
}
