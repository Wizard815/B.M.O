package lab

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/wizard815/bmo/internal/docker"
	"github.com/wizard815/bmo/internal/store"
)

// Host is where run containers live: Workshop (the house's place for
// throwaway containers) or, standalone, B.M.O's own rootless Docker.
type Host interface {
	// Name is "workshop" or "docker", for the dashboard and logs.
	Name() string
	// Place starts a run's container (see PlaceRequest).
	Place(ctx context.Context, p PlaceRequest) (Placed, error)
	// Alive says whether the container is still up, and why not.
	Alive(ctx context.Context, handle string) (bool, string)
	// Usage is the container's CPU cores and memory right now.
	Usage(ctx context.Context, handle string) (cores, memMB float64, ok bool)
	// Remove ends the container.
	Remove(ctx context.Context, handle string)
	// Sweep removes containers left over from before B.M.O restarted.
	Sweep(ctx context.Context)
	// Auth adds what requests to a run's runner and live view need.
	Auth(h http.Header)
}

// PlaceRequest is one container to start for a run.
type PlaceRequest struct {
	Run store.Run
	Src string // the project; "" = the demo game
	Env []string
	// GPU: on Workshop "" (CPU), "auto" or a choice ("mi50", "codebox/mi50");
	// standalone "" or "nvidia". Order goes with "auto".
	GPU     string
	Order   []string
	CPUNode string
	// Made gets the handle as soon as there is one, so a run that fails
	// half-way is still cleaned up; Phase reports progress.
	Made, Phase func(string)
	// Chosen, if set, sees what Workshop picked before the project is
	// copied in; an error stops there (the handle is already Made).
	Chosen func(Placed) error
}

// Placed is how to reach a started run, and where it landed.
type Placed struct {
	Handle    string // container id (Docker) or Workshop run id
	RunnerURL string
	VNCURL    string
	GPU       string // GPU kind it got; "" = CPU
	GPUReason string // Workshop's reason for the choice
	Node      string // machine it runs on; "" = the default
}

// dockerHost runs containers on B.M.O's own Docker (standalone mode).
type dockerHost struct {
	cfg Config
	dk  Docker

	mu   sync.Mutex
	prev map[string]docker.Usage
}

func newDockerHost(cfg Config, dk Docker) *dockerHost {
	return &dockerHost{cfg: cfg, dk: dk, prev: map[string]docker.Usage{}}
}

func (h *dockerHost) Name() string     { return "docker" }
func (h *dockerHost) Auth(http.Header) {}

func (h *dockerHost) Place(ctx context.Context, pr PlaceRequest) (Placed, error) {
	r, src, made, phase := pr.Run, pr.Src, pr.Made, pr.Phase
	env := append(append([]string{}, pr.Env...), requestEnv(pr.GPU, nil)...)
	spec := docker.Spec{
		Name: "bmo-run-" + r.ID, Image: h.cfg.RunnerImage, Env: env,
		Labels: map[string]string{"bmo.run": r.ID}, Ports: []string{"7070/tcp", "6080/tcp"},
		BindIP: h.cfg.BindIP, MemoryMB: r.MemoryMB, CPUs: r.CPUs, PidsMax: 2048, GPU: pr.GPU, Network: h.cfg.Network,
		// Runs give way: lower CPU weight than other containers, and the
		// kernel's OOM killer picks a run before anything else.
		CPUShares: 256, OOMScoreAdj: 500,
	}
	id, err := h.dk.Create(ctx, spec)
	if err != nil {
		return Placed{}, fmt.Errorf("create run container from %s: %w", h.cfg.RunnerImage, err)
	}
	made(id)
	if src != "" {
		phase("copying")
		var buf bytes.Buffer
		if err := tarDir(src, "project", &buf); err != nil {
			return Placed{}, err
		}
		if err := h.dk.PutArchive(ctx, id, "/work", &buf); err != nil {
			return Placed{}, fmt.Errorf("copy project into run: %w", err)
		}
	}
	if err := h.dk.Start(ctx, id); err != nil {
		return Placed{}, fmt.Errorf("start run container: %w", err)
	}
	st, err := h.dk.Inspect(ctx, id)
	if err != nil || st.Ports["7070/tcp"] == "" {
		return Placed{}, fmt.Errorf("run container has no runner port: %v", err)
	}
	p := Placed{Handle: id, RunnerURL: "http://" + h.cfg.RunHost + ":" + st.Ports["7070/tcp"], GPU: pr.GPU}
	if v := st.Ports["6080/tcp"]; v != "" {
		p.VNCURL = "http://" + h.cfg.RunHost + ":" + v
	}
	return p, nil
}

func (h *dockerHost) Alive(ctx context.Context, id string) (bool, string) {
	st, err := h.dk.Inspect(ctx, id)
	if err != nil {
		return true, "" // can't tell; the next look may
	}
	if !st.Running {
		return false, fmt.Sprintf("the run container exited (code %d)", st.ExitCode)
	}
	return true, ""
}

func (h *dockerHost) Usage(ctx context.Context, id string) (float64, float64, bool) {
	u, err := h.dk.Stats(ctx, id)
	if err != nil {
		return 0, 0, false
	}
	h.mu.Lock()
	prev := h.prev[id]
	h.prev[id] = u
	h.mu.Unlock()
	if prev.SystemCPU == 0 {
		return 0, 0, false // the first reading only sets the baseline
	}
	return docker.CoresUsed(prev, u), float64(u.MemBytes) / (1 << 20), true
}

func (h *dockerHost) Remove(ctx context.Context, id string) {
	_ = h.dk.Stop(ctx, id, 3*time.Second)
	_ = h.dk.Remove(ctx, id)
	h.mu.Lock()
	delete(h.prev, id)
	h.mu.Unlock()
}

func (h *dockerHost) Sweep(ctx context.Context) {
	// Any run container still around belongs to a run that can no longer
	// report back, so it goes.
	if ids, err := h.dk.ListByLabel(ctx, "bmo.run", ""); err == nil {
		for _, id := range ids {
			_ = h.dk.Remove(ctx, id)
		}
	}
}
