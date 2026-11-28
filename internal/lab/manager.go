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
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/bmo/internal/docker"
	"github.com/wizard815/bmo/internal/governor"
	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/store"
)

// Config is B.M.O's settings, read from BMO_* environment variables.
type Config struct {
	Addr        string
	DataDir     string
	PublicURL   string
	Token       string // full access: MCP, API, dashboard
	ReadToken   string // read-only API access, for Overseer
	Open        bool   // no token at all (demo only)
	DockerHost  string
	RunHost     string // host name the Lab uses to reach a run's published ports
	BindIP      string
	Network     string
	RunnerImage string
	GodotLabel  string
	MaxRuns     int
	MaxLife     time.Duration
	IdleLife    time.Duration
	MemoryMB    int64
	CPUs        float64
	GPU         bool     // allow GPU runs (BMO_GPU set)
	GPUKind     string   // "nvidia" or "amd"; empty with GPU means "nvidia"
	GPUName     string   // shown to people, e.g. "AMD MI50 #2"
	GPUDevices  []string // device paths passed into AMD GPU runs
	GPUStatusID string   // the card's id in the gpu-status JSON ("nvidia", "amd1")
	// AutoGPU moves a CPU run that stays maxed out at the resource cap for
	// AutoGPUAfter to the GPU, back at the base CPUs and memory.
	AutoGPU      bool
	AutoGPUAfter time.Duration
	// Governor gives runs CPU and memory limits that follow the load
	// (bmo-governor in bmo-docker). Nil = no limits can be changed.
	Governor *governor.Client
	// Overdrive is the compute skill's profile (bmo_compute).
	Overdrive governor.Profile
	// GPUStatusURL is a gpu-status endpoint (JSON, see docs/gpu.md). When set,
	// a GPU run only starts while it reports the NVIDIA card as not busy, so
	// runs don't fight Plex, Immich or Forgejo's gpu runner for the P4.
	GPUStatusURL string
	RepoHosts    []string // allowed git hosts; empty = any https host
	GitToken     string
	GitHosts     []string // hosts GitToken is sent to
	Keep         int      // finished runs kept on disk with screenshots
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
}

// StartRequest says what to test.
type StartRequest struct {
	Repo  string `json:"repo"`
	Ref   string `json:"ref"`
	Path  string `json:"path"`
	Label string `json:"label"`
	GPU   string `json:"gpu"`
	By    string `json:"by"`
}

// Manager owns the runs.
type Manager struct {
	cfg    Config
	db     *store.Store
	dk     Docker
	client *http.Client

	mu     sync.Mutex
	active map[string]*live
	tools  []mcp.Tool
}

type live struct {
	cancel context.CancelFunc
	gpu    bool
	moves  chan moveReq // container swaps, done by the watch goroutine

	mu        sync.Mutex // guards the fields below
	autoGPU   bool
	overdrive bool
	box       governor.Box
	boxOK     bool
	lastEvent string
	noteAt    map[string]time.Time
	calls     sync.Mutex
	logNext   int64
	perfNxt   int64
}

// NewManager makes a manager and clears runs left from a previous start.
func NewManager(cfg Config, db *store.Store, dk Docker) *Manager {
	m := &Manager{cfg: cfg, db: db, dk: dk, active: map[string]*live{}, client: &http.Client{Timeout: 150 * time.Second}}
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
	// Any run container still around belongs to a run that can no longer
	// report back, so it goes.
	if ids, err := m.dk.ListByLabel(ctx, "bmo.run", ""); err == nil {
		for _, id := range ids {
			_ = m.dk.Remove(ctx, id)
		}
	}
	runs, _ := m.db.ListRuns(1000)
	for _, r := range runs {
		if !r.Active() {
			continue
		}
		if r.Container != "" {
			_ = m.dk.Remove(ctx, r.Container)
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
	kind := m.gpuKind()
	auto := m.cfg.AutoGPU && m.cfg.GPU
	switch req.GPU {
	case "":
	case "cpu":
		auto, req.GPU = false, ""
	case "gpu", "nvidia", "amd":
		if !m.cfg.GPU {
			return store.Run{}, fmt.Errorf("GPU runs are off; set BMO_GPU (amd or nvidia) once the sidecar has a GPU, see docs/gpu.md")
		}
		if req.GPU != "gpu" && req.GPU != kind {
			return store.Run{}, fmt.Errorf("this lab's GPU is %s (%s); ask for gpu: \"gpu\"", kind, m.gpuName())
		}
		req.GPU = kind
	default:
		return store.Run{}, fmt.Errorf("gpu must be empty (CPU first, GPU if it maxes out), \"cpu\" (CPU only) or \"gpu\"")
	}
	if strings.Contains(req.Ref, "..") || strings.HasPrefix(req.Ref, "-") {
		return store.Run{}, fmt.Errorf("ref %q is not a branch, tag or commit name", req.Ref)
	}
	if req.GPU != "" {
		if err := m.gpuFree(); err != nil {
			return store.Run{}, err
		}
	}
	m.mu.Lock()
	n := len(m.active)
	if n >= m.cfg.MaxRuns {
		m.mu.Unlock()
		return store.Run{}, fmt.Errorf("all %d run slots are busy; stop a run (bmo_stop_run) or wait for one to finish", m.cfg.MaxRuns)
	}
	if req.GPU != "" {
		for _, a := range m.active {
			if a.gpu {
				m.mu.Unlock()
				return store.Run{}, fmt.Errorf("a GPU run is already live and the %s runs one at a time; stop it or start this run on the CPU (gpu: \"cpu\")", m.gpuName())
			}
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := store.Run{
		ID: newID(), Label: req.Label, Repo: req.Repo, Ref: req.Ref, Path: req.Path, By: req.By, GPU: req.GPU,
		Godot: m.cfg.GodotLabel, Status: "queued", Created: time.Now(), LastUsed: time.Now(),
	}
	if r.Label == "" {
		r.Label = labelFor(req)
	}
	l := &live{cancel: cancel, gpu: req.GPU != "", autoGPU: auto, moves: make(chan moveReq, 1), noteAt: map[string]time.Time{}}
	m.active[r.ID] = l
	m.mu.Unlock()
	if err := m.db.PutRun(r); err != nil {
		m.drop(r.ID)
		return store.Run{}, err
	}
	go m.launch(ctx, r, l)
	return r, nil
}

// gpuFree asks the gpu-status service whether the NVIDIA card is free. With
// no BMO_GPU_STATUS_URL it allows the run (the one-GPU-run limit still
// holds). If the service can't be read, the run is refused: better no GPU
// run than one that collides with a transcode or a CI job.
func (m *Manager) gpuFree() error {
	if m.cfg.GPUStatusURL == "" {
		return nil
	}
	c := &http.Client{Timeout: 5 * time.Second}
	resp, err := c.Get(m.cfg.GPUStatusURL)
	if err != nil {
		return fmt.Errorf("can't read GPU usage from BMO_GPU_STATUS_URL (%s): %v; start the run on the CPU instead", m.cfg.GPUStatusURL, err)
	}
	defer resp.Body.Close()
	var st struct {
		Gpus []struct {
			ID      string `json:"id"`
			Name    string `json:"name"`
			Util    int    `json:"util"`
			VramMiB int    `json:"vram_mib"`
			Busy    bool   `json:"busy"`
		} `json:"gpus"`
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GPU usage service answered %s; start the run on the CPU instead", resp.Status)
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&st); err != nil {
		return fmt.Errorf("GPU usage service sent something unreadable: %v", err)
	}
	want := m.gpuStatusID()
	for _, g := range st.Gpus {
		if g.ID != want {
			continue
		}
		if g.Busy {
			return fmt.Errorf("the %s is busy right now (%d%% load, %d MiB of memory in use by Plex, Immich, a CI job or another app); try again later or start the run on the CPU", g.Name, g.Util, g.VramMiB)
		}
		return nil
	}
	return fmt.Errorf("GPU usage service doesn't list %q (BMO_GPU_STATUS_ID); start the run on the CPU instead", want)
}

func labelFor(req StartRequest) string {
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
		log.Printf("run %s failed: %v", r.ID, err)
		m.update(r.ID, func(x *store.Run) { x.Status, x.Error = "failed", err.Error() })
		m.finish(r.ID, "")
	}
	m.update(r.ID, func(x *store.Run) { x.Status, x.Phase, x.Started = "starting", "creating", time.Now() })
	_ = os.MkdirAll(filepath.Join(m.runDir(r.ID), "shots"), 0o755)

	if r.Repo != "" {
		m.update(r.ID, func(x *store.Run) { x.Phase = "cloning" })
		if err := m.clone(ctx, r.Repo, r.Ref, m.srcDir(r.ID)); err != nil {
			fail(err)
			return
		}
	}
	if err := m.boot(ctx, r.ID, r.GPU); err != nil {
		fail(err)
		return
	}
	go m.watch(ctx, r.ID, l)
	if err := m.waitHealthy(ctx, r.ID); err != nil && ctx.Err() == nil {
		fail(err)
	}
}

// srcDir holds the run's clone until the run ends, so a move to the GPU can
// copy the same project into the new container.
func (m *Manager) srcDir(id string) string { return filepath.Join(m.runDir(id), "src") }

// boot creates, fills and starts a run container (on the GPU when gpu is
// "nvidia" or "amd") and records its addresses.
func (m *Manager) boot(ctx context.Context, id, gpu string) error {
	r, _ := m.db.GetRun(id)
	env := []string{"BMO_RUN=" + id}
	if r.Path != "" {
		env = append(env, "BMO_PROJECT_SUBDIR="+r.Path)
	}
	spec := docker.Spec{
		Name: "bmo-run-" + id, Image: m.cfg.RunnerImage, Env: env,
		Labels: map[string]string{"bmo.run": id}, Ports: []string{"7070/tcp", "6080/tcp"},
		BindIP: m.cfg.BindIP, MemoryMB: m.cfg.MemoryMB, CPUs: m.cfg.CPUs, PidsMax: 2048, Network: m.cfg.Network,
	}
	switch gpu {
	case "nvidia":
		spec.GPU = "nvidia"
	case "amd":
		spec.Devices = m.cfg.GPUDevices
		// Xvfb has no DRI3, so Vulkan presents through Mesa's CPU copy path;
		// the rendering itself happens on the card.
		spec.Env = append(spec.Env, "MESA_VK_WSI_DEBUG=sw")
	}
	m.update(id, func(x *store.Run) { x.Phase = "creating" })
	cid, err := m.dk.Create(ctx, spec)
	if err != nil {
		return fmt.Errorf("create run container from %s: %w", m.cfg.RunnerImage, err)
	}
	m.update(id, func(x *store.Run) { x.Container = cid })
	if r.Repo != "" {
		m.update(id, func(x *store.Run) { x.Phase = "copying" })
		var buf bytes.Buffer
		if err := tarDir(m.srcDir(id), "project", &buf); err != nil {
			return err
		}
		if err := m.dk.PutArchive(ctx, cid, "/work", &buf); err != nil {
			return fmt.Errorf("copy project into run: %w", err)
		}
	}
	if err := m.dk.Start(ctx, cid); err != nil {
		return fmt.Errorf("start run container: %w", err)
	}
	st, err := m.dk.Inspect(ctx, cid)
	if err != nil || st.Ports["7070/tcp"] == "" {
		return fmt.Errorf("run container has no runner port: %v", err)
	}
	m.update(id, func(x *store.Run) {
		x.RunnerURL = "http://" + m.cfg.RunHost + ":" + st.Ports["7070/tcp"]
		if p := st.Ports["6080/tcp"]; p != "" {
			x.VNCURL = "http://" + m.cfg.RunHost + ":" + p
		}
		x.Phase = "booting"
	})
	return nil
}

// waitHealthy waits until the run's runner is ready, then marks it running.
func (m *Manager) waitHealthy(ctx context.Context, id string) error {
	deadline := time.Now().Add(15 * time.Minute)
	for time.Now().Before(deadline) {
		r, _ := m.db.GetRun(id)
		var h struct {
			State string `json:"state"`
			Error string `json:"error"`
			Tools int    `json:"tools"`
		}
		if r.RunnerURL != "" {
			if err := m.getJSON(ctx, r.RunnerURL+"/health", &h); err == nil {
				switch h.State {
				case "ready":
					m.update(id, func(x *store.Run) { x.Status, x.Phase = "running", "ready" })
					m.refreshTools(ctx, r.RunnerURL)
					return nil
				case "failed":
					return errors.New(h.Error)
				default:
					m.update(id, func(x *store.Run) { x.Phase = h.State })
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("the runner was not ready after 15 minutes")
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

func (m *Manager) clone(ctx context.Context, repo, ref, dst string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	base := []string{"-c", "credential.helper=", "-c", "core.askPass=true"}
	if u, err := url.Parse(repo); err == nil && m.cfg.GitToken != "" && (contains(m.cfg.GitHosts, u.Hostname()) || contains(m.cfg.GitHosts, u.Host)) {
		basic := base64.StdEncoding.EncodeToString([]byte("bmo:" + m.cfg.GitToken))
		base = append(base, "-c", "http.extraHeader=Authorization: Basic "+basic)
	}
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
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: info.Size(), Uid: 1000, Gid: 1000, ModTime: info.ModTime()}); err != nil {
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
		case req := <-l.moves:
			req.done <- m.moveToGPU(ctx, id, l, req.why)
			continue
		case <-tk.C:
		}
		r, err := m.db.GetRun(id)
		if err != nil {
			return
		}
		m.pull(ctx, r, l)
		if time.Now().Unix()%2 == 0 {
			m.governRun(ctx, r, l)
		}
		now := time.Now()
		switch {
		case m.cfg.MaxLife > 0 && now.Sub(r.Started) > m.cfg.MaxLife:
			go m.Stop(id, fmt.Sprintf("ended after the %s limit (BMO_MAX_LIFE)", m.cfg.MaxLife))
			return
		case m.cfg.IdleLife > 0 && r.Status == "running" && now.Sub(r.LastUsed) > m.cfg.IdleLife:
			go m.Stop(id, fmt.Sprintf("ended after %s with no tool calls (BMO_IDLE_LIFE)", m.cfg.IdleLife))
			return
		}
		if now.Unix()%5 == 0 && r.Container != "" {
			if st, err := m.dk.Inspect(ctx, r.Container); err == nil && !st.Running {
				go m.Stop(id, fmt.Sprintf("the run container exited (code %d)", st.ExitCode))
				return
			}
		}
	}
}

func (m *Manager) pull(ctx context.Context, r store.Run, l *live) {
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
		for _, x := range lg.Lines {
			if strings.HasPrefix(x.Text, "MCP_ACTION_BOUNDARY") || strings.HasPrefix(x.Text, "MCP_COMPILE_") {
				continue
			}
			lines = append(lines, store.LogLine{At: time.UnixMilli(x.At), Src: x.Src, Text: ansi.ReplaceAllString(x.Text, "")})
		}
		if m.db.AddLogs(r.ID, lines) == nil {
			l.logNext = lg.Next
		}
	}
	var pf struct {
		Samples []store.Sample `json:"samples"`
		Next    int64          `json:"next"`
	}
	if err := m.getJSON(ctx, fmt.Sprintf("%s/perf?after=%d", r.RunnerURL, l.perfNxt), &pf); err == nil {
		if m.db.AddSamples(r.ID, pf.Samples) == nil {
			l.perfNxt = pf.Next
		}
	}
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
	}
	r, _ := m.db.GetRun(id)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if r.Container != "" {
		_ = m.dk.Stop(ctx, r.Container, 3*time.Second)
		_ = m.dk.Remove(ctx, r.Container)
	}
	_ = os.RemoveAll(m.srcDir(id))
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
	body, _ := json.Marshal(map[string]any{"name": tool, "arguments": args})
	started := time.Now()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, r.RunnerURL+"/call", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	l.calls.Lock()
	resp, err := m.client.Do(req)
	l.calls.Unlock()
	if err != nil {
		m.record(r.ID, by, tool, args, nil, time.Since(started), err)
		return nil, fmt.Errorf("run %s did not answer: %w", id, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if err != nil {
		return nil, err
	}
	m.record(r.ID, by, tool, args, raw, time.Since(started), nil)
	return raw, nil
}

func (m *Manager) record(id, by, tool string, args, raw json.RawMessage, took time.Duration, callErr error) {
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
