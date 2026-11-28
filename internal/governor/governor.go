// Package governor gives every container in bmo-docker its own CPU, memory
// and process limits, and moves those limits with the load.
//
// Rootless Docker without systemd has no cgroup driver, so `docker run
// --cpus/--memory` limits are silently ignored there. The governor runs as
// root inside the bmo-docker container instead: it finds each container's
// containerd shim in /proc, moves the shim and everything under it into a
// cgroup of its own, and writes cpu.max, memory.max and pids.max.
//
// Each box starts at the profile's base (a typical player's PC), grows in
// steps while it is pegged, up to a hard cap, and shrinks back when the load
// drops. A box that stays pegged at the cap is reported as "maxed": B.M.O
// then moves the run to the GPU, or an agent turns on overdrive.
package governor

import (
	"fmt"
	"math"
	"time"
)

// Profile is the range a box may use.
type Profile struct {
	BaseCPUs  float64 `json:"base_cpus"`
	MaxCPUs   float64 `json:"max_cpus"`
	StepCPUs  float64 `json:"step_cpus"`
	BaseMemMB int64   `json:"base_mem_mb"`
	MaxMemMB  int64   `json:"max_mem_mb"`
	StepMemMB int64   `json:"step_mem_mb"`
	Pids      int64   `json:"pids"`
	Name      string  `json:"name,omitempty"` // "normal", "overdrive", ...
}

// Fill takes missing values from def.
func (p Profile) Fill(def Profile) Profile {
	if p.BaseCPUs <= 0 {
		p.BaseCPUs = def.BaseCPUs
	}
	if p.MaxCPUs <= 0 {
		p.MaxCPUs = def.MaxCPUs
	}
	if p.StepCPUs <= 0 {
		p.StepCPUs = def.StepCPUs
	}
	if p.BaseMemMB <= 0 {
		p.BaseMemMB = def.BaseMemMB
	}
	if p.MaxMemMB <= 0 {
		p.MaxMemMB = def.MaxMemMB
	}
	if p.StepMemMB <= 0 {
		p.StepMemMB = def.StepMemMB
	}
	if p.Pids <= 0 {
		p.Pids = def.Pids
	}
	if p.Name == "" {
		p.Name = def.Name
	}
	if p.MaxCPUs < p.BaseCPUs {
		p.MaxCPUs = p.BaseCPUs
	}
	if p.MaxMemMB < p.BaseMemMB {
		p.MaxMemMB = p.BaseMemMB
	}
	return p
}

// Thresholds of the policy. Samples come every Period.
const (
	Period       = 2 * time.Second
	growWindow   = 5    // samples (10 s) of CPU near the limit before growing
	shrinkWindow = 15   // samples (30 s) of low CPU before shrinking
	cpuHigh      = 0.90 // share of the CPU limit that counts as pegged
	cpuLow       = 0.40 // share that counts as idle enough to shrink
	memHigh      = 0.80 // grow memory at this share of the limit
	memFull      = 0.90 // at the cap, this share counts as maxed
	memLow       = 0.50 // shrink memory below this share for 30 s
	keepEvents   = 12
)

// Box is one container's limits and recent usage.
type Box struct {
	ID        string    `json:"id"`
	Profile   Profile   `json:"profile"`
	CPUs      float64   `json:"cpus"`
	MemMB     int64     `json:"mem_mb"`
	CPUUsed   float64   `json:"cpu_used"` // cores, last sample
	CPUAvg    float64   `json:"cpu_avg"`  // cores, last 10 s
	MemUsedMB int64     `json:"mem_used_mb"`
	State     string    `json:"state"`            // "ok" or "maxed"
	Maxed     string    `json:"maxed,omitempty"`  // "cpu", "memory" or "cpu+memory"
	MaxedFor  float64   `json:"maxed_for_s"`      // seconds it has stayed maxed
	Events    []string  `json:"events,omitempty"` // recent limit changes, newest last
	Seen      time.Time `json:"seen"`

	hist        []float64
	memLowSince time.Time
	maxedSince  time.Time
}

// NewBox starts a box at its profile's base.
func NewBox(id string, p Profile, now time.Time) *Box {
	return &Box{ID: id, Profile: p, CPUs: p.BaseCPUs, MemMB: p.BaseMemMB, State: "ok", Seen: now}
}

// SetProfile switches the range and clamps the current limits into it.
// Overdrive uses a profile whose base is its cap, so the box jumps there.
func (b *Box) SetProfile(p Profile, now time.Time) {
	b.Profile = p
	b.CPUs = clampF(b.CPUs, p.BaseCPUs, p.MaxCPUs)
	b.MemMB = clampI(b.MemMB, p.BaseMemMB, p.MaxMemMB)
	b.hist, b.memLowSince, b.maxedSince = nil, time.Time{}, time.Time{}
	b.State, b.Maxed, b.MaxedFor = "ok", "", 0
	b.event(now, fmt.Sprintf("profile %s: %s, %s (cap %s, %s)", p.Name, cores(b.CPUs), gb(b.MemMB), cores(p.MaxCPUs), gb(p.MaxMemMB)))
}

// Observe takes one usage sample and moves the limits. It returns true when
// CPUs or MemMB changed and need writing to the cgroup.
func (b *Box) Observe(now time.Time, cpuUsed float64, memUsedMB int64) bool {
	p := b.Profile
	b.CPUUsed, b.MemUsedMB, b.Seen = cpuUsed, memUsedMB, now
	b.hist = append(b.hist, cpuUsed)
	if len(b.hist) > shrinkWindow {
		b.hist = b.hist[len(b.hist)-shrinkWindow:]
	}
	b.CPUAvg = avg(last(b.hist, growWindow))
	changed := false

	// Memory grows at once: waiting risks the kernel killing the game.
	if float64(memUsedMB) >= memHigh*float64(b.MemMB) && b.MemMB < p.MaxMemMB {
		old := b.MemMB
		b.MemMB = clampI(b.MemMB+p.StepMemMB, p.BaseMemMB, p.MaxMemMB)
		b.event(now, fmt.Sprintf("memory %s -> %s (using %s)", gb(old), gb(b.MemMB), gb(memUsedMB)))
		b.memLowSince = time.Time{}
		changed = true
	}

	cpuPegged := len(b.hist) >= growWindow && b.CPUAvg >= cpuHigh*b.CPUs
	if cpuPegged && b.CPUs < p.MaxCPUs {
		old := b.CPUs
		b.CPUs = clampF(b.CPUs+p.StepCPUs, p.BaseCPUs, p.MaxCPUs)
		b.event(now, fmt.Sprintf("cpu %s -> %s (using %.1f)", cores(old), cores(b.CPUs), b.CPUAvg))
		b.hist = nil
		changed = true
	} else if len(b.hist) >= shrinkWindow && avg(b.hist) <= cpuLow*b.CPUs && b.CPUs > p.BaseCPUs {
		old := b.CPUs
		b.CPUs = clampF(b.CPUs-p.StepCPUs, p.BaseCPUs, p.MaxCPUs)
		b.event(now, fmt.Sprintf("cpu %s -> %s (quiet, using %.1f)", cores(old), cores(b.CPUs), avg(b.hist)))
		b.hist = nil
		changed = true
	}

	// Memory shrinks only after 30 s well below the limit, and never under
	// 125% of what is in use.
	if !changed && b.MemMB > p.BaseMemMB && float64(memUsedMB) < memLow*float64(b.MemMB) {
		if b.memLowSince.IsZero() {
			b.memLowSince = now
		} else if now.Sub(b.memLowSince) >= time.Duration(shrinkWindow)*Period {
			next := clampI(b.MemMB-p.StepMemMB, p.BaseMemMB, p.MaxMemMB)
			if float64(next) >= 1.25*float64(memUsedMB) {
				b.event(now, fmt.Sprintf("memory %s -> %s (quiet, using %s)", gb(b.MemMB), gb(next), gb(memUsedMB)))
				b.MemMB = next
				changed = true
			}
			b.memLowSince = time.Time{}
		}
	} else if float64(memUsedMB) >= memLow*float64(b.MemMB) {
		b.memLowSince = time.Time{}
	}

	// Maxed: pegged at the cap.
	cpuMaxed := b.CPUs >= p.MaxCPUs && len(b.hist) >= growWindow && b.CPUAvg >= cpuHigh*b.CPUs
	memMaxed := b.MemMB >= p.MaxMemMB && float64(memUsedMB) >= memFull*float64(b.MemMB)
	switch {
	case cpuMaxed && memMaxed:
		b.Maxed = "cpu+memory"
	case cpuMaxed:
		b.Maxed = "cpu"
	case memMaxed:
		b.Maxed = "memory"
	default:
		b.Maxed = ""
	}
	if b.Maxed != "" {
		if b.maxedSince.IsZero() {
			b.maxedSince = now
			b.event(now, fmt.Sprintf("maxed out (%s) at %s, %s", b.Maxed, cores(b.CPUs), gb(b.MemMB)))
		}
		b.State, b.MaxedFor = "maxed", now.Sub(b.maxedSince).Seconds()
	} else {
		b.maxedSince, b.State, b.MaxedFor = time.Time{}, "ok", 0
	}
	return changed
}

func (b *Box) event(now time.Time, s string) {
	b.Events = append(b.Events, now.Format("15:04:05")+" "+s)
	if len(b.Events) > keepEvents {
		b.Events = b.Events[len(b.Events)-keepEvents:]
	}
}

// Copy returns a snapshot that is safe to hand out.
func (b *Box) Copy() Box {
	c := *b
	c.Events = append([]string(nil), b.Events...)
	c.hist = nil
	return c
}

func avg(xs []float64) float64 {
	if len(xs) == 0 {
		return 0
	}
	s := 0.0
	for _, x := range xs {
		s += x
	}
	return s / float64(len(xs))
}

func last(xs []float64, n int) []float64 {
	if len(xs) <= n {
		return xs
	}
	return xs[len(xs)-n:]
}

func clampF(v, lo, hi float64) float64 { return math.Max(lo, math.Min(hi, v)) }

func clampI(v, lo, hi int64) int64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func cores(c float64) string {
	if c == 1 {
		return "1 core"
	}
	return fmt.Sprintf("%g cores", c)
}

// Cores says "1 core" or "6 cores".
func Cores(c float64) string { return cores(c) }

func gb(mb int64) string { return fmt.Sprintf("%g GB", math.Round(float64(mb)/1024*10)/10) }
