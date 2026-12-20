package lab

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// maxVideoMB is the largest recording copied out of a run.
const maxVideoMB = 300

// startVideo asks the run's runner to film the playtest, and returns a
// function that stops it, copies the file into the run's folder and gives
// back its API path ("" when there is no video).
func (m *Manager) startVideo(ctx context.Context, id string) func() string {
	none := func() string { return "" }
	if !m.cfg.Record {
		return none
	}
	r, err := m.db.GetRun(id)
	if err != nil || r.RunnerURL == "" {
		return none
	}
	fps := m.cfg.RecordFPS
	if fps <= 0 {
		fps = 8
	}
	var out struct {
		Error string `json:"error"`
	}
	in := map[string]int{"FPS": fps, "Width": 640, "MaxSeconds": 45 * 60}
	if err := m.postRunner(ctx, r.RunnerURL+"/video/start", in, &out); err != nil || out.Error != "" {
		return none // an older runner, or no ffmpeg: no video, the playtest goes on
	}
	return func() string {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		var st struct {
			File string `json:"file"`
		}
		if err := m.postRunner(sctx, r.RunnerURL+"/video/stop", map[string]any{}, &st); err != nil || st.File == "" {
			return ""
		}
		n, err := m.copyVideo(sctx, id, r.RunnerURL+"/video/"+st.File)
		if err != nil {
			return ""
		}
		return fmt.Sprintf("/api/runs/%s/videos/%d", id, n)
	}
}

func (m *Manager) postRunner(ctx context.Context, u string, in, out any) error {
	body, _ := json.Marshal(in)
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	m.host.Auth(req.Header)
	resp, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (m *Manager) copyVideo(ctx context.Context, id, u string) (int, error) {
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	m.host.Auth(req.Header)
	resp, err := (&http.Client{Transport: m.client.Transport}).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("%s", resp.Status)
	}
	dir := filepath.Join(m.runDir(id), "videos")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return 0, err
	}
	entries, _ := os.ReadDir(dir)
	n := len(entries) + 1
	path := filepath.Join(dir, strconv.Itoa(n)+".mp4")
	f, err := os.Create(path)
	if err != nil {
		return 0, err
	}
	w, err := io.Copy(f, io.LimitReader(resp.Body, maxVideoMB<<20+1))
	f.Close()
	if err != nil || w == 0 || w > maxVideoMB<<20 {
		_ = os.Remove(path)
		return 0, fmt.Errorf("video copy failed or too big")
	}
	return n, nil
}

// VideoPath is where a run's recording n is kept.
func (m *Manager) VideoPath(id string, n int) string {
	return filepath.Join(m.runDir(id), "videos", strconv.Itoa(n)+".mp4")
}

// savePlaytest keeps a finished playtest with its run, newest last (20 at
// most), so the history outlives the lab's memory.
func (m *Manager) savePlaytest(id string, p PlaytestStatus) {
	var list []PlaytestStatus
	_, _ = m.db.GetKV("playtests:"+id, &list)
	list = append(list, p)
	if len(list) > 20 {
		list = list[len(list)-20:]
	}
	_ = m.db.PutKV("playtests:"+id, list)
}

// Playtests are a run's finished playtests, oldest first.
func (m *Manager) Playtests(id string) []PlaytestStatus {
	var list []PlaytestStatus
	_, _ = m.db.GetKV("playtests:"+id, &list)
	return list
}

// SaveFrame keeps a PNG a person took from a playtest video (the
// dashboard draws the paused frame) as one of the run's screenshots.
func (m *Manager) SaveFrame(id, data string) (int, error) {
	data = strings.TrimPrefix(data, "data:image/png;base64,")
	b, err := base64.StdEncoding.DecodeString(data)
	if err != nil || len(b) < 8 || string(b[:8]) != "\x89PNG\r\n\x1a\n" {
		return 0, fmt.Errorf("frame must be a PNG")
	}
	if len(b) > 6<<20 {
		return 0, fmt.Errorf("frame is over 6 MB")
	}
	if _, err := m.db.GetRun(id); err != nil {
		return 0, fmt.Errorf("no run %s", id)
	}
	n := m.saveShot(id, data)
	if n == 0 {
		return 0, fmt.Errorf("couldn't keep the frame")
	}
	return n, nil
}
