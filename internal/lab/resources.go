package lab

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/wizard815/bmo/internal/governor"
	"github.com/wizard815/bmo/internal/store"
)

// How a run's resources work (see docs/resources.md):
//
//  1. Every run starts like a typical player's PC: the governor's base
//     (6 cores, 16 GB by default), on the CPU.
//  2. While it is pegged, the governor grows it up to the hard cap (10 cores,
//     32 GB), and shrinks it again when it calms down.
//  3. A CPU run that stays maxed out at the cap moves to the GPU, back at the
//     base, and may grow to the cap again there.
//  4. The compute skill (bmo_compute) is overdrive for games that are too
//     heavy even then: more cores and memory than the cap, and the GPU.

// ComputeQuote is what BMO says when the compute skill goes into overdrive.
// BMO, Adventure Time, "Video Makers".
const ComputeQuote = "“This does compute!” —BMO"

type moveReq struct {
	why  string
	done chan error
}

func (m *Manager) gpuKind() string {
	if m.cfg.GPUKind != "" {
		return m.cfg.GPUKind
	}
	return "nvidia"
}

func (m *Manager) gpuName() string {
	if m.cfg.GPUName != "" {
		return m.cfg.GPUName
	}
	if m.gpuKind() == "amd" {
		return "AMD GPU"
	}
	return "Tesla P4"
}

func (m *Manager) gpuStatusID() string {
	if m.cfg.GPUStatusID != "" {
		return m.cfg.GPUStatusID
	}
	if m.gpuKind() == "amd" {
		return "amd1"
	}
	return "nvidia"
}

// Renderer is how a run draws, for people.
func (m *Manager) Renderer(gpu string) string {
	switch gpu {
	case "":
		return "CPU (software, frame rates are not real-world)"
	case "amd":
		return m.gpuName() + " (Vulkan on the GPU, frames copied to the virtual screen)"
	default:
		return m.gpuName() + " (GPU)"
	}
}

// where says where a run renders, mid-sentence.
func (m *Manager) where(gpu string) string {
	if gpu == "" {
		return "rendering on the CPU"
	}
	return "rendering on the " + m.gpuName()
}

// Resources is a run's current limits and use, as last read from the governor.
type Resources struct {
	CPUs      float64  `json:"cpus"`
	MaxCPUs   float64  `json:"max_cpus"`
	CPUUsed   float64  `json:"cpu_used"`
	MemGB     float64  `json:"mem_gb"`
	MaxMemGB  float64  `json:"max_mem_gb"`
	MemUsedGB float64  `json:"mem_used_gb"`
	State     string   `json:"state"` // ok, maxed
	Maxed     string   `json:"maxed,omitempty"`
	Profile   string   `json:"profile"` // normal, overdrive
	Overdrive bool     `json:"overdrive"`
	AutoGPU   bool     `json:"auto_gpu"`
	Events    []string `json:"events,omitempty"`
}

// Resources reports a live run's resources; ok is false when the run has
// ended or the governor hasn't seen its container yet.
func (m *Manager) Resources(id string) (Resources, bool) {
	m.mu.Lock()
	l := m.active[id]
	m.mu.Unlock()
	if l == nil {
		return Resources{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.boxOK {
		return Resources{Overdrive: l.overdrive, AutoGPU: l.autoGPU}, false
	}
	b := l.box
	return Resources{
		CPUs: b.CPUs, MaxCPUs: b.Profile.MaxCPUs, CPUUsed: round1(b.CPUAvg),
		MemGB: mbToGB(b.MemMB), MaxMemGB: mbToGB(b.Profile.MaxMemMB), MemUsedGB: mbToGB(b.MemUsedMB),
		State: b.State, Maxed: b.Maxed, Profile: b.Profile.Name, Overdrive: l.overdrive, AutoGPU: l.autoGPU, Events: b.Events,
	}, true
}

func mbToGB(mb int64) float64 { return round1(float64(mb) / 1024) }

// governRun reads the run's box, logs limit changes into the run's log, and
// moves a run that stays maxed out on the CPU to the GPU.
func (m *Manager) governRun(ctx context.Context, r store.Run, l *live) {
	if m.cfg.Governor == nil || r.Container == "" || r.Status != "running" {
		return
	}
	c, cancel := context.WithTimeout(ctx, 3*time.Second)
	b, err := m.cfg.Governor.Box(c, r.Container)
	cancel()
	if err != nil {
		return
	}
	l.mu.Lock()
	l.box, l.boxOK = b, true
	var fresh []string
	seen := l.lastEvent == ""
	for _, e := range b.Events {
		if seen {
			fresh = append(fresh, e)
		} else if e == l.lastEvent {
			seen = true
		}
	}
	if !seen { // our last event rolled off the list
		fresh = b.Events
	}
	if n := len(b.Events); n > 0 {
		l.lastEvent = b.Events[n-1]
	}
	auto, over := l.autoGPU, l.overdrive
	l.mu.Unlock()
	lines := make([]store.LogLine, 0, len(fresh))
	for _, e := range fresh {
		lines = append(lines, store.LogLine{At: time.Now(), Src: "bmo", Level: "info", Text: "resources: " + e})
	}
	_ = m.db.AddLogs(r.ID, lines)

	if b.State != "maxed" {
		return
	}
	switch {
	case r.GPU == "" && auto && b.MaxedFor >= m.cfg.AutoGPUAfter.Seconds():
		why := fmt.Sprintf("maxed out (%s) at the %g-core, %g GB cap on the CPU for %.0f s", b.Maxed, b.Profile.MaxCPUs, mbToGB(b.Profile.MaxMemMB), b.MaxedFor)
		if err := m.canGPU(r.ID); err != nil {
			m.noteOnce(r.ID, l, "nogpu", fmt.Sprintf("BMO: %s and would move to the %s, but %v", why, m.gpuName(), err))
			return
		}
		if err := m.moveToGPU(ctx, r.ID, l, why); err != nil {
			m.noteOnce(r.ID, l, "movefail", "BMO: moving to the GPU failed: "+err.Error())
		}
	case r.GPU != "" && !over && b.MaxedFor >= 30:
		m.noteOnce(r.ID, l, "gpumaxed", fmt.Sprintf("BMO: maxed out (%s) at the %g-core, %g GB cap even on the GPU. This game needs more than a typical player's PC; an agent can call bmo_compute for overdrive.", b.Maxed, b.Profile.MaxCPUs, mbToGB(b.Profile.MaxMemMB)))
	}
}

// noteOnce logs a warning line at most every 5 minutes per kind.
func (m *Manager) noteOnce(id string, l *live, kind, text string) {
	l.mu.Lock()
	if time.Since(l.noteAt[kind]) < 5*time.Minute {
		l.mu.Unlock()
		return
	}
	l.noteAt[kind] = time.Now()
	l.mu.Unlock()
	log.Printf("run %s: %s", id, text)
	_ = m.db.AddLogs(id, []store.LogLine{{At: time.Now(), Src: "bmo", Level: "warning", Text: text}})
}

// canGPU says whether run id may move to the GPU now.
func (m *Manager) canGPU(id string) error {
	if !m.cfg.GPU {
		return errors.New("GPU runs are off (BMO_GPU)")
	}
	m.mu.Lock()
	for other, a := range m.active {
		if other != id && a.gpu {
			m.mu.Unlock()
			return fmt.Errorf("run %s already has the GPU", other)
		}
	}
	m.mu.Unlock()
	return m.gpuFree()
}

// moveToGPU swaps the run's container for one on the GPU: same project, the
// governor's base limits again (or overdrive, if it is on). Only the watch
// goroutine calls it, so log and sample cursors are never read meanwhile.
func (m *Manager) moveToGPU(ctx context.Context, id string, l *live, why string) error {
	if err := m.canGPU(id); err != nil {
		return err
	}
	m.mu.Lock()
	l.gpu = true
	m.mu.Unlock()
	old, _ := m.db.GetRun(id)
	m.update(id, func(x *store.Run) {
		x.Status, x.Phase, x.Container, x.RunnerURL, x.VNCURL = "starting", "moving to the GPU", "", "", ""
	})
	sc, cancel := context.WithTimeout(ctx, 30*time.Second)
	if old.Container != "" {
		_ = m.dk.Stop(sc, old.Container, 3*time.Second)
		_ = m.dk.Remove(sc, old.Container)
	}
	cancel()
	l.logNext, l.perfNxt = 0, 0
	l.mu.Lock()
	l.boxOK, l.lastEvent = false, ""
	over := l.overdrive
	l.mu.Unlock()
	kind := m.gpuKind()
	m.update(id, func(x *store.Run) { x.GPU = kind })
	if err := m.boot(ctx, id, kind); err != nil {
		m.update(id, func(x *store.Run) { x.Status, x.Error = "failed", "move to the GPU: "+err.Error() })
		go m.finish(id, "")
		return err
	}
	if err := m.waitHealthy(ctx, id); err != nil {
		m.update(id, func(x *store.Run) { x.Status, x.Error = "failed", "move to the GPU: "+err.Error() })
		go m.finish(id, "")
		return err
	}
	r, _ := m.db.GetRun(id)
	limits := "back at the base limits"
	if m.cfg.Governor != nil {
		p := governor.Profile{}
		if over {
			p = m.cfg.Overdrive
		}
		c, cancel := context.WithTimeout(ctx, 3*time.Second)
		if b, err := m.cfg.Governor.SetProfile(c, r.Container, p); err == nil {
			limits = fmt.Sprintf("at %s, %g GB", governor.Cores(b.CPUs), mbToGB(b.MemMB))
		}
		cancel()
	}
	text := fmt.Sprintf("BMO: %s. Moved the run to the %s, %s. The game restarted: call run_project again.", why, m.gpuName(), limits)
	log.Printf("run %s: %s", id, text)
	_ = m.db.AddLogs(id, []store.LogLine{{At: time.Now(), Src: "bmo", Level: "warning", Text: text}})
	return nil
}

// Compute is the compute skill: overdrive on (more cores and memory than the
// normal cap, and the GPU) or off (back to the normal profile).
func (m *Manager) Compute(ctx context.Context, id string, on bool) (store.Run, []string, error) {
	m.mu.Lock()
	l := m.active[id]
	if l == nil {
		m.mu.Unlock()
		return store.Run{}, nil, fmt.Errorf("run %s has ended", id)
	}
	if on {
		for other, a := range m.active {
			if other == id {
				continue
			}
			a.mu.Lock()
			busy := a.overdrive
			a.mu.Unlock()
			if busy {
				m.mu.Unlock()
				return store.Run{}, nil, fmt.Errorf("run %s is already in overdrive; there is one at a time (bmo_compute off: true there first)", other)
			}
		}
	}
	m.mu.Unlock()
	if m.cfg.Governor == nil {
		return store.Run{}, nil, errors.New("this lab has no bmo-governor, so a run's limits can't change")
	}
	r, err := m.WaitReady(ctx, id, 45*time.Second)
	if err != nil {
		return r, nil, err
	}
	l.mu.Lock()
	l.overdrive = on
	l.mu.Unlock()
	var notes []string
	if on && r.GPU == "" {
		if err := m.canGPU(id); err != nil {
			notes = append(notes, "staying on the CPU: "+err.Error())
		} else {
			done := make(chan error, 1)
			select {
			case l.moves <- moveReq{why: "overdrive (bmo_compute)", done: done}:
			case <-ctx.Done():
				return r, notes, ctx.Err()
			}
			select {
			case err := <-done:
				if err != nil {
					notes = append(notes, "couldn't move to the GPU: "+err.Error())
				} else {
					notes = append(notes, "moved to the "+m.gpuName()+"; the game restarted, so call run_project again")
				}
			case <-ctx.Done():
				return r, notes, ctx.Err()
			}
		}
	}
	r, _ = m.db.GetRun(id)
	p := governor.Profile{}
	if on {
		p = m.cfg.Overdrive
	}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	b, err := m.cfg.Governor.SetProfile(c, r.Container, p)
	cancel()
	if err != nil {
		return r, notes, err
	}
	l.mu.Lock()
	l.box, l.boxOK = b, true
	l.mu.Unlock()
	state := "normal limits again"
	if on {
		state = "overdrive"
	}
	text := fmt.Sprintf("BMO: %s, %s and %g GB (cap %s, %g GB), %s.", state, governor.Cores(b.CPUs), mbToGB(b.MemMB), governor.Cores(b.Profile.MaxCPUs), mbToGB(b.Profile.MaxMemMB), m.where(r.GPU))
	_ = m.db.AddLogs(id, []store.LogLine{{At: time.Now(), Src: "bmo", Level: "warning", Text: text}})
	return r, append([]string{text}, notes...), nil
}
