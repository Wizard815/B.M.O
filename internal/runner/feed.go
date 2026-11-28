package runner

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Line is one log line.
type Line struct {
	At   int64  `json:"at"` // unix ms
	Src  string `json:"src"`
	Text string `json:"text"`
}

// Feed is a bounded, numbered list of items that readers page through with
// "after". Old items fall off the front when it is full.
type Feed[T any] struct {
	mu    sync.Mutex
	items []T
	first int64 // seq of items[0]
	next  int64
	max   int
}

// NewFeed makes a feed that keeps at most max items.
func NewFeed[T any](max int) *Feed[T] { return &Feed[T]{max: max, next: 1, first: 1} }

// Add appends an item and returns its seq.
func (f *Feed[T]) Add(v T) int64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	seq := f.next
	f.next++
	f.items = append(f.items, v)
	if len(f.items) > f.max {
		drop := len(f.items) - f.max
		f.items = append([]T(nil), f.items[drop:]...)
		f.first += int64(drop)
	}
	return seq
}

// After returns up to limit items with seq > after, and the seq to ask
// after next time.
func (f *Feed[T]) After(after int64, limit int) ([]T, int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	start := after + 1
	if start < f.first {
		start = f.first
	}
	i := int(start - f.first)
	if i >= len(f.items) {
		return nil, f.next - 1
	}
	end := len(f.items)
	if limit > 0 && end-i > limit {
		end = i + limit
	}
	out := append([]T(nil), f.items[i:end]...)
	return out, start + int64(len(out)) - 1
}

// Tail reads lines appended to a file, starting over when the file is
// replaced or truncated (Godot rewrites its log on every launch).
type Tail struct {
	Path   string
	offset int64
	ino    uint64
	part   []byte
}

// Read returns complete new lines since the last call.
func (t *Tail) Read() []string {
	f, err := os.Open(t.Path)
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil
	}
	var ino uint64
	if s, ok := st.Sys().(*syscall.Stat_t); ok {
		ino = s.Ino
	}
	if ino != t.ino || st.Size() < t.offset {
		t.offset, t.ino, t.part = 0, ino, nil
	}
	if st.Size() == t.offset {
		return nil
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return nil
	}
	buf, err := io.ReadAll(io.LimitReader(f, 8<<20))
	if err != nil {
		return nil
	}
	t.offset += int64(len(buf))
	buf = append(t.part, buf...)
	cut := bytes.LastIndexByte(buf, '\n')
	if cut < 0 {
		t.part = buf
		return nil
	}
	t.part = append([]byte(nil), buf[cut+1:]...)
	var out []string
	sc := bufio.NewScanner(bytes.NewReader(buf[:cut]))
	sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
	for sc.Scan() {
		out = append(out, strings.TrimRight(sc.Text(), "\r"))
	}
	return out
}

// Sample is one probe row: engine numbers twice a second.
type Sample struct {
	T         float64 `json:"t"`
	FPS       float64 `json:"fps"`
	ProcessMS float64 `json:"process_ms"`
	PhysicsMS float64 `json:"physics_ms"`
	DrawCalls float64 `json:"draw_calls"`
	Objects   float64 `json:"objects"`
	Nodes     float64 `json:"nodes"`
	MemMB     float64 `json:"mem_mb"`
	VRAMMB    float64 `json:"vram_mb"`
	Launch    int     `json:"launch"` // which game launch in this run, from 1
}

// Watcher polls the log and probe files into feeds.
type Watcher struct {
	Logs    *Feed[Line]
	Samples *Feed[Sample]
	logs    []*namedTail
	perf    *Tail
	launch  int
	lastT   float64
}

type namedTail struct {
	src string
	t   *Tail
}

// NewWatcher watches the given log files (source name to path) and the
// probe's sample file.
func NewWatcher(logFiles map[string]string, perfFile string) *Watcher {
	w := &Watcher{Logs: NewFeed[Line](20000), Samples: NewFeed[Sample](20000), perf: &Tail{Path: perfFile}}
	for _, src := range []string{"import", "godot"} {
		if p, ok := logFiles[src]; ok {
			w.logs = append(w.logs, &namedTail{src: src, t: &Tail{Path: p}})
		}
	}
	for src, p := range logFiles {
		if src != "import" && src != "godot" {
			w.logs = append(w.logs, &namedTail{src: src, t: &Tail{Path: p}})
		}
	}
	return w
}

// Note adds a line from the runner itself.
func (w *Watcher) Note(src, text string) {
	w.Logs.Add(Line{At: time.Now().UnixMilli(), Src: src, Text: text})
}

// Poll reads anything new once.
func (w *Watcher) Poll() {
	now := time.Now().UnixMilli()
	for _, nt := range w.logs {
		for _, l := range nt.t.Read() {
			w.Logs.Add(Line{At: now, Src: nt.src, Text: l})
		}
	}
	for _, l := range w.perf.Read() {
		var s Sample
		if json.Unmarshal([]byte(l), &s) != nil {
			continue
		}
		// The probe's clock starts at zero on each launch of the game.
		if w.launch == 0 || s.T < w.lastT {
			w.launch++
		}
		w.lastT = s.T
		s.Launch = w.launch
		w.Samples.Add(s)
	}
}

// Run polls until stop is closed.
func (w *Watcher) Run(stop <-chan struct{}, every time.Duration) {
	tk := time.NewTicker(every)
	defer tk.Stop()
	for {
		select {
		case <-stop:
			w.Poll()
			return
		case <-tk.C:
			w.Poll()
		}
	}
}
