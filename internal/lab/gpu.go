package lab

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// GPU runs. A run with no GPU named starts on the CPU; when it stays maxed
// or its frame rate is too low, B.M.O asks Workshop for the first free GPU
// in the order (Workshop picks) and moves the run there. See docs/gpu.md.

// GPURule says when a CPU run moves to a GPU.
type GPURule struct {
	Settle     time.Duration // the game runs this long before anything counts
	Window     time.Duration // readings are averaged over this long
	Retry      time.Duration // ask again this often while no GPU is free
	MinFPS     float64       // slower than this on average = slow; 0 = off
	MaxedShare float64       // cores at this share of the limit = maxed
}

// DefaultGPURule is the rule with B.M.O's defaults.
func DefaultGPURule() GPURule {
	return GPURule{Settle: 20 * time.Second, Window: 30 * time.Second, Retry: 2 * time.Minute, MinFPS: 30, MaxedShare: 0.9}
}

// reading is one CPU or frame-rate value and when B.M.O got it.
type reading struct {
	At time.Time
	V  float64
}

// verdict says whether a CPU run should move to a GPU, and why. gameSince
// is when the game started running (zero = not running). Readings older
// than the window are ignored, and so are frame rates of 0 (no frame yet).
func (g GPURule) verdict(now, gameSince time.Time, cpus float64, fpsCap int, compat bool, cores, fps []reading) (bool, string) {
	if gameSince.IsZero() || g.Window <= 0 {
		return false, ""
	}
	// The whole window must come after the settle time.
	if now.Sub(gameSince) < g.Settle+g.Window {
		return false, ""
	}
	from := now.Add(-g.Window)
	avg := func(rs []reading, skipZero bool) (float64, int) {
		var sum float64
		n := 0
		for _, r := range rs {
			if r.At.Before(from) || r.At.After(now) || (skipZero && r.V <= 0) {
				continue
			}
			sum += r.V
			n++
		}
		if n == 0 {
			return 0, 0
		}
		return sum / float64(n), n
	}
	var why []string
	share := g.MaxedShare
	if share <= 0 {
		share = 0.9
	}
	if c, n := avg(cores, false); n >= 3 && cpus > 0 && c >= share*cpus {
		why = append(why, fmt.Sprintf("CPU maxed (%.1f/%g cores)", c, cpus))
	}
	// The frame rate counts only when the cap allows more, and never for a
	// Compatibility (OpenGL) game: it draws on the CPU even on a GPU run.
	if g.MinFPS > 0 && !compat && (fpsCap <= 0 || float64(fpsCap) >= g.MinFPS) {
		if f, n := avg(fps, true); n >= 3 && f < g.MinFPS {
			why = append(why, fmt.Sprintf("fps %.0f < %g", f, g.MinFPS))
		}
	}
	if len(why) == 0 {
		return false, ""
	}
	return true, strings.Join(why, " / ")
}

// trim keeps the readings of the last d.
func trim(rs []reading, now time.Time, d time.Duration) []reading {
	i := 0
	for i < len(rs) && now.Sub(rs[i].At) > d {
		i++
	}
	return rs[i:]
}

// choiceRe is one part of a choice: "mi50", "p4", "codebox".
var choiceRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)

// ParseChoice checks a GPU choice, "kind" or "node/kind" (e.g. "p4",
// "codebox/mi50", "codebox/cpu"). Node names are Workshop's business: only
// their spelling is checked here.
func ParseChoice(s string) (node, kind string, err error) {
	s = strings.ToLower(strings.TrimSpace(s))
	node, kind, ok := strings.Cut(s, "/")
	if !ok {
		node, kind = "", s
	}
	if !choiceRe.MatchString(kind) || (ok && !choiceRe.MatchString(node)) {
		return "", "", fmt.Errorf("%q is not a GPU choice; write a kind (p4, mi50) or node/kind (codebox/mi50)", s)
	}
	return node, kind, nil
}

// ParseOrder reads a comma list of choices. "none" or "off" = no GPUs.
func ParseOrder(s string) ([]string, error) {
	var out []string
	for _, c := range strings.Split(s, ",") {
		c = strings.ToLower(strings.TrimSpace(c))
		if c == "" {
			continue
		}
		if c == "none" || c == "off" {
			return nil, nil
		}
		node, kind, err := ParseChoice(c)
		if err != nil {
			return nil, err
		}
		if kind == "cpu" {
			return nil, fmt.Errorf("%q is a CPU, not a GPU choice", c)
		}
		out = append(out, joinChoice(node, kind))
	}
	return out, nil
}

func joinChoice(node, kind string) string {
	if node == "" {
		return kind
	}
	return node + "/" + kind
}

// gpuVendor guesses "amd" or "nvidia" from a choice's kind; "" = unknown.
func gpuVendor(choice string) string {
	k := strings.ToLower(choice)
	if i := strings.LastIndex(k, "/"); i >= 0 {
		k = k[i+1:]
	}
	for _, p := range []string{"amd", "mi", "radeon", "rx", "vega", "pro"} {
		if strings.HasPrefix(k, p) {
			return "amd"
		}
	}
	for _, p := range []string{"nvidia", "tesla", "rtx", "gtx", "quadro", "p", "t4", "a1", "a2", "a4", "a5", "a6", "l4", "h1"} {
		if strings.HasPrefix(k, p) {
			return "nvidia"
		}
	}
	return ""
}

// nvidiaEnv lets the NVIDIA runtime give the run graphics (Vulkan) as well
// as compute; its default is compute only.
var nvidiaEnv = []string{"NVIDIA_DRIVER_CAPABILITIES=graphics,compute,utility", "NVIDIA_VISIBLE_DEVICES=all"}

// requestEnv is what a run container needs at creation for the GPU asked.
// With "auto" the card isn't known yet: only the NVIDIA capabilities go in
// (harmless elsewhere); the rest follows in the go-ahead file (goEnv).
func requestEnv(gpu string, order []string) []string {
	switch {
	case gpu == "" || gpu == wsGPUNone:
		return nil
	case gpu == wsGPUAuto:
		for _, c := range order {
			if gpuVendor(c) == "nvidia" {
				return nvidiaEnv[:1]
			}
		}
		return nil
	}
	return gpuEnv(gpu)
}

// gpuEnv is the run env for a card. AMD: Xvfb has no DRI3, so Vulkan
// presents through Mesa's CPU copy; the rendering itself is on the card.
func gpuEnv(kind string) []string {
	switch gpuVendor(kind) {
	case "amd":
		return []string{"MESA_VK_WSI_DEBUG=sw"}
	case "nvidia":
		return nvidiaEnv
	}
	return nil
}

// goEnv is what the go-ahead file tells the runner once Workshop has
// picked: the GPU kind and the env Godot needs for it.
func goEnv(kind string) []string {
	if kind == "" {
		return nil
	}
	out := []string{"BMO_GPU_KIND=" + kind}
	if gpuVendor(kind) == "amd" {
		out = append(out, "MESA_VK_WSI_DEBUG=sw")
	}
	return out
}

// parseRenderer turns Godot's start-up line into a short renderer name:
//
//	Vulkan 1.3.255 - Forward+ - Using Device #0: AMD - AMD Radeon Graphics (RADV VEGA20)
//	OpenGL API 3.3.0 ... - Compatibility - Using Device: Mesa - llvmpipe (LLVM 15.0.7, 256 bits)
//
// become "Vulkan Forward+ on AMD Radeon Graphics (RADV VEGA20)" and
// "OpenGL Compatibility on llvmpipe (LLVM 15.0.7, 256 bits)".
func parseRenderer(line string) (string, bool) {
	head, tail, ok := strings.Cut(line, "Using Device")
	if !ok {
		return "", false
	}
	_, dev, ok := strings.Cut(tail, ": ")
	if !ok {
		return "", false
	}
	if _, d, ok := strings.Cut(dev, " - "); ok {
		dev = d
	}
	parts := strings.Split(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(head), "-")), " - ")
	api := strings.Fields(parts[0])
	name := ""
	if len(api) > 0 {
		name = api[0]
	}
	if len(parts) > 1 {
		name += " " + strings.TrimSpace(parts[1])
	}
	return strings.TrimSpace(name + " on " + strings.TrimSpace(dev)), true
}

// isCompat says whether a renderer is Godot's Compatibility (OpenGL) one.
func isCompat(renderer string) bool {
	return strings.Contains(renderer, "Compatibility") || strings.HasPrefix(renderer, "OpenGL")
}

// isSoftware says whether a renderer draws on the CPU.
func isSoftware(renderer string) bool {
	r := strings.ToLower(renderer)
	return strings.Contains(r, "llvmpipe") || strings.Contains(r, "lavapipe") || strings.Contains(r, "softpipe")
}

// compatHint is said when a game uses the Compatibility renderer.
const compatHint = "This game uses Godot's Compatibility (OpenGL) renderer, which still draws on the CPU in B.M.O even on a GPU run; only Vulkan (Forward+ or Mobile) games use the GPU so far. A GPU won't help it, so B.M.O doesn't move it for a low frame rate."

// where names a run's place for people: "CPU", "p4", "codebox/mi50".
func where(r store.Run) string {
	k := r.GPU
	if k == "" {
		k = "CPU"
	}
	if r.Node != "" && !strings.HasPrefix(k, r.Node+"/") {
		return r.Node + "/" + k
	}
	return k
}

// canEscalate says whether a run may move to a GPU by itself.
func (m *Manager) canEscalate(r store.Run) bool {
	// Builds stay where they start: a move starts the game again from a
	// copy B.M.O doesn't keep for builds.
	return m.cfg.UseWorkshop() && r.GPUMode == "" && r.GPU == "" && r.GPUOrder != "" && !isBuild(r)
}

// errNoGPU is Workshop putting the GPU workspace on a CPU.
type errNoGPU struct{ reason string }

func (e errNoGPU) Error() string { return "no free GPU: " + firstNonEmpty(e.reason) }

// checkEscalate runs from the watcher every 2 s for a CPU-first run.
func (m *Manager) checkEscalate(ctx context.Context, r store.Run, l *live) {
	if !m.canEscalate(r) || r.Status != "running" {
		return
	}
	now := time.Now()
	l.mu.Lock()
	if l.escalated || l.moving || now.Before(l.nextTry) {
		l.mu.Unlock()
		return
	}
	since := l.gameSince
	if now.Sub(l.lastFPS) > 5*time.Second {
		since = time.Time{} // no frames lately: the game isn't running
	}
	move, why := m.cfg.GPURule.verdict(now, since, r.CPUs, r.FPSCap, isCompat(r.Renderer), l.cores, l.fps)
	if move {
		l.moving = true
	}
	l.mu.Unlock()
	if move {
		go m.moveToGPU(ctx, r.ID, l, why)
	}
}

// note records a line about moving to a GPU in the run's log and on the run.
func (m *Manager) note(id, level, text string) {
	log.Printf("run %s: %s", id, text)
	_ = m.db.AddLogs(id, []store.LogLine{{At: time.Now(), Src: "bmo", Level: level, Text: text}})
	m.update(id, func(x *store.Run) { x.GPUNote = text })
}

// freeGPUs asks Workshop's GPU list (when it has one) whether any choice in
// the order is free. ok is false when the list can't be read.
func (m *Manager) freeGPUs(ctx context.Context, order []string) (free bool, why string, ok bool) {
	wh, isWS := m.host.(*workshopHost)
	if !isWS {
		return false, "", false
	}
	list, ok := wh.GPUs(ctx)
	if !ok || len(list) == 0 {
		return false, "", false
	}
	var whys []string
	for _, c := range order {
		for _, g := range list {
			if !gpuMatches(g, c) {
				continue
			}
			if g.Free {
				return true, "", true
			}
			whys = append(whys, c+": "+firstNonEmpty(g.Why, "busy"))
		}
	}
	if len(whys) == 0 {
		return false, "Workshop lists none of " + strings.Join(order, ", "), true
	}
	return false, strings.Join(whys, "; "), true
}

func gpuMatches(g wsGPUInfo, choice string) bool {
	node, kind, _ := strings.Cut(choice, "/")
	if kind == "" {
		node, kind = "", choice
	}
	if !strings.EqualFold(g.Kind, kind) {
		return false
	}
	return node == "" || strings.EqualFold(g.Node, node) || strings.EqualFold(g.Where, node)
}

// moveToGPU asks Workshop for a GPU workspace for run id and, when it gets
// one, switches the run over: same run id, the project copied in again,
// the game started again if one was running. The old workspace closes.
func (m *Manager) moveToGPU(ctx context.Context, id string, l *live, why string) {
	retry := func(text string) {
		m.note(id, "info", text)
		l.mu.Lock()
		l.moving, l.nextTry = false, time.Now().Add(m.cfg.GPURule.Retry)
		l.mu.Unlock()
	}
	r, err := m.db.GetRun(id)
	if err != nil {
		return
	}
	order := splitList(r.GPUOrder)
	if free, whyNot, ok := m.freeGPUs(ctx, order); ok && !free {
		retry(fmt.Sprintf("%s, but no free GPU: %s; staying on the CPU", why, whyNot))
		return
	}
	m.note(id, "info", why+": asking Workshop for a GPU ("+strings.Join(order, ", ")+")")
	var handle string
	drop := func() {
		if handle != "" {
			c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			m.host.Remove(c, handle)
			cancel()
		}
	}
	src := ""
	if r.Repo != "" {
		src = m.srcDir(id)
	}
	// A queued GPU workspace is no use: give up after a few minutes.
	pctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	p, err := m.host.Place(pctx, PlaceRequest{
		Run: r, Src: src, Env: runEnv(r, l), GPU: wsGPUAuto, Order: order, CPUNode: r.CPUNode,
		Made:  func(h string) { handle = h },
		Phase: func(string) {},
		Chosen: func(p Placed) error {
			if p.GPU == "" {
				return errNoGPU{p.GPUReason}
			}
			return nil
		},
	})
	if err == nil {
		err = m.waitRunner(pctx, p.RunnerURL)
	}
	var noGPU errNoGPU
	switch {
	case ctx.Err() != nil:
		drop() // the run ended meanwhile
		return
	case errors.As(err, &noGPU):
		drop()
		retry(fmt.Sprintf("%s, but %s; staying on the CPU", why, noGPU.Error()))
		return
	case err != nil:
		drop()
		m.note(id, "warning", fmt.Sprintf("%s, but moving to a GPU failed: %v; the run stays on the CPU", why, err))
		l.mu.Lock()
		l.moving, l.escalated = false, true
		l.mu.Unlock()
		return
	}

	// Switch over. No tool call or log pull is in flight meanwhile.
	l.calls.Lock()
	l.pullMu.Lock()
	if ctx.Err() != nil {
		l.pullMu.Unlock()
		l.calls.Unlock()
		drop()
		return
	}
	old, _ := m.db.GetRun(id)
	m.pullLocked(ctx, old, l)
	to := where(store.Run{GPU: p.GPU, Node: p.Node})
	moved := "moved to " + to + ": " + why
	m.update(id, func(x *store.Run) {
		x.Container, x.RunnerURL, x.VNCURL = p.Handle, p.RunnerURL, p.VNCURL
		x.GPU, x.GPUReason, x.Node, x.Renderer = p.GPU, p.GPUReason, p.Node, ""
		x.Moved, x.MovedAt = moved, time.Now()
	})
	l.logNext, l.perfNxt, l.launchBase = 0, 0, l.maxLaunch
	l.mu.Lock()
	l.fps, l.cores, l.gameSince = nil, nil, time.Time{}
	l.moving, l.escalated = false, true
	game := l.game
	l.mu.Unlock()
	l.pullMu.Unlock()
	l.calls.Unlock()

	c, cancelRm := context.WithTimeout(context.Background(), 30*time.Second)
	m.host.Remove(c, old.Container)
	cancelRm()
	m.refreshTools(ctx, p.RunnerURL)
	text := moved + noteSuffix("Workshop: "+firstNonEmpty(p.GPUReason))
	if game != nil {
		if _, err := m.callRunner(ctx, id, l, "bmo", "run_project", game); err != nil {
			text += ". Starting the game again failed: " + err.Error() + "; call run_project"
		} else {
			text += ". The game was started again there"
		}
	}
	m.note(id, "warning", text)
}

// waitRunner waits until a runner answers ready.
func (m *Manager) waitRunner(ctx context.Context, runnerURL string) error {
	for {
		var h struct {
			State string `json:"state"`
			Error string `json:"error"`
		}
		if err := m.getJSON(ctx, runnerURL+"/health", &h); err == nil {
			switch h.State {
			case "ready":
				return nil
			case "failed":
				return errors.New(h.Error)
			}
		}
		select {
		case <-ctx.Done():
			return errors.New("the GPU workspace was not ready in time")
		case <-time.After(time.Second):
		}
	}
}

// srcDir holds a run's clone while the run may still move to a GPU.
func (m *Manager) srcDir(id string) string { return filepath.Join(m.runDir(id), "src") }

// trackGame notes run_project and stop_project calls, so a moved run can
// start its game again.
func (l *live) trackGame(tool string, args json.RawMessage, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	switch {
	case tool == "run_project" && ok:
		l.game = append(json.RawMessage{}, args...)
	case tool == "stop_project":
		l.game = nil
	}
}

func splitList(s string) []string {
	var out []string
	for _, x := range strings.Split(s, ",") {
		if x = strings.TrimSpace(x); x != "" {
			out = append(out, x)
		}
	}
	return out
}

// keepSrc says whether the clone stays after the first copy.
func (m *Manager) keepSrc(r store.Run) bool { return m.canEscalate(r) }

func removeSrc(m *Manager, id string) { _ = os.RemoveAll(m.srcDir(id)) }

// resolveGPU works out a run's GPU mode ("" CPU first, "cpu", "auto", a
// choice, or "nvidia" standalone), its GPU order and its CPU machine.
func (m *Manager) resolveGPU(req StartRequest) (mode string, order []string, cpuNode string, err error) {
	g := strings.ToLower(strings.TrimSpace(req.GPU))
	if !m.cfg.UseWorkshop() {
		switch g {
		case "", "cpu":
			return "", nil, "", nil
		case "gpu", "auto", "nvidia":
			if !m.cfg.GPU {
				return "", nil, "", errors.New("GPU runs are off; set BMO_GPU=nvidia once the NVIDIA runtime is set up for the sidecar")
			}
			return "nvidia", nil, "", nil
		}
		return "", nil, "", errors.New(`gpu must be empty (CPU), "cpu" or "gpu" here (standalone)`)
	}
	order = m.cfg.GPUOrder
	if len(req.GPUOrder) > 0 {
		if order, err = ParseOrder(strings.Join(req.GPUOrder, ",")); err != nil {
			return "", nil, "", fmt.Errorf("gpu_order: %v", err)
		}
	}
	cpuNode = m.cfg.CPUNode
	if n := strings.ToLower(strings.TrimSpace(req.CPUNode)); n != "" {
		if !choiceRe.MatchString(n) {
			return "", nil, "", fmt.Errorf("cpu_node %q is not a machine name", req.CPUNode)
		}
		cpuNode = n
	}
	switch g {
	case "":
		return "", order, cpuNode, nil
	case "cpu":
		return "cpu", nil, cpuNode, nil
	case "gpu", "auto":
		if len(order) == 0 {
			return "", nil, "", errors.New("GPU runs are off: BMO_GPU_ORDER is none (or gpu_order is empty)")
		}
		return "auto", order, cpuNode, nil
	case "nvidia", "amd":
		// The old names: the first card of that make in the order.
		for _, c := range order {
			if gpuVendor(c) == g {
				return c, nil, cpuNode, nil
			}
		}
		return "", nil, "", fmt.Errorf("no %s GPU in the GPU order (%s)", g, strings.Join(order, ", "))
	}
	node, kind, err := ParseChoice(g)
	if err != nil {
		return "", nil, "", fmt.Errorf(`gpu must be empty (CPU first, GPU if needed), "cpu", "gpu" (first free GPU) or a choice like p4 or codebox/mi50: %v`, err)
	}
	if kind == "cpu" {
		// "codebox/cpu": the CPU of that machine, never a GPU.
		if node != "" {
			cpuNode = node
		}
		return "cpu", nil, cpuNode, nil
	}
	return joinChoice(node, kind), nil, cpuNode, nil
}

// askGPU is what the host is asked for, from a run's GPU mode.
func (m *Manager) askGPU(mode string) string {
	switch mode {
	case "", "cpu":
		return ""
	}
	return mode
}

// runEnv is the env every run container gets.
func runEnv(r store.Run, l *live) []string {
	env := []string{"BMO_RUN=" + r.ID}
	if isBuild(r) {
		env = append(env, "BMO_MODE=build")
		if l != nil && l.exe != "" {
			env = append(env, "BMO_EXE="+l.exe)
		}
		if l != nil && len(l.args) > 0 {
			a, _ := json.Marshal(l.args)
			env = append(env, "BMO_GAME_ARGS="+string(a))
		}
	} else if r.Path != "" {
		env = append(env, "BMO_PROJECT_SUBDIR="+r.Path)
	}
	if r.FPSCap > 0 {
		env = append(env, fmt.Sprintf("BMO_MAX_FPS=%d", r.FPSCap))
	}
	return env
}

// GPUList is Workshop's GPU list for the dashboard, kept for 10 s. Nil when
// Workshop has none (or runs are standalone).
func (m *Manager) GPUList(ctx context.Context) []wsGPUInfo {
	wh, ok := m.host.(*workshopHost)
	if !ok {
		return nil
	}
	m.mu.Lock()
	if time.Since(m.gpusAt) < 10*time.Second {
		list := m.gpus
		m.mu.Unlock()
		return list
	}
	m.mu.Unlock()
	list, _ := wh.GPUs(ctx)
	m.mu.Lock()
	m.gpus, m.gpusAt = list, time.Now()
	m.mu.Unlock()
	return list
}
