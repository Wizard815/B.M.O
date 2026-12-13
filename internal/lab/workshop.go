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
	"path/filepath"
	"strings"
	"time"
)

// workshopHost sends runs to Workshop as the caller "bmo": Workshop owns the
// containers, the queue, the limits and the history; B.M.O keeps its
// dashboard, steps, screenshots and frame rates. Each run is a Workshop
// workspace with two ports (the runner API and noVNC), which B.M.O reaches
// through Workshop's port proxy with its own key.
type workshopHost struct {
	cfg    Config
	base   string
	client *http.Client
}

// Runner ports inside the run container.
const runnerPort, vncPort = 7070, 6080

// projectChunk is how much of a project goes in one file upload (Workshop
// takes up to 64 MB a file).
var projectChunk = 32 << 20

func newWorkshopHost(cfg Config) *workshopHost {
	return &workshopHost{cfg: cfg, base: strings.TrimRight(cfg.WorkshopURL, "/"), client: &http.Client{Timeout: 5 * time.Minute}}
}

func (h *workshopHost) Name() string { return "workshop" }

func (h *workshopHost) Auth(hd http.Header) {
	hd.Set("Authorization", "Bearer "+h.cfg.WorkshopKey)
}

// Workshop's GPU and machine fields. They are all here, so matching them to
// Workshop's final names is a change in this block only.
const (
	wsGPU      = "gpu"       // request: "auto", "none" or a choice ("mi50", "codebox/mi50")
	wsGPUOrder = "gpu_order" // request, with "auto": the choices to try, in order
	wsCPUNode  = "cpu_node"  // request: the machine for a CPU run ("" = Workshop's default)
	wsGPUAuto  = "auto"
	wsGPUNone  = "none"
	wsGPUsPath = "/api/gpus" // GET: the GPUs and whether each is free; optional
)

// wsPick is what Workshop says it chose for a workspace. Workshop puts it
// on the run or in the run's spec; B.M.O reads both.
type wsPick struct {
	GPU       string `json:"gpu"`        // the kind it got; "" (or "none") = CPU
	GPUReason string `json:"gpu_reason"` // e.g. "auto: mi50 free (util 0%)"
	Node      string `json:"node"`       // the machine it runs on; "" = Workshop's default
}

// wsGPUInfo is one entry of GET /api/gpus.
type wsGPUInfo struct {
	Kind        string  `json:"kind"`
	Node        string  `json:"node,omitempty"`
	Where       string  `json:"where"`
	Free        bool    `json:"free"`
	Why         string  `json:"why"`
	Util        float64 `json:"util"`
	VRAMUsedMB  float64 `json:"vram_used_mb"`
	VRAMTotalMB float64 `json:"vram_total_mb"`
	TempC       float64 `json:"temp_c"`
	Runs        int     `json:"runs"`
}

type wsGPUList struct {
	GPUs []wsGPUInfo `json:"gpus"`
}

// pick reads Workshop's choice from a run, wherever it put it.
func (r wsRun) pick() wsPick {
	p := r.wsPick
	if r.Spec.GPU != "" {
		p.GPU = r.Spec.GPU
	}
	p.GPUReason = firstSet(p.GPUReason, r.Spec.GPUReason)
	p.Node = firstSet(p.Node, r.Spec.Node)
	switch strings.ToLower(p.GPU) {
	case wsGPUNone, wsGPUAuto, "cpu":
		p.GPU = "" // "auto" here would mean Workshop didn't say; take it as CPU
	}
	return p
}

// wsRun is the part of a Workshop run B.M.O reads.
type wsRun struct {
	ID          string  `json:"id"`
	State       string  `json:"state"`
	Note        string  `json:"note"`
	Error       string  `json:"error"`
	CoresNow    float64 `json:"cores_now"`
	MemoryMBNow float64 `json:"memory_mb_now"`
	wsPick
	Spec wsPick `json:"spec"`
}

type wsDetail struct {
	Run     wsRun  `json:"run"`
	LogTail string `json:"log_tail"`
}

func (h *workshopHost) call(ctx context.Context, method, path string, body io.Reader, ctype string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return err
	}
	h.Auth(req.Header)
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return fmt.Errorf("Workshop isn't answering at %s (BMO_WORKSHOP_URL): %v", h.base, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode/100 != 2 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		msg := strings.TrimSpace(e.Error)
		if msg == "" {
			msg = strings.TrimSpace(string(b))
		}
		if resp.StatusCode == http.StatusUnauthorized {
			return errors.New("Workshop refused BMO_WORKSHOP_KEY; check it matches WORKSHOP_KEY_BMO in Workshop's settings")
		}
		return fmt.Errorf("Workshop: %s", msg)
	}
	if out != nil && len(b) > 0 {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (h *workshopHost) postJSON(ctx context.Context, path string, in, out any) error {
	b, _ := json.Marshal(in)
	return h.call(ctx, http.MethodPost, path, bytes.NewReader(b), "application/json", out)
}

// request is the Workshop workspace for one run.
func (h *workshopHost) request(p PlaceRequest) map[string]any {
	r := p.Run
	envMap := map[string]string{"BMO_WAIT_PROJECT": "1"}
	for _, e := range append(append([]string{}, p.Env...), requestEnv(p.GPU, p.Order)...) {
		if k, v, ok := strings.Cut(e, "="); ok {
			envMap[k] = v
		}
	}
	gpu := p.GPU
	if gpu == "" {
		gpu = wsGPUNone
	}
	// Workshop ends the workspace a little after B.M.O's own time limit, in
	// case B.M.O is down when the run should end.
	life := h.cfg.MaxLife
	if life <= 0 {
		life = 4 * time.Hour
	}
	hours := math.Ceil((life+15*time.Minute).Hours()*10) / 10
	req := map[string]any{
		"title":     "B.M.O: " + r.Label + " (" + r.ID + ")",
		"image":     h.cfg.RunnerImage,
		"cpus":      r.CPUs,
		"memory_mb": r.MemoryMB,
		wsGPU:       gpu,
		"keep":      true,
		"hours":     hours,
		"minutes":   15, // for the setup: starting the runner
		// Off: Workshop reaches the ports through exec, and a Godot test
		// needs nothing from the network once the project is copied in.
		"network": false,
		"ports":   []int{runnerPort, vncPort},
		"env":     envMap,
		// The runner's output goes to the container log, which Workshop keeps.
		"setup": "bmo-runner &",
	}
	if gpu == wsGPUAuto && len(p.Order) > 0 {
		req[wsGPUOrder] = p.Order
	}
	if p.CPUNode != "" {
		req[wsCPUNode] = p.CPUNode
	}
	return req
}

func (h *workshopHost) Place(ctx context.Context, p PlaceRequest) (Placed, error) {
	r, src, made, phase := p.Run, p.Src, p.Made, p.Phase
	var d wsDetail
	phase("asking Workshop")
	if err := h.postJSON(ctx, "/api/runs", h.request(p), &d); err != nil {
		return Placed{}, err
	}
	id := d.Run.ID
	if id == "" {
		return Placed{}, errors.New("Workshop answered without a run id")
	}
	made(id)
	// Wait for the workspace: Workshop may queue it until there is room.
	for {
		switch d.Run.State {
		case "ready", "paused":
			goto ready
		case "held", "queued":
			phase("waiting in Workshop's queue" + noteSuffix(d.Run.Note))
		case "starting", "running":
			phase("starting in Workshop" + noteSuffix(d.Run.Note))
		default:
			return Placed{}, fmt.Errorf("Workshop ended the run (%s): %s%s", d.Run.State, firstNonEmpty(d.Run.Error, d.Run.Note), lastLines(d.LogTail, 6))
		}
		if err := h.call(ctx, http.MethodGet, "/api/runs/"+id+"?wait=10", nil, "", &d); err != nil {
			return Placed{}, err
		}
		if err := ctx.Err(); err != nil {
			return Placed{}, err
		}
	}
ready:
	pick := d.Run.pick()
	placed := Placed{Handle: id, GPU: pick.GPU, GPUReason: pick.GPUReason, Node: pick.Node}
	if p.Chosen != nil {
		if err := p.Chosen(placed); err != nil {
			return placed, err
		}
	}
	// The go-ahead file also carries the settings for the GPU Workshop
	// picked, which B.M.O only knows now; the runner reads them.
	script := "touch /work/.bmo-go"
	if lines := goEnv(pick.GPU); len(lines) > 0 {
		script = "printf '%s\\n' " + shellWords(lines) + " > /work/.bmo-go"
	}
	if src != "" {
		phase("copying")
		n, err := h.upload(ctx, id, r.ID, src)
		if err != nil {
			return Placed{}, err
		}
		if n > 999 {
			return Placed{}, errors.New("the project is too big to copy into Workshop")
		}
		// The pieces are numbered 000, 001, ... so the glob keeps their order.
		script = "set -e; cat /work/.bmo/project.tgz.* | tar -xzf - -C /work; rm -rf /work/.bmo; " + script
	}
	var res struct {
		ExitCode int    `json:"exit_code"`
		Output   string `json:"output"`
		TimedOut bool   `json:"timed_out"`
	}
	if err := h.postJSON(ctx, "/api/runs/"+id+"/exec", map[string]any{"command": script, "timeout_seconds": 600}, &res); err != nil {
		return Placed{}, fmt.Errorf("unpack the project in Workshop: %w", err)
	}
	if res.ExitCode != 0 || res.TimedOut {
		return Placed{}, fmt.Errorf("unpacking the project in Workshop failed (exit %d): %s", res.ExitCode, lastLines(res.Output, 6))
	}
	port := h.base + "/api/runs/" + url.PathEscape(id) + "/port/"
	placed.RunnerURL, placed.VNCURL = fmt.Sprintf("%s%d", port, runnerPort), fmt.Sprintf("%s%d", port, vncPort)
	return placed, nil
}

// upload sends the project as a .tar.gz in pieces of projectChunk, so a big
// game goes in no matter Workshop's per-file limit. It returns the pieces.
func (h *workshopHost) upload(ctx context.Context, wsID, runID, src string) (int, error) {
	tgz := filepath.Join(filepath.Dir(src), "project.tgz")
	f, err := os.Create(tgz)
	if err != nil {
		return 0, err
	}
	defer os.Remove(tgz)
	zw := gzip.NewWriter(f)
	if err := tarDir(src, "project", zw); err != nil {
		f.Close()
		return 0, err
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return 0, err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		f.Close()
		return 0, err
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && h.cfg.MaxProjectMB > 0 && st.Size() > h.cfg.MaxProjectMB<<20 {
		return 0, fmt.Errorf("the project is %d MB packed, over BMO_MAX_PROJECT_MB (%d)", st.Size()>>20, h.cfg.MaxProjectMB)
	}
	buf := make([]byte, projectChunk)
	n := 0
	for {
		k, err := io.ReadFull(f, buf)
		if k > 0 {
			p := fmt.Sprintf("/api/runs/%s/files?path=%s", url.PathEscape(wsID), url.QueryEscape(fmt.Sprintf(".bmo/project.tgz.%03d", n)))
			if err := h.call(ctx, http.MethodPut, p, bytes.NewReader(buf[:k]), "application/octet-stream", nil); err != nil {
				return 0, fmt.Errorf("copy the project into Workshop: %w", err)
			}
			n++
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	return n, nil
}

func (h *workshopHost) get(ctx context.Context, id string) (wsDetail, error) {
	var d wsDetail
	err := h.call(ctx, http.MethodGet, "/api/runs/"+url.PathEscape(id), nil, "", &d)
	return d, err
}

func (h *workshopHost) Alive(ctx context.Context, id string) (bool, string) {
	d, err := h.get(ctx, id)
	if err != nil {
		return true, "" // Workshop may be restarting; look again later
	}
	switch d.Run.State {
	case "ready", "paused", "starting", "running":
		return true, ""
	}
	return false, fmt.Sprintf("Workshop ended the run (%s)%s", d.Run.State, noteSuffix(firstNonEmpty(d.Run.Error, d.Run.Note)))
}

func (h *workshopHost) Usage(ctx context.Context, id string) (float64, float64, bool) {
	d, err := h.get(ctx, id)
	if err != nil || d.Run.MemoryMBNow == 0 {
		return 0, 0, false
	}
	return d.Run.CoresNow, d.Run.MemoryMBNow, true
}

func (h *workshopHost) Remove(ctx context.Context, id string) {
	_ = h.call(ctx, http.MethodPost, "/api/runs/"+url.PathEscape(id)+"/cancel", nil, "", nil)
}

// Sweep closes every B.M.O workspace Workshop still has open: after a
// restart no run of B.M.O's can report back. The bmo key sees only its own.
func (h *workshopHost) Sweep(ctx context.Context) {
	var out struct {
		Runs []wsRun `json:"runs"`
	}
	if err := h.call(ctx, http.MethodGet, "/api/runs?limit=500", nil, "", &out); err != nil {
		return
	}
	for _, r := range out.Runs {
		switch r.State {
		case "held", "queued", "starting", "running", "ready", "paused":
			h.Remove(ctx, r.ID)
		}
	}
}

// GPUs asks Workshop which GPUs there are and which are free. Workshops
// without the list answer 404; then ok is false.
func (h *workshopHost) GPUs(ctx context.Context) ([]wsGPUInfo, bool) {
	var out wsGPUList
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := h.call(ctx, http.MethodGet, wsGPUsPath, nil, "", &out); err != nil {
		return nil, false
	}
	return out.GPUs, true
}

func firstSet(xs ...string) string {
	for _, x := range xs {
		if x != "" {
			return x
		}
	}
	return ""
}

// shellWords quotes each word for sh. The words come from B.M.O's own code.
func shellWords(ws []string) string {
	q := make([]string, len(ws))
	for i, w := range ws {
		q[i] = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
	}
	return strings.Join(q, " ")
}

func noteSuffix(s string) string {
	if s = strings.TrimSpace(s); s == "" {
		return ""
	}
	return ": " + s
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return "no reason given"
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	out := strings.TrimSpace(strings.Join(lines, "\n"))
	if out == "" {
		return ""
	}
	return "\n" + out
}
