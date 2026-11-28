package governor

import (
	"bytes"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Governor watches /proc for container shims and keeps their cgroups.
type Governor struct {
	Proc    string  // usually /proc
	Root    string  // cgroup v2 directory boxes are made in, e.g. /sys/fs/cgroup/bmo
	Default Profile // profile of a container nobody has set one for

	mu       sync.Mutex
	boxes    map[string]*Box     // by full container id
	profiles map[string]Profile  // set by B.M.O, by full id or id prefix
	usage    map[string]cpuPoint // last cpu.stat reading
	shims    map[string]int      // container id -> shim pid, last scan
}

type cpuPoint struct {
	usec uint64
	at   time.Time
}

// New makes a governor.
func New(proc, root string, def Profile) *Governor {
	return &Governor{Proc: proc, Root: root, Default: def,
		boxes: map[string]*Box{}, profiles: map[string]Profile{}, usage: map[string]cpuPoint{}, shims: map[string]int{}}
}

// Boxes lists the boxes, sorted by id.
func (g *Governor) Boxes() []Box {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]Box, 0, len(g.boxes))
	for _, b := range g.boxes {
		out = append(out, b.Copy())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// Box finds one box by full id or unique prefix.
func (g *Governor) Box(id string) (Box, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if b := g.find(id); b != nil {
		return b.Copy(), true
	}
	return Box{}, false
}

func (g *Governor) find(id string) *Box {
	if id == "" {
		return nil
	}
	if b, ok := g.boxes[id]; ok {
		return b
	}
	var hit *Box
	for full, b := range g.boxes {
		if strings.HasPrefix(full, id) {
			if hit != nil {
				return nil
			}
			hit = b
		}
	}
	return hit
}

// SetProfile sets a container's profile. It may come before the container's
// box exists; it applies when the box appears. An empty profile goes back to
// the default.
func (g *Governor) SetProfile(id string, p Profile) (Box, error) {
	if len(id) < 12 {
		return Box{}, errors.New("container id must be at least 12 characters")
	}
	p = p.Fill(g.Default)
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.profiles[id] = p
	b := g.find(id)
	if b == nil {
		return Box{ID: id, Profile: p, State: "pending"}, nil
	}
	b.SetProfile(p, now)
	if err := g.write(b); err != nil {
		return b.Copy(), err
	}
	return b.Copy(), nil
}

func (g *Governor) profileFor(id string) Profile {
	if p, ok := g.profiles[id]; ok {
		return p
	}
	for k, p := range g.profiles {
		if strings.HasPrefix(id, k) {
			return p
		}
	}
	return g.Default
}

// Run scans every second and samples every Period until stop closes.
func (g *Governor) Run(stop <-chan struct{}) {
	scan := time.NewTicker(time.Second)
	defer scan.Stop()
	n := 0
	for {
		select {
		case <-stop:
			return
		case <-scan.C:
		}
		if err := g.Scan(); err != nil {
			log.Printf("scan: %v", err)
		}
		n++
		if n%int(Period/time.Second) == 0 {
			g.Sample(time.Now())
		}
	}
}

// Scan finds shims, gives new containers a box, puts every process under a
// shim into its box, and removes boxes whose container is gone.
func (g *Governor) Scan() error {
	procs, err := readProcs(g.Proc)
	if err != nil {
		return err
	}
	shims := map[string]int{}
	children := map[int][]int{}
	for _, p := range procs {
		children[p.ppid] = append(children[p.ppid], p.pid)
		if id := shimID(p.cmdline); id != "" {
			shims[id] = p.pid
		}
	}
	now := time.Now()
	g.mu.Lock()
	defer g.mu.Unlock()
	g.shims = shims
	for id, pid := range shims {
		b := g.boxes[id]
		if b == nil {
			if err := os.MkdirAll(g.dir(id), 0o755); err != nil {
				log.Printf("box %s: %v", short(id), err)
				continue
			}
			b = NewBox(id, g.profileFor(id), now)
			b.event(now, fmt.Sprintf("started at %s, %s (cap %s, %s)", cores(b.CPUs), gb(b.MemMB), cores(b.Profile.MaxCPUs), gb(b.Profile.MaxMemMB)))
			g.boxes[id] = b
			if err := g.write(b); err != nil {
				log.Printf("box %s: %v", short(id), err)
			}
			log.Printf("box %s: %s", short(id), b.Events[len(b.Events)-1])
		}
		want := "/" + filepath.Base(g.Root) + "/" + short(id)
		for _, p := range tree(pid, children) {
			if procCgroup(g.Proc, p) == want {
				continue
			}
			if err := os.WriteFile(filepath.Join(g.dir(id), "cgroup.procs"), []byte(strconv.Itoa(p)), 0); err != nil && !errors.Is(err, os.ErrNotExist) {
				// The process may have exited between the scan and the move.
				if _, statErr := os.Stat(filepath.Join(g.Proc, strconv.Itoa(p))); statErr == nil {
					log.Printf("box %s: move pid %d: %v", short(id), p, err)
				}
			}
		}
	}
	for id := range g.boxes {
		if _, ok := shims[id]; !ok {
			delete(g.boxes, id)
			delete(g.usage, id)
			delete(g.profiles, id)
			_ = os.Remove(g.dir(id)) // fails while processes remain; tried again next scan
			log.Printf("box %s: container gone", short(id))
		}
	}
	// Remove leftover empty box folders (from a restart).
	if ents, err := os.ReadDir(g.Root); err == nil {
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			found := false
			for id := range g.boxes {
				if short(id) == e.Name() {
					found = true
					break
				}
			}
			if !found {
				_ = os.Remove(filepath.Join(g.Root, e.Name()))
			}
		}
	}
	return nil
}

// Sample reads usage for every box and applies the policy.
func (g *Governor) Sample(now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, b := range g.boxes {
		usec, mem, err := readUsage(g.dir(id))
		if err != nil {
			continue
		}
		prev, ok := g.usage[id]
		g.usage[id] = cpuPoint{usec, now}
		if !ok || !now.After(prev.at) || usec < prev.usec {
			continue
		}
		cpu := float64(usec-prev.usec) / float64(now.Sub(prev.at).Microseconds())
		before := len(b.Events)
		if b.Observe(now, cpu, int64(mem>>20)) {
			if err := g.write(b); err != nil {
				log.Printf("box %s: %v", short(id), err)
			}
		}
		for _, e := range b.Events[min(before, len(b.Events)):] {
			log.Printf("box %s: %s", short(id), e)
		}
	}
}

func (g *Governor) dir(id string) string { return filepath.Join(g.Root, short(id)) }

// write puts a box's limits into its cgroup.
func (g *Governor) write(b *Box) error {
	d := g.dir(b.ID)
	quota := int64(b.CPUs * 100000)
	if err := os.WriteFile(filepath.Join(d, "cpu.max"), []byte(fmt.Sprintf("%d 100000", quota)), 0); err != nil {
		return fmt.Errorf("cpu.max: %w", err)
	}
	// memory.high is the current step: past it the kernel slows the game down
	// (reclaim and throttling) instead of killing it, so a quick spike gives
	// the governor time to grow the box. memory.max is the hard cap.
	if err := os.WriteFile(filepath.Join(d, "memory.max"), []byte(strconv.FormatInt(b.Profile.MaxMemMB<<20, 10)), 0); err != nil {
		return fmt.Errorf("memory.max: %w", err)
	}
	if err := os.WriteFile(filepath.Join(d, "memory.high"), []byte(strconv.FormatInt(b.MemMB<<20, 10)), 0); err != nil {
		return fmt.Errorf("memory.high: %w", err)
	}
	// No swap: a game that needs more memory should show it, not crawl.
	_ = os.WriteFile(filepath.Join(d, "memory.swap.max"), []byte("0"), 0)
	if err := os.WriteFile(filepath.Join(d, "pids.max"), []byte(strconv.FormatInt(b.Profile.Pids, 10)), 0); err != nil {
		return fmt.Errorf("pids.max: %w", err)
	}
	return nil
}

func short(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}

type proc struct {
	pid, ppid int
	cmdline   []string
}

func readProcs(root string) ([]proc, error) {
	ents, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var out []proc
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(root, e.Name(), "stat"))
		if err != nil {
			continue
		}
		// "pid (comm) state ppid ..."; comm may hold spaces and parens.
		i := bytes.LastIndexByte(stat, ')')
		if i < 0 {
			continue
		}
		f := strings.Fields(string(stat[i+1:]))
		if len(f) < 2 {
			continue
		}
		ppid, _ := strconv.Atoi(f[1])
		raw, _ := os.ReadFile(filepath.Join(root, e.Name(), "cmdline"))
		var args []string
		for _, a := range bytes.Split(bytes.TrimRight(raw, "\x00"), []byte{0}) {
			if len(a) > 0 {
				args = append(args, string(a))
			}
		}
		out = append(out, proc{pid: pid, ppid: ppid, cmdline: args})
	}
	return out, nil
}

// shimID returns the container id of a containerd-shim-runc-v2 process.
func shimID(args []string) string {
	if len(args) == 0 || !strings.HasSuffix(args[0], "containerd-shim-runc-v2") {
		return ""
	}
	for i := 1; i+1 < len(args); i++ {
		if args[i] == "-id" && len(args[i+1]) == 64 {
			return args[i+1]
		}
	}
	return ""
}

func tree(root int, children map[int][]int) []int {
	out := []int{root}
	for i := 0; i < len(out); i++ {
		out = append(out, children[out[i]]...)
	}
	return out
}

// procCgroup is the cgroup v2 path of a process, like /bmo/0123456789ab.
func procCgroup(proc string, pid int) string {
	b, err := os.ReadFile(filepath.Join(proc, strconv.Itoa(pid), "cgroup"))
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "0::") {
			return strings.TrimSpace(line[3:])
		}
	}
	return ""
}

func readUsage(dir string) (usec, memBytes uint64, err error) {
	b, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return 0, 0, err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if v, ok := strings.CutPrefix(line, "usage_usec "); ok {
			usec, _ = strconv.ParseUint(strings.TrimSpace(v), 10, 64)
		}
	}
	m, err := os.ReadFile(filepath.Join(dir, "memory.current"))
	if err != nil {
		return 0, 0, err
	}
	memBytes, _ = strconv.ParseUint(strings.TrimSpace(string(m)), 10, 64)
	return usec, memBytes, nil
}
