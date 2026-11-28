package lab

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/store"
)

// MCPServer is the shared MCP endpoint (streamable HTTP, JSON answers).
type MCPServer struct {
	M         *Manager
	PublicURL string

	mu       sync.Mutex
	sessions map[string]*session
}

type session struct {
	client  string
	current string
	seen    time.Time
}

func (s *MCPServer) session(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sessions == nil {
		s.sessions = map[string]*session{}
	}
	// Forget sessions quiet for a day.
	for k, v := range s.sessions {
		if time.Since(v.seen) > 24*time.Hour {
			delete(s.sessions, k)
		}
	}
	ss := s.sessions[id]
	if ss == nil {
		ss = &session{client: "agent"}
		s.sessions[id] = ss
	}
	ss.seen = time.Now()
	return ss
}

func newSessionID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ServeHTTP handles POST (requests), GET (no server stream: 405) and
// DELETE (end session).
func (s *MCPServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodPost:
	case http.MethodDelete:
		s.mu.Lock()
		delete(s.sessions, r.Header.Get("Mcp-Session-Id"))
		s.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	default:
		w.Header().Set("Allow", "POST, DELETE")
		http.Error(w, "B.M.O answers MCP requests over POST; it has no server-sent stream", http.StatusMethodNotAllowed)
		return
	}
	var raw json.RawMessage
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&raw); err != nil {
		writeRPC(w, mcp.Response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcp.Error{Code: mcp.CodeParse, Message: "parse error"}})
		return
	}
	sid := r.Header.Get("Mcp-Session-Id")
	batch := len(raw) > 0 && raw[0] == '['
	var reqs []mcp.Request
	if batch {
		if err := json.Unmarshal(raw, &reqs); err != nil {
			writeRPC(w, mcp.Response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcp.Error{Code: mcp.CodeInvalidRequest, Message: "invalid batch"}})
			return
		}
	} else {
		var one mcp.Request
		if err := json.Unmarshal(raw, &one); err != nil {
			writeRPC(w, mcp.Response{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &mcp.Error{Code: mcp.CodeInvalidRequest, Message: "invalid request"}})
			return
		}
		reqs = []mcp.Request{one}
	}
	for _, q := range reqs {
		if q.Method == "initialize" && sid == "" {
			sid = newSessionID()
		}
	}
	if sid == "" {
		sid = "anonymous"
	}
	w.Header().Set("Mcp-Session-Id", sid)
	ss := s.session(sid)
	var out []mcp.Response
	for _, q := range reqs {
		resp, ok := s.handle(r.Context(), ss, q)
		if ok {
			out = append(out, resp)
		}
	}
	if len(out) == 0 {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if batch {
		_ = json.NewEncoder(w).Encode(out)
		return
	}
	_ = json.NewEncoder(w).Encode(out[0])
}

func writeRPC(w http.ResponseWriter, resp mcp.Response) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func result(id json.RawMessage, v any) (mcp.Response, bool) {
	b, _ := json.Marshal(v)
	return mcp.Response{JSONRPC: "2.0", ID: id, Result: b}, true
}

func rpcErr(id json.RawMessage, code int, msg string) (mcp.Response, bool) {
	return mcp.Response{JSONRPC: "2.0", ID: id, Error: &mcp.Error{Code: code, Message: msg}}, true
}

func (s *MCPServer) handle(ctx context.Context, ss *session, q mcp.Request) (mcp.Response, bool) {
	if len(q.ID) == 0 {
		return mcp.Response{}, false // a notification
	}
	switch q.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
			ClientInfo      struct {
				Name string `json:"name"`
			} `json:"clientInfo"`
		}
		_ = json.Unmarshal(q.Params, &p)
		if p.ClientInfo.Name != "" {
			ss.client = clip(p.ClientInfo.Name, 60)
		}
		version := mcp.ProtocolVersion
		switch p.ProtocolVersion {
		case "2024-11-05", "2025-03-26", "2025-06-18":
			version = p.ProtocolVersion
		}
		return result(q.ID, map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":      map[string]string{"name": "bmo", "title": "B.M.O Godot test lab", "version": "0.1.0"},
			"instructions":    Instructions,
		})
	case "ping":
		return result(q.ID, map[string]any{})
	case "tools/list":
		return result(q.ID, map[string]any{"tools": AgentTools(s.M.RuntimeTools())})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(q.Params, &p); err != nil || p.Name == "" {
			return rpcErr(q.ID, mcp.CodeInvalidParams, "tools/call needs a name")
		}
		res := s.call(ctx, ss, p.Name, p.Arguments)
		return mcp.Response{JSONRPC: "2.0", ID: q.ID, Result: res}, true
	case "resources/list":
		return result(q.ID, map[string]any{"resources": []any{}})
	case "prompts/list":
		return result(q.ID, map[string]any{"prompts": []any{}})
	}
	return rpcErr(q.ID, mcp.CodeMethodNotFound, "method not found: "+q.Method)
}

func asJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func errResult(format string, a ...any) json.RawMessage {
	return asJSON(mcp.ErrorResult(fmt.Sprintf(format, a...)))
}

func textResult(v any) json.RawMessage {
	b, _ := json.MarshalIndent(v, "", " ")
	res := mcp.TextResult(string(b))
	res.StructuredContent = asJSON(v)
	return asJSON(res)
}

func (s *MCPServer) dashLink(id string) string {
	return strings.TrimRight(s.PublicURL, "/") + "/#/runs/" + id
}

type runView struct {
	ID        string     `json:"run_id"`
	Label     string     `json:"label"`
	State     string     `json:"state"`
	Phase     string     `json:"phase,omitempty"`
	Error     string     `json:"error,omitempty"`
	By        string     `json:"started_by"`
	Repo      string     `json:"repo,omitempty"`
	Ref       string     `json:"ref,omitempty"`
	GPU       string     `json:"renderer"`
	Errors    int        `json:"errors"`
	Warnings  int        `json:"warnings"`
	Steps     int        `json:"steps"`
	AvgFPS    float64    `json:"avg_fps"`
	MinFPS    float64    `json:"min_fps"`
	Resources *Resources `json:"resources,omitempty"`
	Dashboard string     `json:"dashboard"`
}

func (s *MCPServer) view(r store.Run) runView {
	v := runView{ID: r.ID, Label: r.Label, State: r.Status, Phase: r.Phase, Error: r.Error, By: r.By, Repo: r.Repo, Ref: r.Ref, GPU: s.M.Renderer(r.GPU),
		Errors: r.Errors, Warnings: r.Warnings, Steps: r.Steps, AvgFPS: round1(r.AvgFPS), MinFPS: round1(r.MinFPS), Dashboard: s.dashLink(r.ID)}
	if res, ok := s.M.Resources(r.ID); ok {
		res.Events = nil
		v.Resources = &res
	}
	return v
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

func (s *MCPServer) runFor(ss *session, args map[string]json.RawMessage) (string, error) {
	var id string
	if raw, ok := args["run_id"]; ok {
		_ = json.Unmarshal(raw, &id)
	}
	if id == "" {
		id = ss.current
	}
	if id == "" {
		return "", fmt.Errorf("you have no current run; call bmo_start_run first (or bmo_use_run with a run id)")
	}
	return id, nil
}

func (s *MCPServer) call(ctx context.Context, ss *session, name string, rawArgs json.RawMessage) json.RawMessage {
	args := map[string]json.RawMessage{}
	if len(rawArgs) > 0 && string(rawArgs) != "null" {
		if err := json.Unmarshal(rawArgs, &args); err != nil {
			return errResult("arguments must be an object")
		}
	}
	getStr := func(k string) string {
		var v string
		_ = json.Unmarshal(args[k], &v)
		return strings.TrimSpace(v)
	}
	switch name {
	case "bmo_start_run":
		r, err := s.M.Start(StartRequest{Repo: getStr("repo"), Ref: getStr("ref"), Path: getStr("path"), Label: getStr("label"), GPU: getStr("gpu"), By: ss.client})
		if err != nil {
			return errResult("%v", err)
		}
		ss.current = r.ID
		r, err = s.M.WaitReady(ctx, r.ID, 45*time.Second)
		if err != nil {
			return errResult("%v", err)
		}
		v := s.view(r)
		out := map[string]any{"run": v}
		if r.Status == "running" {
			out["next"] = "Call run_project (profiling: true to measure frame rate), then take_screenshot."
		} else {
			out["next"] = "Still " + r.Phase + ". Call any runtime tool; it waits for the run to be ready."
		}
		return textResult(out)
	case "bmo_list_runs":
		var activeOnly bool
		_ = json.Unmarshal(args["active"], &activeOnly)
		runs, err := s.M.db.ListRuns(30)
		if err != nil {
			return errResult("%v", err)
		}
		views := []runView{}
		for _, r := range runs {
			if activeOnly && !r.Active() {
				continue
			}
			views = append(views, s.view(r))
		}
		return textResult(map[string]any{"runs": views, "current": ss.current})
	case "bmo_use_run":
		id := getStr("run_id")
		r, err := s.M.db.GetRun(id)
		if err != nil {
			return errResult("no run %s", id)
		}
		if !r.Active() {
			return errResult("run %s has ended (%s); start a new one", id, r.Status)
		}
		ss.current = id
		return textResult(map[string]any{"run": s.view(r)})
	case "bmo_run_report":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		return s.report(id)
	case "bmo_compute":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		var off bool
		_ = json.Unmarshal(args["off"], &off)
		started := time.Now()
		r, notes, err := s.M.Compute(ctx, id, !off)
		if err != nil {
			return errResult("%v", err)
		}
		head := ComputeQuote
		if off {
			head = "BMO: overdrive off."
		}
		v := map[string]any{"run": s.view(r), "notes": notes}
		b, _ := json.MarshalIndent(v, "", " ")
		res := mcp.TextResult(head + "\n\n" + string(b))
		res.StructuredContent = asJSON(v)
		out := asJSON(res)
		s.M.record(id, ss.client, "bmo_compute", rawArgs, out, time.Since(started), nil)
		return out
	case "bmo_stop_run":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		r, err := s.M.Stop(id, "stopped by "+ss.client)
		if err != nil {
			return errResult("%v", err)
		}
		if ss.current == id {
			ss.current = ""
		}
		return textResult(map[string]any{"run": s.view(r)})
	}
	// A runtime tool, passed through to the run.
	known := false
	for _, t := range s.M.RuntimeTools() {
		if t.Name == name {
			known = true
			break
		}
	}
	if !known {
		return errResult("no tool named %s", name)
	}
	id, err := s.runFor(ss, args)
	if err != nil {
		return errResult("%v", err)
	}
	delete(args, "run_id")
	delete(args, "projectPath")
	res, err := s.M.Call(ctx, id, name, asJSON(args), ss.client)
	if err != nil {
		return errResult("%v", err)
	}
	return res
}

func (s *MCPServer) report(id string) json.RawMessage {
	r, err := s.M.db.GetRun(id)
	if err != nil {
		return errResult("no run %s", id)
	}
	problems, _ := s.M.db.Logs(id, 0, "warning", 40)
	lines := []string{}
	for _, l := range problems {
		lines = append(lines, fmt.Sprintf("[%s %s] %s", l.Src, l.Level, l.Text))
	}
	steps, _ := s.M.db.Steps(id)
	tools := map[string]int{}
	failed := []string{}
	for _, st := range steps {
		tools[st.Tool]++
		if !st.OK {
			failed = append(failed, fmt.Sprintf("#%d %s: %s", st.N, st.Tool, clip(st.Summary, 200)))
		}
	}
	names := make([]string, 0, len(tools))
	for k := range tools {
		names = append(names, k)
	}
	sort.Strings(names)
	calls := []string{}
	for _, k := range names {
		calls = append(calls, fmt.Sprintf("%s x%d", k, tools[k]))
	}
	hints := []string{}
	if res, ok := s.M.Resources(id); ok {
		switch {
		case res.State == "maxed" && r.GPU == "" && res.AutoGPU:
			hints = append(hints, "Maxed out at the normal cap on the CPU: B.M.O moves the run to the GPU if it stays that way.")
		case res.State == "maxed" && !res.Overdrive:
			hints = append(hints, "Maxed out at the normal cap. If the game is meant to run on a typical player's PC, that is a finding; bmo_compute gives it overdrive to keep testing.")
		}
	}
	if r.GPU != "" {
		// The latest "Using Device" line tells what Godot really draws with.
		all, _ := s.M.db.Logs(id, 0, "", 5000)
		device := ""
		for _, l := range all {
			if strings.Contains(l.Text, "Using Device") {
				device = l.Text
			}
		}
		if strings.Contains(device, "llvmpipe") {
			hints = append(hints, "This game uses Godot's Compatibility (OpenGL) renderer, which still draws on the CPU in B.M.O even on a GPU run; only Vulkan (Forward+ or Mobile) games use the GPU so far.")
		}
	}
	return textResult(map[string]any{
		"run":             s.view(r),
		"hints":           hints,
		"frame_rate":      map[string]any{"avg_fps": round1(r.AvgFPS), "min_fps": round1(r.MinFPS), "slowest_process_ms": round1(r.MaxProcMS), "samples": r.Samples, "note": "from the B.M.O probe, twice a second while the game runs; the first second of each launch is left out"},
		"problems":        lines,
		"failed_calls":    failed,
		"calls":           calls,
		"screenshots":     r.Shots,
		"screenshot_urls": shotURLs(s.PublicURL, id, r.Shots),
	})
}

func shotURLs(base, id string, n int) []string {
	out := []string{}
	start := 1
	if n > 5 {
		start = n - 4
	}
	for i := start; i <= n; i++ {
		out = append(out, fmt.Sprintf("%s/api/runs/%s/shots/%d", strings.TrimRight(base, "/"), id, i))
	}
	return out
}
