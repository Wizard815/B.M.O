package runner

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Recorder films the run's screen with ffmpeg while a playtest runs, so a
// person can watch what the bot or model did. One recording at a time;
// files stay in Dir inside the run and the lab copies them out.
type Recorder struct {
	Display string // e.g. :99
	Size    string // the screen, e.g. 1280x720
	Dir     string
	FFmpeg  string // default "ffmpeg"

	mu    sync.Mutex
	cmd   *exec.Cmd
	stdin io.WriteCloser
	file  string
	n     int
	done  chan struct{}
}

// Start begins a recording at fps frames a second, scaled to width, for at
// most maxSec seconds.
func (r *Recorder) Start(fps, width, maxSec int) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cmd != nil {
		return fmt.Errorf("already recording")
	}
	fps = min(max(fps, 1), 30)
	width = min(max(width, 160), 1920) / 2 * 2
	maxSec = min(max(maxSec, 5), 3600)
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		return err
	}
	r.n++
	file := filepath.Join(r.Dir, fmt.Sprintf("%d.mp4", r.n))
	bin := r.FFmpeg
	if bin == "" {
		bin = "ffmpeg"
	}
	size := r.Size
	if size == "" {
		size = "1280x720"
	}
	cmd := exec.Command(bin, "-nostdin", "-loglevel", "error", "-y",
		"-f", "x11grab", "-framerate", strconv.Itoa(fps), "-video_size", size, "-draw_mouse", "1", "-i", r.Display,
		"-t", strconv.Itoa(maxSec), "-vf", fmt.Sprintf("scale=%d:-2", width),
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "32", "-pix_fmt", "yuv420p", "-movflags", "+faststart", file)
	// -nostdin keeps ffmpeg from reading keys; it stops on SIGINT instead,
	// which still writes a playable file.
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg didn't start: %v", err)
	}
	r.cmd, r.file, r.done = cmd, file, make(chan struct{})
	go func(c *exec.Cmd, done chan struct{}) { _ = c.Wait(); close(done) }(cmd, r.done)
	return nil
}

// Stop ends the recording and says which file it made ("" when none).
func (r *Recorder) Stop() string {
	r.mu.Lock()
	cmd, done, file := r.cmd, r.done, r.file
	r.cmd = nil
	r.mu.Unlock()
	if cmd == nil {
		return ""
	}
	_ = cmd.Process.Signal(os.Interrupt)
	select {
	case <-done:
	case <-time.After(15 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	if st, err := os.Stat(file); err != nil || st.Size() == 0 {
		return ""
	}
	return filepath.Base(file)
}

// routes adds /video/start, /video/stop and /video/{name}.
func (r *Recorder) routes(mux *http.ServeMux) {
	mux.HandleFunc("POST /video/start", func(w http.ResponseWriter, q *http.Request) {
		var in struct {
			FPS, Width, MaxSeconds int
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, q.Body, 4096)).Decode(&in)
		if err := r.Start(in.FPS, in.Width, in.MaxSeconds); err != nil {
			writeJSON(w, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, map[string]any{"recording": true})
	})
	mux.HandleFunc("POST /video/stop", func(w http.ResponseWriter, q *http.Request) {
		writeJSON(w, map[string]any{"file": r.Stop()})
	})
	mux.HandleFunc("GET /video/{name}", func(w http.ResponseWriter, q *http.Request) {
		name := q.PathValue("name")
		if filepath.Base(name) != name || filepath.Ext(name) != ".mp4" {
			http.NotFound(w, q)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeFile(w, q, filepath.Join(r.Dir, name))
	})
}
