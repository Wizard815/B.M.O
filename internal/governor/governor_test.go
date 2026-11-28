package governor

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var def = Profile{Name: "normal", BaseCPUs: 6, MaxCPUs: 10, StepCPUs: 2, BaseMemMB: 16384, MaxMemMB: 32768, StepMemMB: 8192, Pids: 4096}

// feed gives the box n samples of the same load, Period apart.
func feed(b *Box, t *time.Time, n int, cpu float64, memMB int64) {
	for i := 0; i < n; i++ {
		*t = t.Add(Period)
		b.Observe(*t, cpu, memMB)
	}
}

func TestGovernor_StartsAtBaseGrowsToCapThenMaxes(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBox("c1", def, now)
	if b.CPUs != 6 || b.MemMB != 16384 {
		t.Fatalf("a new box starts at the base, got %g cores %d MB", b.CPUs, b.MemMB)
	}
	feed(b, &now, growWindow, 5.9, 4000) // pegged at 6
	if b.CPUs != 8 {
		t.Fatalf("10 s pegged should add 2 cores, got %g", b.CPUs)
	}
	feed(b, &now, growWindow, 7.9, 4000)
	if b.CPUs != 10 {
		t.Fatalf("should reach the 10-core cap, got %g", b.CPUs)
	}
	feed(b, &now, growWindow, 9.9, 4000)
	if b.CPUs != 10 {
		t.Fatalf("must never pass the cap, got %g", b.CPUs)
	}
	if b.State != "maxed" || b.Maxed != "cpu" {
		t.Fatalf("pegged at the cap is maxed, got %q %q", b.State, b.Maxed)
	}
	feed(b, &now, 8, 9.9, 4000)
	if b.MaxedFor < 15 {
		t.Fatalf("maxed time should add up, got %.0f s", b.MaxedFor)
	}
	feed(b, &now, 1, 3, 4000)
	if b.State != "ok" || b.MaxedFor != 0 {
		t.Fatalf("load dropping ends maxed, got %q %.0f", b.State, b.MaxedFor)
	}
}

func TestGovernor_ShortSpikesDontGrow(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBox("c1", def, now)
	feed(b, &now, growWindow-1, 6, 1000)
	feed(b, &now, 1, 1, 1000)
	if b.CPUs != 6 {
		t.Fatalf("a spike shorter than 10 s should not grow the box, got %g", b.CPUs)
	}
}

func TestGovernor_ShrinksBackWhenQuiet(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBox("c1", def, now)
	b.CPUs = 10
	feed(b, &now, shrinkWindow, 1, 1000)
	if b.CPUs != 8 {
		t.Fatalf("30 s quiet should take 2 cores back, got %g", b.CPUs)
	}
	feed(b, &now, shrinkWindow*3, 1, 1000)
	if b.CPUs != 6 {
		t.Fatalf("never below the base, got %g", b.CPUs)
	}
}

func TestGovernor_MemoryGrowsAtOnceAndShrinksSafely(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBox("c1", def, now)
	feed(b, &now, 1, 1, 14000) // 85% of 16 GB
	if b.MemMB != 24576 {
		t.Fatalf("memory should step up at once at 80%%, got %d", b.MemMB)
	}
	feed(b, &now, 1, 1, 30000)
	if b.MemMB != 32768 {
		t.Fatalf("memory should reach the 32 GB cap, got %d", b.MemMB)
	}
	if b.State != "maxed" || b.Maxed != "memory" {
		t.Fatalf("90%% of the memory cap is maxed, got %q %q", b.State, b.Maxed)
	}
	feed(b, &now, shrinkWindow+2, 1, 2000)
	if b.MemMB != 24576 {
		t.Fatalf("30 s far below the limit should shrink one step, got %d", b.MemMB)
	}
	// With a 16 GB step, 32 GB -> 16 GB while using 14 GB would leave less
	// than 125% headroom, so it must stay.
	big := NewBox("c2", Profile{BaseMemMB: 16384, MaxMemMB: 32768, StepMemMB: 16384}.Fill(def), now)
	big.MemMB = 32768
	feed(big, &now, shrinkWindow+2, 1, 14000)
	if big.MemMB != 32768 {
		t.Fatalf("must not shrink below 125%% of what is in use, got %d", big.MemMB)
	}
}

func TestGovernor_OverdriveProfileJumpsToItsCap(t *testing.T) {
	now := time.Unix(1000, 0)
	b := NewBox("c1", def, now)
	b.SetProfile(Profile{Name: "overdrive", BaseCPUs: 24, MaxCPUs: 24, BaseMemMB: 65536, MaxMemMB: 65536}.Fill(def), now)
	if b.CPUs != 24 || b.MemMB != 65536 {
		t.Fatalf("overdrive should jump to its limits, got %g %d", b.CPUs, b.MemMB)
	}
	b.SetProfile(def, now)
	if b.CPUs != 10 || b.MemMB != 32768 {
		t.Fatalf("back to normal clamps into the normal range, got %g %d", b.CPUs, b.MemMB)
	}
}

// fakeHost makes a /proc with a shim, its child and an unrelated process,
// and a cgroup folder whose files behave like plain files.
func fakeHost(t *testing.T) (proc, cg string) {
	t.Helper()
	dir := t.TempDir()
	proc, cg = filepath.Join(dir, "proc"), filepath.Join(dir, "cg", "bmo")
	id := strings.Repeat("ab", 32)
	mk := func(pid, ppid, cmd, cgroup string) {
		d := filepath.Join(proc, pid)
		_ = os.MkdirAll(d, 0o755)
		_ = os.WriteFile(filepath.Join(d, "stat"), []byte(pid+" (x y) S "+ppid+" 1 1"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "cmdline"), []byte(strings.ReplaceAll(cmd, " ", "\x00")+"\x00"), 0o644)
		_ = os.WriteFile(filepath.Join(d, "cgroup"), []byte("0::"+cgroup+"\n"), 0o644)
	}
	mk("10", "1", "/usr/local/bin/containerd-shim-runc-v2 -namespace moby -id "+id+" -address /x", "/init")
	mk("11", "10", "godot --path /work/project", "/init")
	mk("20", "1", "dockerd", "/init")
	return proc, cg
}

func TestGovernor_ScanBoxesShimTreeAndWritesLimits(t *testing.T) {
	proc, cg := fakeHost(t)
	g := New(proc, cg, def)
	if err := g.Scan(); err != nil {
		t.Fatal(err)
	}
	boxes := g.Boxes()
	if len(boxes) != 1 || boxes[0].CPUs != 6 {
		t.Fatalf("one box at the base expected, got %+v", boxes)
	}
	d := filepath.Join(cg, "abababababab")
	read := func(f string) string { b, _ := os.ReadFile(filepath.Join(d, f)); return strings.TrimSpace(string(b)) }
	if got := read("cpu.max"); got != "600000 100000" {
		t.Errorf("cpu.max = %q", got)
	}
	if got := read("memory.high"); got != "17179869184" {
		t.Errorf("memory.high (the current step) = %q", got)
	}
	if got := read("memory.max"); got != "34359738368" {
		t.Errorf("memory.max (the hard cap) = %q", got)
	}
	if got := read("pids.max"); got != "4096" {
		t.Errorf("pids.max = %q", got)
	}
	// Plain files keep only the last write; the child (11) is moved after the shim (10).
	if got := read("cgroup.procs"); got != "11" {
		t.Errorf("the shim's tree should be moved, last write %q", got)
	}
	if _, err := g.SetProfile(strings.Repeat("ab", 6), Profile{Name: "overdrive", BaseCPUs: 24, MaxCPUs: 24}); err != nil {
		t.Fatal(err)
	}
	if got := read("cpu.max"); got != "2400000 100000" {
		t.Errorf("a new profile is written at once, cpu.max = %q", got)
	}
	_ = os.RemoveAll(filepath.Join(proc, "10"))
	_ = os.RemoveAll(filepath.Join(proc, "11"))
	_ = g.Scan()
	if len(g.Boxes()) != 0 {
		t.Error("a box should go when its shim is gone")
	}
}

func TestGovernor_APIOverUnixSocket(t *testing.T) {
	proc, cg := fakeHost(t)
	g := New(proc, cg, def)
	_ = g.Scan()
	sock := filepath.Join(t.TempDir(), "gov.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: g.Handler()}
	go srv.Serve(ln)
	defer srv.Close()
	c := NewClient(sock)
	ctx := context.Background()
	b, err := c.Box(ctx, "abababababab")
	if err != nil || b.CPUs != 6 {
		t.Fatalf("box by prefix: %+v %v", b, err)
	}
	b, err = c.SetProfile(ctx, b.ID, Profile{Name: "overdrive", BaseCPUs: 20, MaxCPUs: 20})
	if err != nil || b.CPUs != 20 || b.Profile.MaxMemMB != def.MaxMemMB {
		t.Fatalf("set profile: %+v %v", b, err)
	}
	if _, err := c.SetProfile(ctx, "short", Profile{}); err == nil {
		t.Error("a too-short id must be refused")
	}
	if _, err := c.Box(ctx, "ffffffffffff"); err == nil {
		t.Error("unknown box should be an error")
	}
}
