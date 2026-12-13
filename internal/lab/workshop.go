package lab

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// Workshop backend: instead of its own Docker, B.M.O asks Workshop for a
// workspace from the runner image, with network off and ports 7070 (the
// runner API) and 6080 (noVNC). Workshop does the queue, the limits for the
// "bmo" caller, the locked-down container and the history; B.M.O keeps its
// dashboard, steps, screenshots, logs and FPS. It reaches the runner through
// Workshop's port proxy (/api/runs/{id}/port/{port}/), with its Workshop key.

// workshopPrefix marks a run's Container field as a Workshop run id.
const workshopPrefix = "workshop:"

// maxProjectMB is the most a packed project may be: Workshop takes files of
// up to 64 MB into a workspace.
const maxProjectMB = 64

type workshopClient struct {
	url  string // no trailing slash
	key  string
	http *http.Client
}

func newWorkshopClient(base, key string) *workshopClient {
	return &workshopClient{url: strings.TrimRight(base, "/"), key: key, http: &http.Client{Timeout: 2 * time.Minute}}
}

// owns says whether u is on Workshop, so it gets B.M.O's Workshop key.
func (w *workshopClient) owns(u *url.URL) bool {
	if w == nil || u == nil {
		return false
	}
	b, err := url.Parse(w.url)
	return err == nil && strings.EqualFold(b.Host, u.Host) && b.Scheme == u.Scheme
}

// wsRun is the part of a Workshop run B.M.O reads.
type wsRun struct {
	ID          string  `json:"id"`
	State       string  `json:"state"`
	Note        string  `json:"note"`
	Error       string  `json:"error"`
	Summary     string  `json:"-"`
	NowCores    float64 `json:"now_cores"`
	NowMemoryMB float64 `json:"now_memory_mb"`
}

func (r wsRun) active() bool {
	switch r.State {
	case "held", "queued", "starting", "waiting", "running", "ready", "paused":
		return true
	}
	return false
}

func (w *workshopClient) do(ctx context.Context, method, path string, body io.Reader, ctype string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, w.url+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+w.key)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := w.http.Do(req)
	if err != nil {
		return fmt.Errorf("Workshop at %s isn't answering (%v); check that its container is running and BMO_WORKSHOP_URL", w.url, scrub(err.Error(), w.key))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		if e.Error == "" {
			e.Error = strings.TrimSpace(string(raw))
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return fmt.Errorf("Workshop refused B.M.O's key; set BMO_WORKSHOP_KEY to the key in Workshop's WORKSHOP_KEY_BMO")
		}
		return fmt.Errorf("Workshop said: %s", scrub(e.Error, w.key))
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// wsDetail is Workshop's answer about one run.
type wsDetail struct {
	Run     wsRun  `json:"run"`
	Summary string `json:"summary"`
}

func (w *workshopClient) get(ctx context.Context, id string) (wsRun, error) {
	var out wsDetail
	if err := w.do(ctx, http.MethodGet, "/api/runs/"+url.PathEscape(id), nil, "", &out); err != nil {
		return wsRun{}, err
	}
	out.Run.Summary = out.Summary
	return out.Run, nil
}

func (w *workshopClient) cancel(ctx context.Context, id string) error {
	return w.do(ctx, http.MethodPost, "/api/runs/"+url.PathEscape(id)+"/cancel", nil, "", nil)
}

// workshopSpec is the Workshop request for one B.M.O run.
func (m *Manager) workshopSpec(r store.Run) map[string]any {
	env := map[string]string{"BMO_RUN": r.ID}
	if r.Path != "" {
		env["BMO_PROJECT_SUBDIR"] = r.Path
	}
	if r.FPSCap > 0 {
		env["BMO_MAX_FPS"] = fmt.Sprint(r.FPSCap)
	}
	hours := m.cfg.MaxLife.Hours()
	if hours <= 0 {
		hours = 1
	}
	return map[string]any{
		"title":   "B.M.O: " + r.Label,
		"session": r.ID, // B.M.O's run id, so pages can link back to the run

		"image":     m.cfg.RunnerImage,
		"cpus":      r.CPUs,
		"memory_mb": r.MemoryMB,
		"shm_mb":    512,
		"gpu":       "none",
		"env":       env,
		"keep":      true,
		"hours":     math.Ceil(hours*100) / 100,
		"minutes":   15, // for Workshop's own setup; the runner boots after
		"network":   false,
		"backend":   "local",
		"ports":     []int{7070, 6080},
	}
}

// startWorkshop asks Workshop for the run's workspace, copies the project
// in, starts the runner, and returns where its API and live view answer.
func (m *Manager) startWorkshop(ctx context.Context, r store.Run, src string) (string, string, error) {
	var pack []byte
	if src != "" {
		m.update(r.ID, func(x *store.Run) { x.Phase = "packing" })
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		if err := tarDir(src, "project", zw); err != nil {
			return "", "", err
		}
		if err := zw.Close(); err != nil {
			return "", "", err
		}
		_ = os.RemoveAll(src)
		if buf.Len() > maxProjectMB<<20 {
			return "", "", fmt.Errorf("the project is %d MB packed; Workshop takes %d MB at most. Leave big assets out, or set BMO_BACKEND=docker", buf.Len()>>20, maxProjectMB)
		}
		pack = buf.Bytes()
	}
	body, _ := json.Marshal(m.workshopSpec(r))
	var out wsDetail
	if err := m.ws.do(ctx, http.MethodPost, "/api/runs", bytes.NewReader(body), "application/json", &out); err != nil {
		return "", "", err
	}
	made := out.Run
	if made.ID == "" {
		return "", "", errors.New("Workshop gave no run id")
	}
	m.update(r.ID, func(x *store.Run) { x.Container, x.Phase = workshopPrefix+made.ID, "sent to Workshop" })

	// Wait for the workspace.
	deadline := time.Now().Add(30 * time.Minute)
	for {
		w, err := m.ws.get(ctx, made.ID)
		if err == nil {
			switch w.State {
			case "ready", "paused":
			case "held", "queued", "waiting":
				m.update(r.ID, func(x *store.Run) { x.Phase = "waiting for room in Workshop" })
			case "starting", "running":
				m.update(r.ID, func(x *store.Run) { x.Phase = "starting in Workshop" })
			default:
				why := w.Error
				if why == "" {
					why = w.Summary
				}
				if why == "" {
					why = w.State
				}
				return "", "", fmt.Errorf("Workshop couldn't start the run: %s", why)
			}
			if w.State == "ready" || w.State == "paused" {
				break
			}
		}
		if time.Now().After(deadline) {
			return "", "", errors.New("Workshop had no room for 30 minutes; try again later")
		}
		select {
		case <-ctx.Done():
			return "", "", ctx.Err()
		case <-time.After(2 * time.Second):
		}
	}

	base := "/api/runs/" + url.PathEscape(made.ID)
	start := "mkdir -p /work/logs && "
	if pack != nil {
		m.update(r.ID, func(x *store.Run) { x.Phase = "copying" })
		if err := m.ws.do(ctx, http.MethodPut, base+"/files?path=.bmo/project.tgz", bytes.NewReader(pack), "application/octet-stream", nil); err != nil {
			return "", "", fmt.Errorf("copy project into Workshop: %w", err)
		}
		start += "tar -xzf /work/.bmo/project.tgz -C /work && rm -f /work/.bmo/project.tgz && "
	}
	// The runner outlives this command; its own log stays in the run.
	start += "(nohup bmo-runner >/work/logs/runner.log 2>&1 </dev/null &)"
	cmd, _ := json.Marshal(map[string]any{"command": start, "timeout_seconds": 120})
	var res struct {
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
	}
	if err := m.ws.do(ctx, http.MethodPost, base+"/exec", bytes.NewReader(cmd), "application/json", &res); err != nil {
		return "", "", fmt.Errorf("start the runner in Workshop: %w", err)
	}
	if res.ExitCode != 0 {
		return "", "", fmt.Errorf("start the runner in Workshop: exit %d: %s", res.ExitCode, clip(strings.TrimSpace(res.Output), 400))
	}
	return m.ws.url + base + "/port/7070", m.ws.url + base + "/port/6080", nil
}

// checkWorkshop reads the run's workspace: CPU and memory for the chart,
// and whether Workshop ended it.
func (m *Manager) checkWorkshop(ctx context.Context, r store.Run) {
	id := strings.TrimPrefix(r.Container, workshopPrefix)
	w, err := m.ws.get(ctx, id)
	if err != nil {
		return
	}
	if !w.active() {
		why := w.Error
		if why == "" {
			why = w.State
		}
		go m.Stop(r.ID, "Workshop ended the workspace ("+why+")")
		return
	}
	if r.Status == "running" && (w.NowCores > 0 || w.NowMemoryMB > 0) {
		_ = m.db.AddUsage(r.ID, store.Usage{At: time.Now().UnixMilli(), Cores: w.NowCores, MemMB: w.NowMemoryMB})
	}
}

// authRunner adds B.M.O's Workshop key to a request for a run's runner
// or live view when it goes through Workshop.
func (m *Manager) authRunner(req *http.Request) {
	if m.ws.owns(req.URL) {
		req.Header.Set("Authorization", "Bearer "+m.ws.key)
	}
}
