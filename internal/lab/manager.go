// Package lab is the B.M.O service: it starts throwaway run containers,
// passes agents' tool calls through to them, records everything, and serves
// the shared MCP endpoint, the API and the Godot Dashboard.
package lab

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/bmo/internal/docker"
	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/runner"
	"github.com/wizard815/bmo/internal/store"
)

// Config is B.M.O's settings, read from BMO_* environment variables.
type Config struct {
	Addr        string
	DataDir     string
	PublicURL   string
	Token       string // full access: MCP, API, dashboard
	ReadToken   string // read-only API access, for Overseer
	NoSweep     bool   // leave Workshop's runs alone at start: a second copy shares the live one's key
	Open        bool   // no token at all (demo only)
	DockerHost  string
	RunHost     string // host name the Lab uses to reach a run's published ports
	BindIP      string
	Network     string
	RunnerImage string
	GodotLabel  string
	// RunnerImageDotnet runs C# (Godot .NET) games; "" = C# games refused.
	RunnerImageDotnet string
	BuildMaxMB        int64 // largest build archive taken (download or upload); 0 = 4096
	MaxRuns           int
	MaxLife           time.Duration
	IdleLife          time.Duration
	MemoryMB          int64
	CPUs              float64
	GPU               bool     // standalone: allow gpu: "nvidia" runs
	RepoHosts         []string // allowed git hosts; empty = any https host
	GitToken          string
	GitHosts          []string    // hosts GitToken is sent to
	IssueToken        string      // opens issues with fix lists (default GitToken), same hosts
	GitLabHosts       []string    // repo hosts that are GitLab (issues go to /api/v4)
	FixTargets        []FixTarget // where fix lists can be sent (BMO_FIX_TARGETS)
	DemoDir           string      // the demo game's files, for the step picker
	ForgeURL          string      // Forgejo, for the repo pick lists (e.g. http://Forgejo:3000)
	Keep              int         // finished runs kept on disk with screenshots
	MaxCPUs           float64     // most CPUs one run may ask for
	MaxMemoryMB       int64       // most memory one run may ask for

	// Keeping runs from slowing the rest of the server.
	TotalCPUs     float64 // CPU cores all live runs may share; 0 = no budget
	TotalMemoryMB int64   // memory all live runs may share; 0 = no budget
	BusyLoad      float64 // no new runs while the server's load per core is above this; 0 = off
	FPSCap        int     // frame-rate cap for runs that do not set fps_cap; 0 = none

	// Workshop: when WorkshopURL is set, runs go to Workshop as a caller
	// with its own key and limits, and B.M.O needs no Docker of its own.
	WorkshopURL  string
	WorkshopKey  string
	MaxProjectMB int64 // biggest packed project sent to Workshop

	// GPUs on Workshop: the choices in order ("p4", "codebox/mi50"); empty
	// = CPU runs only. CPUNode is the machine for CPU runs ("" = Workshop's
	// default). GPURule says when a CPU-first run moves to a GPU.
	GPUOrder []string
	CPUNode  string
	GPURule  GPURule

	// Playtests.
	DieFast time.Duration // a death sooner than this after spawning is noted as too hard
	// ChallengePass: a challenge made in fewer of its tries than this (after
	// 5 tries) is noted as too hard; 0 = 0.3.
	ChallengePass float64

	// The vision playtester: a game-playing model (Lumine2) reached over
	// an OpenAI-compatible API, Argos by default. Off when VisionURL is "".
	VisionURL        string   // e.g. http://argos:8080/v1
	VisionKey        string   // sent as a bearer token to VisionURL only
	VisionServer     string   // argos (B.M.O keeps the frame history) or lumine (the official server keeps it)
	VisionModels     []string // offered first in the model picker; the first is the default
	VisionWidth      int      // frame width sent to the model (0 = 1280 for Lumine2, 640 else)
	VisionHistory    int      // frames of history sent each step on an argos server (default 8)
	VisionMaxMinutes int      // wall-clock limit for one vision playtest (default 30)

	// Chat models, on ModelURL (Argos's /v1; defaults to VisionURL and its
	// key). They only write text B.M.O reads as data: notes of a listed
	// kind, to-do lines that must parse, a pick from a fixed list.
	ModelURL string
	ModelKey string
	// ReportModel writes up every playtest (levels 1, 2, 3 and 5)
	// afterwards; "" = no write-ups.
	ReportModel string
	// MenuModel is a general vision model that gets a vision playtest past
	// loading screens and menus, and looks again when it is stuck; "" = off.
	MenuModel string
	// HelperModel suggests to-do lists from what B.M.O sees (default ReportModel).
	HelperModel string
	// WatchModel picks the next test after a plan run, from a fixed
	// list (default ReportModel; "" = code rules only).
	WatchModel string

	// Video: the runner records each playtest (ffmpeg) at RecordFPS.
	Record    bool
	RecordFPS int // default 8
}

// chatURL is where chat models are asked, and its key.
func (c Config) chatURL() (string, string) {
	if c.ModelURL != "" {
		return c.ModelURL, c.ModelKey
	}
	return c.VisionURL, c.VisionKey
}

// UseWorkshop says whether runs go to Workshop.
func (c Config) UseWorkshop() bool { return c.WorkshopURL != "" }

// Profile is a named hardware limit for weaker-machine tests.
type Profile struct {
	Name     string  `json:"name"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	Note     string  `json:"note"`
}

// Profiles are the hardware presets, from most to least. "server" uses the
// lab's BMO_RUN_CPUS and BMO_RUN_MEMORY_MB.
func (m *Manager) Profiles() []Profile {
	return []Profile{
		{Name: "server", CPUs: m.cfg.CPUs, MemoryMB: m.cfg.MemoryMB, Note: "the lab's normal run size"},
		{Name: "desktop", CPUs: 4, MemoryMB: 8192, Note: "4 cores, 8 GB"},
		{Name: "laptop", CPUs: 2, MemoryMB: 4096, Note: "2 cores, 4 GB"},
		{Name: "low-end", CPUs: 1, MemoryMB: 2048, Note: "1 core, 2 GB"},
		{Name: "potato", CPUs: 0.5, MemoryMB: 1024, Note: "half a core, 1 GB"},
	}
}

// Hardware works out a run's limits from a profile and any overrides.
func (m *Manager) Hardware(profile string, cpus float64, memMB int64) (string, float64, int64, error) {
	if profile == "" {
		profile = "server"
	}
	var base *Profile
	for _, p := range m.Profiles() {
		if p.Name == profile {
			p := p
			base = &p
		}
	}
	if base == nil {
		return "", 0, 0, fmt.Errorf("profile must be one of server, desktop, laptop, low-end, potato")
	}
	if cpus == 0 {
		cpus = base.CPUs
	} else {
		profile = "custom"
	}
	if memMB == 0 {
		memMB = base.MemoryMB
	} else {
		profile = "custom"
	}
	maxCPU, maxMem := m.cfg.MaxCPUs, m.cfg.MaxMemoryMB
	if maxCPU <= 0 {
		maxCPU = 8
	}
	if maxMem <= 0 {
		maxMem = 16384
	}
	if cpus < 0.25 || cpus > maxCPU {
		return "", 0, 0, fmt.Errorf("cpus must be from 0.25 to %g (BMO_RUN_MAX_CPUS)", maxCPU)
	}
	if memMB < 512 || memMB > maxMem {
		return "", 0, 0, fmt.Errorf("memory_mb must be from 512 to %d (BMO_RUN_MAX_MEMORY_MB)", maxMem)
	}
	return profile, cpus, memMB, nil
}

// Docker is the part of the Docker client the manager uses.
type Docker interface {
	Create(ctx context.Context, s docker.Spec) (string, error)
	PutArchive(ctx context.Context, id, dir string, tar io.Reader) error
	Start(ctx context.Context, id string) error
	Stop(ctx context.Context, id string, grace time.Duration) error
	Remove(ctx context.Context, id string) error
	Inspect(ctx context.Context, id string) (docker.State, error)
	ListByLabel(ctx context.Context, label, value string) ([]string, error)
	Stats(ctx context.Context, id string) (docker.Usage, error)
}

// StartRequest says what to test.
type StartRequest struct {
	Repo  string `json:"repo"`
	Ref   string `json:"ref"`
	Path  string `json:"path"`
	Label string `json:"label"`
	GPU   string `json:"gpu"` // "" CPU first, "cpu", "gpu"/"auto", or a choice ("p4", "codebox/mi50")
	By    string `json:"by"`

	GPUOrder []string `json:"gpu_order"` // overrides BMO_GPU_ORDER
	CPUNode  string   `json:"cpu_node"`  // overrides BMO_CPU_NODE

	// Weaker-hardware tests: a profile, or exact limits, and a frame cap.
	Profile  string  `json:"profile"`
	CPUs     float64 `json:"cpus"`
	MemoryMB int64   `json:"memory_mb"`
	FPSCap   int     `json:"fps_cap"`

	// An exported Linux game from any engine instead of a Godot project:
	// a link to a .zip or .tar.gz, an upload ("upload:<id>"), or "repo" when
	// the repo holds the export. Exe picks the program; Args are added to
	// its command line (docs/builds.md).
	// A Godot project that is in no repo: an uploaded .zip or .tar.gz of its
	// folder ("upload:<id>" from POST /api/builds).
	Project string `json:"project"`

	Build string   `json:"build"`
	Exe   string   `json:"exe"`
	Args  []string `json:"args"`

	// Playtest to run as soon as the run is ready, e.g. {"level":"advanced"}.
	Playtest *PlaytestRequest `json:"playtest,omitempty"`
}

// Manager owns the runs.
type Manager struct {
	cfg    Config
	db     *store.Store
	host   Host
	client *http.Client

	schedMu   sync.Mutex   // plans and plan runs in the store
	schedPoke chan PlanRun // the plan run queue

	mu     sync.Mutex
	active map[string]*live
	tests  map[string]*PlaytestStatus // latest playtest per run
	tools  []mcp.Tool

	load func() (perCore float64, ok bool) // the server's 1-minute load per core

	gpus   []wsGPUInfo // Workshop's GPU list, cached for the dashboard
	gpusAt time.Time
}

type live struct {
	cpus    float64
	memMB   int64
	cancel  context.CancelFunc
	calls   sync.Mutex
	pullMu  sync.Mutex // one pull at a time: the watcher and Stop both pull
	logNext int64
	perfNxt int64

	spawned map[string]time.Time // when each character last spawned (game events), under Manager.mu
	goalAt  time.Time            // when the game last reported reaching a goal without a win, under Manager.mu
	wonAt   time.Time            // when the game last reported a win, under Manager.mu
	onReady *PlaytestRequest     // playtest to start once the run is ready

	lockstep   bool                  // a vision playtest is pausing the game, under Manager.mu
	challenges map[string]*Challenge // the game's try/done/fail counts, under Manager.mu

	project    string // an uploaded project, "upload:<id>"
	build, exe string // build runs: where the build comes from, its program
	args       []string

	// Launch numbers go on after a move to a GPU (guarded by pullMu).
	launchBase, maxLaunch int

	mu         sync.Mutex // guards the fields below
	game       json.RawMessage
	lastLaunch int
	gameSince  time.Time // first frame of the current launch
	lastFPS    time.Time // last frame-rate reading
	fps        []reading
	cores      []reading
	moving     bool
	escalated  bool // moved (or tried and failed): once per run
	nextTry    time.Time
}

// NewManager makes a manager. Runs go to Workshop when cfg.WorkshopURL is
// set, otherwise to dk (B.M.O's own Docker).
func NewManager(cfg Config, db *store.Store, dk Docker) *Manager {
	var host Host
	if cfg.UseWorkshop() {
		host = newWorkshopHost(cfg)
	} else {
		host = newDockerHost(cfg, dk)
	}
	m := &Manager{cfg: cfg, db: db, host: host, active: map[string]*live{}, client: &http.Client{Timeout: 150 * time.Second}, load: hostLoad, schedPoke: make(chan PlanRun, 50)}
	m.tools = defaultTools()
	var saved []mcp.Tool
	if ok, _ := db.GetKV("runtime_tools", &saved); ok && len(saved) > 0 {
		m.tools = saved
	}
	return m
}

// Recover ends runs that were live when B.M.O last stopped and removes
// their containers.
func (m *Manager) Recover(ctx context.Context) {
	if !m.cfg.NoSweep {
		m.host.Sweep(ctx)
	}
	runs, _ := m.db.ListRuns(1000)
	for _, r := range runs {
		if !r.Active() {
			continue
		}
		if r.Container != "" {
			m.host.Remove(ctx, r.Container)
		}
		r.Status, r.Error, r.Ended = "failed", "B.M.O restarted while this run was live", time.Now()
		_ = m.db.PutRun(r)
	}
}

func newID() string {
	b := make([]byte, 5)
	_, _ = rand.Read(b)
	return time.Now().UTC().Format("0102-150405") + "-" + hex.EncodeToString(b)[:6]
}

// CheckRepo refuses repo URLs B.M.O will not clone.
func (m *Manager) CheckRepo(repo string) error {
	if repo == "" {
		return nil
	}
	u, err := url.Parse(repo)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return fmt.Errorf("repo must be an http(s) git URL, like https://github.com/you/game")
	}
	if u.User != nil {
		return fmt.Errorf("put no credentials in the repo URL; B.M.O adds BMO_GIT_TOKEN itself for the hosts in BMO_GIT_TOKEN_HOSTS")
	}
	if len(m.cfg.RepoHosts) > 0 && !contains(m.cfg.RepoHosts, u.Hostname()) && !contains(m.cfg.RepoHosts, u.Host) {
		return fmt.Errorf("repo host %s is not in BMO_REPO_HOSTS (%s)", u.Host, strings.Join(m.cfg.RepoHosts, ", "))
	}
	return nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if strings.EqualFold(x, s) {
			return true
		}
	}
	return false
}

// Start queues a run and returns at once; the run starts in the background.
func (m *Manager) Start(req StartRequest) (store.Run, error) {
	if err := m.CheckRepo(req.Repo); err != nil {
		return store.Run{}, err
	}
	if err := m.checkBuild(req); err != nil {
		return store.Run{}, err
	}
	if req.Project != "" {
		if req.Repo != "" || req.Build != "" {
			return store.Run{}, fmt.Errorf("give one of repo, build or project")
		}
		if _, err := m.uploadPath(req.Project); err != nil {
			return store.Run{}, err
		}
	}
	mode, order, cpuNode, err := m.resolveGPU(req)
	if err != nil {
		return store.Run{}, err
	}
	if strings.Contains(req.Ref, "..") || strings.HasPrefix(req.Ref, "-") {
		return store.Run{}, fmt.Errorf("ref %q is not a branch, tag or commit name", req.Ref)
	}
	profile, cpus, memMB, err := m.Hardware(req.Profile, req.CPUs, req.MemoryMB)
	if err != nil {
		return store.Run{}, err
	}
	if req.Playtest != nil {
		if _, err := checkPlaytest(req.Playtest); err != nil {
			return store.Run{}, err
		}
	}
	fps := req.FPSCap
	if fps < -1 || fps > 1000 {
		return store.Run{}, fmt.Errorf("fps_cap must be from 1 to 1000, 0 for the lab's default, or -1 for no cap")
	}
	if fps == 0 {
		fps = m.cfg.FPSCap
	}
	if fps < 0 {
		fps = 0
	}
	if m.cfg.BusyLoad > 0 && m.load != nil {
		if l, ok := m.load(); ok && l > m.cfg.BusyLoad {
			return store.Run{}, fmt.Errorf("the server is busy (load %.2f per core, limit %.2f, BMO_BUSY_LOAD), so B.M.O is not starting runs that would slow it down; try again in a few minutes", l, m.cfg.BusyLoad)
		}
	}
	m.mu.Lock()
	n := len(m.active)
	if n >= m.cfg.MaxRuns {
		m.mu.Unlock()
		return store.Run{}, fmt.Errorf("all %d run slots are busy; stop a run (bmo_stop_run) or wait for one to finish", m.cfg.MaxRuns)
	}
	usedCPU, usedMem := m.usedLocked()
	if m.cfg.TotalCPUs > 0 && usedCPU+cpus > m.cfg.TotalCPUs+1e-9 {
		m.mu.Unlock()
		return store.Run{}, fmt.Errorf("this run needs %g cores but only %g of the lab's %g are free (BMO_TOTAL_CPUS); pick a smaller profile, or stop a run", cpus, m.cfg.TotalCPUs-usedCPU, m.cfg.TotalCPUs)
	}
	if m.cfg.TotalMemoryMB > 0 && usedMem+memMB > m.cfg.TotalMemoryMB {
		m.mu.Unlock()
		return store.Run{}, fmt.Errorf("this run needs %d MB but only %d of the lab's %d MB are free (BMO_TOTAL_MEMORY_MB); pick a smaller profile, or stop a run", memMB, m.cfg.TotalMemoryMB-usedMem, m.cfg.TotalMemoryMB)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := store.Run{
		ID: newID(), Label: req.Label, Repo: req.Repo, Ref: req.Ref, Path: req.Path, By: req.By,
		GPUMode: mode, GPUOrder: strings.Join(order, ","), CPUNode: cpuNode,
		Godot: m.cfg.GodotLabel, Status: "queued", Created: time.Now(), LastUsed: time.Now(),
		Profile: profile, CPUs: cpus, MemoryMB: memMB, FPSCap: fps,
	}
	if req.Build != "" {
		r.Godot = buildMark
		if req.Build != "repo" && !uploadID.MatchString(req.Build) {
			r.Repo = req.Build
		}
	}
	if r.Label == "" {
		r.Label = labelFor(req)
	}
	l := &live{cancel: cancel, cpus: cpus, memMB: memMB, onReady: req.Playtest, project: req.Project, build: req.Build, exe: req.Exe, args: req.Args}
	m.active[r.ID] = l
	m.mu.Unlock()
	if err := m.db.PutRun(r); err != nil {
		m.drop(r.ID)
		return store.Run{}, err
	}
	go m.launch(ctx, r, l)
	return r, nil
}

// usedLocked is the cores and memory live runs hold. m.mu must be held.
func (m *Manager) usedLocked() (float64, int64) {
	var c float64
	var mem int64
	for _, l := range m.active {
		c += l.cpus
		mem += l.memMB
	}
	return c, mem
}

// Budget is what live runs hold and what the lab allows in all.
func (m *Manager) Budget() map[string]any {
	m.mu.Lock()
	c, mem := m.usedLocked()
	m.mu.Unlock()
	b := map[string]any{"runs_on": m.host.Name(), "used_cpus": c, "used_memory_mb": mem, "total_cpus": m.cfg.TotalCPUs,
		"total_memory_mb": m.cfg.TotalMemoryMB, "busy_load": m.cfg.BusyLoad, "fps_cap": m.cfg.FPSCap}
	if m.load != nil {
		if l, ok := m.load(); ok {
			b["load_per_core"] = math.Round(l*100) / 100
		}
	}
	return b
}

// hostLoad reads the 1-minute load average. /proc/loadavg is not namespaced,
// so inside the lab's container it is still the whole server's load.
func hostLoad() (float64, bool) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0, false
	}
	f := strings.Fields(string(b))
	if len(f) == 0 {
		return 0, false
	}
	l, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, false
	}
	return l / float64(runtime.NumCPU()), true
}

func labelFor(req StartRequest) string {
	if req.Project != "" {
		return "uploaded project"
	}
	if uploadID.MatchString(req.Build) {
		return "uploaded build"
	}
	if req.Build != "" && req.Build != "repo" {
		u, _ := url.Parse(req.Build)
		name := filepath.Base(u.Path)
		if e := archiveExt(name); e != "" {
			name = name[:len(name)-len(e)]
		}
		return name + " (build)"
	}
	if req.Repo == "" {
		return "demo game"
	}
	name := strings.TrimSuffix(filepath.Base(strings.TrimRight(req.Repo, "/")), ".git")
	if req.Ref != "" {
		name += " @ " + req.Ref
	}
	return name
}

func (m *Manager) drop(id string) {
	m.mu.Lock()
	delete(m.active, id)
	m.mu.Unlock()
}

func (m *Manager) update(id string, f func(*store.Run)) store.Run {
	r, err := m.db.GetRun(id)
	if err != nil {
		return r
	}
	f(&r)
	_ = m.db.PutRun(r)
	return r
}

func (m *Manager) runDir(id string) string { return filepath.Join(m.cfg.DataDir, "runs", id) }

func (m *Manager) launch(ctx context.Context, r store.Run, l *live) {
	fail := func(err error) {
		if ctx.Err() != nil {
			return // stopped while starting: Stop has ended it already
		}
		log.Printf("run %s failed: %v", r.ID, err)
		m.update(r.ID, func(x *store.Run) { x.Status, x.Error = "failed", err.Error() })
		m.finish(r.ID, "")
	}
	m.update(r.ID, func(x *store.Run) { x.Status, x.Phase, x.Started = "starting", "creating", time.Now() })
	_ = os.MkdirAll(filepath.Join(m.runDir(r.ID), "shots"), 0o755)

	var src, cleanup string
	switch {
	case isBuild(r):
		m.update(r.ID, func(x *store.Run) { x.Phase = "getting the build" })
		cleanup = filepath.Join(m.runDir(r.ID), "src")
		src = cleanup
		var err error
		if l.build == "repo" {
			err = m.clone(ctx, r.Repo, r.Ref, src)
			if err == nil && r.Path != "" {
				src = filepath.Join(src, filepath.Clean("/"+r.Path))
			}
		} else {
			err = m.fetchBuild(ctx, l.build, src)
		}
		if err != nil {
			_ = os.RemoveAll(cleanup)
			fail(err)
			return
		}
		src = buildRoot(src)
	case l.project != "":
		m.update(r.ID, func(x *store.Run) { x.Phase = "unpacking the project" })
		src = m.srcDir(r.ID)
		cleanup = src
		if err := m.fetchBuild(ctx, l.project, src); err != nil {
			_ = os.RemoveAll(src)
			fail(err)
			return
		}
	case r.Repo != "":
		m.update(r.ID, func(x *store.Run) { x.Phase = "cloning" })
		src = m.srcDir(r.ID)
		cleanup = src
		if err := m.clone(ctx, r.Repo, r.Ref, src); err != nil {
			fail(err)
			return
		}
		if runner.UsesCSharp(filepath.Join(src, filepath.FromSlash(r.Path))) {
			if m.cfg.RunnerImageDotnet == "" {
				_ = os.RemoveAll(src)
				fail(errors.New("this game uses C# (Godot .NET); set BMO_RUNNER_IMAGE_DOTNET to the .NET runner image (docs/dotnet.md)"))
				return
			}
			r = m.update(r.ID, func(x *store.Run) { x.Godot = strings.TrimSpace(x.Godot + " " + dotnetMark) })
		}
	}

	made := func(h string) { m.update(r.ID, func(x *store.Run) { x.Container = h }) }
	phase := func(p string) { m.update(r.ID, func(x *store.Run) { x.Phase = p }) }
	ask := m.askGPU(r.GPUMode)
	pr := PlaceRequest{Run: r, Src: src, Env: runEnv(r, l), GPU: ask, CPUNode: r.CPUNode, Made: made, Phase: phase}
	if ask == wsGPUAuto {
		pr.Order = splitList(r.GPUOrder)
	}
	p, err := m.host.Place(ctx, pr)
	if cleanup != "" && !m.keepSrc(r) {
		_ = os.RemoveAll(cleanup)
	}
	if err != nil {
		fail(err)
		return
	}
	if p.GPU == "" && ask != "" && ask != wsGPUAuto {
		// A fixed choice: Workshop gave it or refused.
		node, kind, _ := strings.Cut(ask, "/")
		if kind == "" {
			node, kind = "", ask
		}
		p.GPU, p.Node = kind, firstSet(p.Node, node)
	}
	r = m.update(r.ID, func(x *store.Run) {
		x.Container, x.RunnerURL, x.VNCURL, x.Phase = p.Handle, p.RunnerURL, p.VNCURL, "booting"
		x.GPU, x.GPUReason, x.Node = p.GPU, p.GPUReason, p.Node
	})
	go m.watch(ctx, r.ID, l)

	deadline := time.Now().Add(15 * time.Minute)
	for time.Now().Before(deadline) {
		var h struct {
			State  string `json:"state"`
			Error  string `json:"error"`
			Tools  int    `json:"tools"`
			Engine string `json:"engine"`
		}
		if err := m.getJSON(ctx, r.RunnerURL+"/health", &h); err == nil {
			switch h.State {
			case "ready":
				m.update(r.ID, func(x *store.Run) {
					x.Status, x.Phase = "running", "ready"
					if isBuild(*x) && h.Engine != "" {
						x.Godot = h.Engine + " " + buildMark
					}
				})
				if !isBuild(r) {
					// A build run offers a smaller set; the list agents see stays Godot's.
					m.refreshTools(ctx, r.RunnerURL)
				}
				if l.onReady != nil {
					if _, err := m.StartPlaytest(r.ID, *l.onReady, r.By+" (on start)"); err != nil {
						log.Printf("run %s: playtest on start: %v", r.ID, err)
					}
				}
				return
			case "failed":
				fail(errors.New(h.Error))
				return
			default:
				m.update(r.ID, func(x *store.Run) { x.Phase = h.State })
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
	fail(errors.New("the runner was not ready after 15 minutes"))
}

func (m *Manager) refreshTools(ctx context.Context, runnerURL string) {
	var out struct {
		Tools []mcp.Tool `json:"tools"`
	}
	if err := m.getJSON(ctx, runnerURL+"/tools", &out); err != nil || len(out.Tools) == 0 {
		return
	}
	m.mu.Lock()
	m.tools = out.Tools
	m.mu.Unlock()
	_ = m.db.PutKV("runtime_tools", out.Tools)
}

// RuntimeTools returns the tools runs offer.
func (m *Manager) RuntimeTools() []mcp.Tool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tools
}

// gitBase is the git options for a repo: no stored credentials, and the
// git token in a one-off header only for listed hosts.
func (m *Manager) gitBase(repo string) []string {
	base := []string{"-c", "credential.helper=", "-c", "core.askPass=true"}
	if u, err := url.Parse(repo); err == nil && m.cfg.GitToken != "" && (contains(m.cfg.GitHosts, u.Hostname()) || contains(m.cfg.GitHosts, u.Host)) {
		basic := base64.StdEncoding.EncodeToString([]byte("bmo:" + m.cfg.GitToken))
		base = append(base, "-c", "http.extraHeader=Authorization: Basic "+basic)
	}
	return base
}

func (m *Manager) clone(ctx context.Context, repo, ref, dst string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	base := m.gitBase(repo)
	args := append(append([]string{}, base...), "clone", "--depth", "1", "--recurse-submodules", "--shallow-submodules")
	if ref != "" {
		args = append(args, "--branch", ref)
	}
	args = append(args, "--", repo, dst)
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	out, err := cmd.CombinedOutput()
	if err != nil && ref != "" && looksLikeCommit(ref) {
		// --branch takes branches and tags; fetch a commit by its hash instead.
		_ = os.RemoveAll(dst)
		return m.cloneCommit(ctx, base, repo, ref, dst)
	}
	if err != nil {
		return fmt.Errorf("git clone %s: %s", repo, scrub(string(out), m.cfg.GitToken))
	}
	return nil
}

func looksLikeCommit(ref string) bool {
	if len(ref) < 7 || len(ref) > 40 {
		return false
	}
	for _, c := range ref {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func (m *Manager) cloneCommit(ctx context.Context, base []string, repo, ref, dst string) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	steps := [][]string{
		{"init", "-q", dst},
		{"-C", dst, "remote", "add", "origin", repo},
		{"-C", dst, "fetch", "--depth", "1", "origin", ref},
		{"-C", dst, "checkout", "-q", "FETCH_HEAD"},
	}
	for _, s := range steps {
		cmd := exec.CommandContext(ctx, "git", append(append([]string{}, base...), s...)...)
		cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git %s: %s", s[len(s)-2], scrub(string(out), m.cfg.GitToken))
		}
	}
	return nil
}

func scrub(s, secret string) string {
	s = strings.TrimSpace(s)
	if secret != "" {
		s = strings.ReplaceAll(s, secret, "***")
	}
	if len(s) > 600 {
		s = s[len(s)-600:]
	}
	return s
}

// tarDir writes dir as a tar stream under prefix, leaving out .git and
// Godot's import cache (the run imports again for its own Godot version).
func tarDir(dir, prefix string, w io.Writer) error {
	tw := tar.NewWriter(w)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if rel == "." {
			return tw.WriteHeader(&tar.Header{Name: prefix + "/", Mode: 0o755, Typeflag: tar.TypeDir, Uid: 1000, Gid: 1000, ModTime: time.Now()})
		}
		base := d.Name()
		if d.IsDir() && (base == ".git" || base == ".godot" || base == ".mcp") {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		name := prefix + "/" + filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			return tw.WriteHeader(&tar.Header{Name: name + "/", Mode: 0o755, Typeflag: tar.TypeDir, Uid: 1000, Gid: 1000, ModTime: info.ModTime()})
		case info.Mode()&fs.ModeSymlink != 0:
			return nil // links could point outside the project
		case info.Mode().IsRegular():
			mode := int64(0o644)
			if info.Mode()&0o111 != 0 {
				mode = 0o755 // builds need their programs runnable
			}
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: mode, Size: info.Size(), Uid: 1000, Gid: 1000, ModTime: info.ModTime()}); err != nil {
				return err
			}
			f, err := os.Open(p)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = io.Copy(tw, f)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return tw.Close()
}

func (m *Manager) getJSON(ctx context.Context, u string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	m.host.Auth(req.Header)
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", u, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// watch copies logs and samples from the runner into the store, and ends
// the run when it is too old, idle too long, or its container stopped.
func (m *Manager) watch(ctx context.Context, id string, l *live) {
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tk.C:
		}
		r, err := m.db.GetRun(id)
		if err != nil {
			return
		}
		m.pull(ctx, r, l)
		now := time.Now()
		if now.Unix()%2 == 0 && r.Container != "" && r.Status == "running" {
			m.sample(ctx, r, l)
			m.checkEscalate(ctx, r, l)
		}
		switch {
		case m.cfg.MaxLife > 0 && now.Sub(r.Started) > m.cfg.MaxLife:
			go m.Stop(id, fmt.Sprintf("ended after the %s limit (BMO_MAX_LIFE)", m.cfg.MaxLife))
			return
		case m.cfg.IdleLife > 0 && r.Status == "running" && now.Sub(r.LastUsed) > m.cfg.IdleLife:
			go m.Stop(id, fmt.Sprintf("ended after %s with no tool calls (BMO_IDLE_LIFE)", m.cfg.IdleLife))
			return
		}
		if now.Unix()%5 == 0 && r.Container != "" {
			if alive, why := m.host.Alive(ctx, r.Container); !alive {
				go m.Stop(id, why)
				return
			}
		}
	}
}

func (m *Manager) pull(ctx context.Context, r store.Run, l *live) {
	l.pullMu.Lock()
	defer l.pullMu.Unlock()
	// Read the run again: it may have moved to a GPU meanwhile.
	if x, err := m.db.GetRun(r.ID); err == nil {
		r = x
	}
	m.pullLocked(ctx, r, l)
}

// pullLocked is pull with l.pullMu held.
func (m *Manager) pullLocked(ctx context.Context, r store.Run, l *live) {
	if r.RunnerURL == "" {
		return
	}
	var lg struct {
		Lines []struct {
			At   int64  `json:"at"`
			Src  string `json:"src"`
			Text string `json:"text"`
		} `json:"lines"`
		Next int64 `json:"next"`
	}
	if err := m.getJSON(ctx, fmt.Sprintf("%s/logs?after=%d", r.RunnerURL, l.logNext), &lg); err == nil {
		lines := make([]store.LogLine, 0, len(lg.Lines))
		renderer := ""
		for _, x := range lg.Lines {
			if strings.HasPrefix(x.Text, "MCP_ACTION_BOUNDARY") || strings.HasPrefix(x.Text, "MCP_COMPILE_") {
				continue
			}
			text := ansi.ReplaceAllString(x.Text, "")
			if x.Src == "godot" {
				if rn, ok := parseRenderer(text); ok {
					renderer = rn
				}
			}
			lines = append(lines, store.LogLine{At: time.UnixMilli(x.At), Src: x.Src, Text: text})
		}
		if renderer != "" && renderer != r.Renderer {
			m.update(r.ID, func(x *store.Run) { x.Renderer = renderer })
			if isCompat(renderer) && r.GPU == "" && r.GPUMode == "" {
				lines = append(lines, store.LogLine{At: time.Now(), Src: "bmo", Level: "info", Text: compatHint})
			}
		}
		if m.db.AddLogs(r.ID, lines) == nil {
			l.logNext = lg.Next
			m.gameLines(r.ID, l, lines)
		}
		m.goalCheck(r.ID, l, time.Now())
	}
	var pf struct {
		Samples []store.Sample `json:"samples"`
		Next    int64          `json:"next"`
	}
	if err := m.getJSON(ctx, fmt.Sprintf("%s/perf?after=%d", r.RunnerURL, l.perfNxt), &pf); err == nil {
		for i := range pf.Samples {
			pf.Samples[i].Launch += l.launchBase
			l.maxLaunch = max(l.maxLaunch, pf.Samples[i].Launch)
		}
		if m.db.AddSamples(r.ID, pf.Samples) == nil {
			l.perfNxt = pf.Next
			l.addFPS(time.Now(), pf.Samples, m.cfg.GPURule.Window)
		}
	}
}

// sample reads the run container's CPU and memory once.
func (m *Manager) sample(ctx context.Context, r store.Run, l *live) {
	cores, mem, ok := m.host.Usage(ctx, r.Container)
	if !ok {
		return
	}
	_ = m.db.AddUsage(r.ID, store.Usage{At: time.Now().UnixMilli(), Cores: cores, MemMB: mem})
	now := time.Now()
	l.mu.Lock()
	l.cores = append(trim(l.cores, now, 2*m.cfg.GPURule.Window), reading{now, cores})
	l.mu.Unlock()
}

// addFPS keeps the frame rates B.M.O got just now, and when the game started.
func (l *live) addFPS(now time.Time, samples []store.Sample, window time.Duration) {
	if len(samples) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	prev := l.lastLaunch
	for _, s := range samples {
		// A new launch, or the first frames after a quiet spell: the game
		// (re)started, so the settle time starts again.
		if l.gameSince.IsZero() || s.Launch != prev || now.Sub(l.lastFPS) > 5*time.Second {
			l.gameSince = now
		}
		prev = s.Launch
		l.lastFPS = now
		l.fps = append(l.fps, reading{now, s.FPS})
	}
	l.lastLaunch = prev
	l.fps = trim(l.fps, now, 2*window)
}

// ansi matches terminal colour codes, which Godot's import prints.
var ansi = regexp.MustCompile(`\x1b\[[0-9;?]*[a-zA-Z]`)

// Stop ends a run: last logs are copied, the container is removed.
func (m *Manager) Stop(id, reason string) (store.Run, error) {
	m.mu.Lock()
	l := m.active[id]
	m.mu.Unlock()
	r, err := m.db.GetRun(id)
	if err != nil {
		return r, fmt.Errorf("no run %s", id)
	}
	if l == nil {
		return r, nil
	}
	r = m.update(id, func(x *store.Run) { x.Status = "stopping" })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	m.pull(ctx, r, l)
	return m.finish(id, reason), nil
}

func (m *Manager) finish(id, reason string) store.Run {
	m.mu.Lock()
	l := m.active[id]
	delete(m.active, id)
	m.mu.Unlock()
	if l != nil {
		l.cancel()
		m.saveChallenges(id, l)
		m.challengeNotes(id, "game")
	}
	r, _ := m.db.GetRun(id)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if r.Container != "" {
		m.host.Remove(ctx, r.Container)
	}
	removeSrc(m, id)
	r = m.update(id, func(x *store.Run) {
		if x.Status != "failed" {
			x.Status = "done"
		}
		if reason != "" && x.Error == "" {
			x.Phase = reason
		}
		x.Ended = time.Now()
	})
	m.prune()
	return r
}

// prune deletes screenshot folders of old finished runs beyond Keep.
func (m *Manager) prune() {
	if m.cfg.Keep <= 0 {
		return
	}
	runs, err := m.db.ListRuns(m.cfg.Keep + 200)
	if err != nil || len(runs) <= m.cfg.Keep {
		return
	}
	for _, r := range runs[m.cfg.Keep:] {
		if !r.Active() {
			_ = os.RemoveAll(m.runDir(r.ID))
		}
	}
}

// ActiveIDs lists runs with a container.
func (m *Manager) ActiveIDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.active))
	for id := range m.active {
		out = append(out, id)
	}
	return out
}

// WaitReady waits until a run can take tool calls, or fails.
func (m *Manager) WaitReady(ctx context.Context, id string, max time.Duration) (store.Run, error) {
	end := time.Now().Add(max)
	for {
		r, err := m.db.GetRun(id)
		if err != nil {
			return r, fmt.Errorf("no run %s", id)
		}
		switch r.Status {
		case "running":
			return r, nil
		case "failed":
			return r, fmt.Errorf("run %s failed: %s", id, r.Error)
		case "done", "stopping":
			return r, fmt.Errorf("run %s has ended; start a new one", id)
		}
		if time.Now().After(end) {
			return r, nil
		}
		select {
		case <-ctx.Done():
			return r, ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// Call passes one tool call to a run and records it as a step.
func (m *Manager) Call(ctx context.Context, id, tool string, args json.RawMessage, by string) (json.RawMessage, error) {
	r, err := m.WaitReady(ctx, id, 45*time.Second)
	if err != nil {
		return nil, err
	}
	if r.Status != "running" {
		return nil, fmt.Errorf("run %s is still starting (%s); try again shortly", id, r.Phase)
	}
	m.mu.Lock()
	l := m.active[id]
	m.mu.Unlock()
	if l == nil {
		return nil, fmt.Errorf("run %s has ended", id)
	}
	return m.callRunner(ctx, id, l, by, tool, args)
}

// callRunner sends one tool call to the run's runner and records it.
func (m *Manager) callRunner(ctx context.Context, id string, l *live, by, tool string, args json.RawMessage) (json.RawMessage, error) {
	body, _ := json.Marshal(map[string]any{"name": tool, "arguments": args})
	started := time.Now()
	l.calls.Lock()
	// The runner's address is read under the lock: a move to a GPU swaps it.
	r, err := m.db.GetRun(id)
	if err != nil {
		l.calls.Unlock()
		return nil, fmt.Errorf("no run %s", id)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.RunnerURL+"/call", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	m.host.Auth(req.Header)
	resp, err := m.client.Do(req)
	if err != nil {
		l.calls.Unlock()
		m.record(r.ID, by, tool, args, nil, time.Since(started), err)
		return nil, fmt.Errorf("run %s did not answer: %w", id, err)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	resp.Body.Close()
	l.calls.Unlock()
	if err != nil {
		return nil, err
	}
	ok := m.record(r.ID, by, tool, args, raw, time.Since(started), nil)
	l.trackGame(tool, args, ok)
	return raw, nil
}

func (m *Manager) record(id, by, tool string, args, raw json.RawMessage, took time.Duration, callErr error) bool {
	st := store.Step{RunID: id, At: time.Now(), By: by, Tool: tool, Args: clip(string(args), 2000), MS: took.Milliseconds()}
	if callErr != nil {
		st.Summary = callErr.Error()
	} else {
		var res mcp.CallResult
		_ = json.Unmarshal(raw, &res)
		st.OK = !res.IsError
		for _, c := range res.Content {
			switch c.Type {
			case "text":
				if st.Summary == "" {
					st.Summary = clip(c.Text, 1500)
				}
			case "image":
				if st.Shot == 0 && strings.HasPrefix(c.MimeType, "image/png") {
					if n := m.saveShot(id, c.Data); n > 0 {
						st.Shot = n
					}
				}
			}
		}
	}
	if _, err := m.db.AddStep(st); err != nil {
		log.Printf("record step: %v", err)
	}
	return st.OK
}

func (m *Manager) saveShot(id, b64 string) int {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return 0
	}
	dir := filepath.Join(m.runDir(id), "shots")
	_ = os.MkdirAll(dir, 0o755)
	entries, _ := os.ReadDir(dir)
	n := len(entries) + 1
	if os.WriteFile(filepath.Join(dir, fmt.Sprintf("%d.png", n)), b, 0o644) != nil {
		return 0
	}
	return n
}

// SnapShot takes a screenshot of a live, running game for a note and
// returns its number, or 0 when there is no game to take one of.
func (m *Manager) SnapShot(ctx context.Context, id, by string) int {
	r, err := m.db.GetRun(id)
	if err != nil || r.Status != "running" {
		return 0
	}
	raw, err := m.Call(ctx, id, "take_screenshot", json.RawMessage(`{"responseMode":"preview"}`), by)
	if err != nil {
		return 0
	}
	if _, isErr, _ := readResult(raw); isErr {
		return 0
	}
	r, _ = m.db.GetRun(id)
	return r.Shots
}

// ShotPath is where a run's screenshot n is kept.
func (m *Manager) ShotPath(id string, n int) string {
	return filepath.Join(m.runDir(id), "shots", fmt.Sprintf("%d.png", n))
}

// VNCTarget is a running run's noVNC address, for the dashboard proxy.
func (m *Manager) VNCTarget(id string) (string, bool) {
	r, err := m.db.GetRun(id)
	if err != nil || !r.Active() || r.VNCURL == "" {
		return "", false
	}
	return r.VNCURL, true
}

// AuthRun adds what a request to a run's runner or live view needs (the
// Workshop key, when runs are on Workshop).
func (m *Manager) AuthRun(h http.Header) { m.host.Auth(h) }

// RunsOn is "workshop" or "docker".
func (m *Manager) RunsOn() string { return m.host.Name() }

// Touch marks a run as used, which keeps the idle timer from ending it.
func (m *Manager) Touch(id string) {
	m.update(id, func(x *store.Run) { x.LastUsed = time.Now() })
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// dotnetMark is added to a run's Godot label when the game uses C#; the
// hosts then start the .NET runner image.
const dotnetMark = ".NET"

// imageFor is the runner image for a run.
func (c Config) imageFor(r store.Run) string {
	if strings.HasSuffix(r.Godot, dotnetMark) && c.RunnerImageDotnet != "" {
		return c.RunnerImageDotnet
	}
	return c.RunnerImage
}
