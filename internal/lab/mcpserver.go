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
			"capabilities":    map[string]any{"tools": map[string]any{"listChanged": false}, "prompts": map[string]any{"listChanged": false}},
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
		return result(q.ID, map[string]any{"prompts": []any{map[string]any{
			"name": "playtest", "title": "Playtest a game",
			"description": "Play a Godot game in B.M.O like a first-time player and file playtester notes: cramped spots, looks bad, died too fast, glitches, broken buttons, animations and health math.",
			"arguments":   []any{map[string]any{"name": "goals", "description": "What to try, one goal a line, e.g. \"get through the first room\\nopen the shop and buy something\"", "required": false}},
		}, map[string]any{
			"name": "write_playtest", "title": "Write playtests for B.M.O",
			"description": "For the agent building a game: write bmo/tests/*.gd scripts that B.M.O runs on every playtest, with the bot API and the [bmo] events.",
			"arguments":   []any{map[string]any{"name": "what", "description": "What the tests should check, e.g. \"the shop, the first boss, the pause menu\"", "required": false}},
		}}})
	case "prompts/get":
		var p struct {
			Name      string            `json:"name"`
			Arguments map[string]string `json:"arguments"`
		}
		_ = json.Unmarshal(q.Params, &p)
		var text, desc string
		switch p.Name {
		case "playtest":
			text, desc = PlaytestPrompt(clip(p.Arguments["goals"], 4000)), "Playtest a game"
		case "write_playtest":
			text, desc = WritePlaytestPrompt(clip(p.Arguments["what"], 4000)), "Write playtests for B.M.O"
		default:
			return rpcErr(q.ID, mcp.CodeInvalidParams, "no prompt named "+p.Name)
		}
		return result(q.ID, map[string]any{
			"description": desc,
			"messages":    []any{map[string]any{"role": "user", "content": map[string]any{"type": "text", "text": text}}},
		})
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
	ID        string  `json:"run_id"`
	Label     string  `json:"label"`
	State     string  `json:"state"`
	Phase     string  `json:"phase,omitempty"`
	Error     string  `json:"error,omitempty"`
	By        string  `json:"started_by"`
	Repo      string  `json:"repo,omitempty"`
	Ref       string  `json:"ref,omitempty"`
	GPU       string  `json:"gpu"` // "cpu", a kind, or node/kind
	Renderer  string  `json:"renderer"`
	GPUReason string  `json:"gpu_reason,omitempty"`
	Moved     string  `json:"moved,omitempty"`
	Errors    int     `json:"errors"`
	Warnings  int     `json:"warnings"`
	Steps     int     `json:"steps"`
	AvgFPS    float64 `json:"avg_fps"`
	MinFPS    float64 `json:"min_fps"`
	Hardware  string  `json:"hardware"`
	Dashboard string  `json:"dashboard"`
}

func (s *MCPServer) view(r store.Run) runView {
	return runView{ID: r.ID, Label: r.Label, State: r.Status, Phase: r.Phase, Error: r.Error, By: r.By, Repo: r.Repo, Ref: r.Ref,
		GPU: strings.ToLower(where(r)), Renderer: rendererText(r), GPUReason: r.GPUReason, Moved: r.Moved,
		Errors: r.Errors, Warnings: r.Warnings, Steps: r.Steps, AvgFPS: round1(r.AvgFPS), MinFPS: round1(r.MinFPS), Hardware: hardware(r), Dashboard: s.dashLink(r.ID)}
}

// rendererText is what Godot draws with, from its log, or a guess until
// the game has started.
func rendererText(r store.Run) string {
	if r.Renderer != "" {
		return r.Renderer
	}
	if r.GPU == "" {
		return "cpu (software rendering; Godot hasn't said yet)"
	}
	return "not known yet (the game hasn't started)"
}

// gpuReport is the GPU part of bmo_run_report.
func gpuReport(r store.Run, rule GPURule) (map[string]any, []string) {
	g := map[string]any{"gpu": strings.ToLower(where(r)), "renderer": rendererText(r), "gpu_reason": r.GPUReason}
	if r.Node != "" {
		g["node"] = r.Node
	}
	mode := r.GPUMode
	switch mode {
	case "":
		mode = "cpu first"
		if r.GPUOrder != "" {
			mode += ", then the first free GPU of " + r.GPUOrder
		}
	case "auto":
		mode = "first free GPU of " + r.GPUOrder
	}
	g["asked"] = mode
	esc := map[string]any{}
	if r.Moved != "" {
		esc["moved"] = r.Moved
		esc["moved_at"] = r.MovedAt
	}
	if r.GPUNote != "" {
		esc["last"] = r.GPUNote
	}
	if r.GPUMode == "" && r.GPUOrder != "" && r.Moved == "" {
		esc["rule"] = fmt.Sprintf("moves once the game has run %s, if over the next %s it averages %g%% or more of its cores or under %g FPS", rule.Settle, rule.Window, rule.MaxedShare*100, rule.MinFPS)
	}
	if len(esc) > 0 {
		g["escalation"] = esc
	}
	var hints []string
	if isCompat(r.Renderer) {
		hints = append(hints, compatHint)
	} else if r.GPU != "" && isSoftware(r.Renderer) {
		hints = append(hints, "The run is on "+where(r)+" but Godot drew with "+r.Renderer+": the card isn't reaching the run (see docs/gpu.md).")
	}
	if gpuVendor(r.GPU) == "nvidia" {
		hints = append(hints, "Godot on the NVIDIA P4 is untested in B.M.O; trust the renderer line, not the GPU name.")
	}
	if r.GPU == "" {
		hints = append(hints, "Frame rates on the CPU come from software rendering and are much lower than on a real graphics card.")
	}
	return g, hints
}

func hardware(r store.Run) string {
	h := fmt.Sprintf("%s: %g cores, %d MB", r.Profile, r.CPUs, r.MemoryMB)
	if r.Profile == "" {
		h = fmt.Sprintf("%g cores, %d MB", r.CPUs, r.MemoryMB)
	}
	if r.FPSCap > 0 {
		h += fmt.Sprintf(", capped at %d FPS", r.FPSCap)
	}
	return h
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
		var cpus float64
		var mem int64
		var fpsCap int
		_ = json.Unmarshal(args["cpus"], &cpus)
		_ = json.Unmarshal(args["memory_mb"], &mem)
		_ = json.Unmarshal(args["fps_cap"], &fpsCap)
		var pt *PlaytestRequest
		if raw, ok := args["playtest"]; ok && string(raw) != "null" {
			pt = &PlaytestRequest{}
			if err := json.Unmarshal(raw, pt); err != nil {
				return errResult("playtest must be an object like {\"level\": \"advanced\"}")
			}
		}
		var gameArgs []string
		if raw, ok := args["args"]; ok && string(raw) != "null" {
			if err := json.Unmarshal(raw, &gameArgs); err != nil {
				return errResult("args must be a list of strings")
			}
		}
		var order []string
		if raw, ok := args["gpu_order"]; ok {
			if json.Unmarshal(raw, &order) != nil {
				var one string
				_ = json.Unmarshal(raw, &one)
				order = splitList(one)
			}
		}
		r, err := s.M.Start(StartRequest{Repo: getStr("repo"), Ref: getStr("ref"), Path: getStr("path"), Label: getStr("label"), GPU: getStr("gpu"), By: ss.client,
			Profile: getStr("profile"), CPUs: cpus, MemoryMB: mem, FPSCap: fpsCap, Playtest: pt, GPUOrder: order, CPUNode: getStr("cpu_node"),
			Build: getStr("build"), Exe: getStr("exe"), Args: gameArgs})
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
		if pt != nil {
			out["next"] = "The playtest starts once the run is ready. Call bmo_feedback in a minute or two to read what it found."
		} else if r.Status == "running" {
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
	case "bmo_playtest":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		var req PlaytestRequest
		_ = json.Unmarshal(rawArgs, &req)
		done, err := s.M.StartPlaytest(id, req, ss.client)
		if err != nil {
			return errResult("%v", err)
		}
		select {
		case <-done:
		case <-time.After(50 * time.Second):
		case <-ctx.Done():
		}
		return s.feedback(id, true)
	case "bmo_note":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		shot := true
		_ = json.Unmarshal(args["screenshot"], &shot)
		nt := store.Note{RunID: id, By: ss.client, Source: "agent", Kind: getStr("kind"), Text: getStr("text"), Where: getStr("where"), Severity: getStr("severity")}
		if _, ok := noteKind(strings.ToLower(nt.Kind)); !ok && nt.Kind != "" {
			return errResult("kind must be one of %s", kindNames())
		}
		if shot {
			nt.Shot = s.M.SnapShot(ctx, id, ss.client)
		}
		kept, added, err := s.M.AddNote(nt)
		if err != nil {
			return errResult("%v", err)
		}
		msg := "Noted."
		if !added {
			msg = "That note was already on the run; not filed twice."
		}
		return textResult(map[string]any{"note": kept, "message": msg, "dashboard": s.dashLink(id)})
	case "bmo_replay_test":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		var n int
		_ = json.Unmarshal(args["note"], &n)
		nt, ok := s.M.Note(id, n)
		if !ok {
			return errResult("run %s has no note %d; bmo_feedback lists them", id, n)
		}
		src, err := ReplayScript(nt)
		if err != nil {
			return errResult("%v", err)
		}
		return textResult(map[string]any{"file": "bmo/replays/" + ReplayName(nt), "script": src,
			"next": "Commit this file to the game. Every playtest plays it back and files the problem again while it's still there."})
	case "bmo_template":
		name := getStr("name")
		if name == "" {
			return textResult(map[string]any{"templates": templateList()})
		}
		tp, ok := Templates[name]
		if !ok {
			return errResult("no template %q; bmo_template without a name lists them", clip(name, 40))
		}
		return textResult(tp)
	case "bmo_vision_models":
		list, err := s.M.VisionModels(ctx)
		if err != nil {
			return errResult("%v", err)
		}
		return textResult(map[string]any{"models": list, "server": orDefault(s.M.cfg.VisionServer, "argos")})
	case "bmo_scan":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		res, err := s.M.Scan(ctx, id)
		if err != nil {
			return errResult("%v", err)
		}
		return textResult(res)
	case "bmo_fix_list":
		var id string
		_ = json.Unmarshal(args["plan_run"], &id)
		l, err := s.M.FixList(id)
		if err != nil {
			return errResult("%v", err)
		}
		return textResult(map[string]any{"fix_list": l.Markdown, "items": l.Items, "repo": l.Repo, "ref": l.Ref, "path": l.Path, "plan": l.Plan, "plan_run": l.PlanRun})
	case "bmo_plans":
		return textResult(map[string]any{"plans": s.M.Plans(), "runs": s.M.PlanRuns(20)})
	case "bmo_run_plan":
		var plan string
		o := RunOptions{By: "agent"}
		_ = json.Unmarshal(args["plan"], &plan)
		for k, v := range map[string]*string{"repo": &o.Repo, "ref": &o.Ref, "path": &o.Path, "build": &o.Build, "todo": &o.Todo, "goal": &o.Goal} {
			_ = json.Unmarshal(args[k], v)
		}
		f, err := s.M.RunPlan(plan, o)
		if err != nil {
			return errResult("%v", err)
		}
		return textResult(map[string]any{"plan_run": f.ID, "state": f.Result, "next": "It starts when the server is free. bmo_plans shows the result."})
	case "bmo_todo_help":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		var goal, todo string
		_ = json.Unmarshal(args["goal"], &goal)
		_ = json.Unmarshal(args["todo"], &todo)
		res, err := s.M.TodoHelp(ctx, id, goal, todo)
		if err != nil {
			return errResult("%v", err)
		}
		return textResult(res)
	case "bmo_todo_to_test":
		var todo, name string
		_ = json.Unmarshal(args["todo"], &todo)
		_ = json.Unmarshal(args["name"], &name)
		src, err := TodoScript(todo, name)
		if err != nil {
			return errResult("%v", err)
		}
		return textResult(map[string]any{"file": "bmo/tests/" + TestName(name), "script": src,
			"next": "Commit this file to the game. Every playtest runs it on a fresh start and files a note when a step fails."})
	case "bmo_feedback":
		id, err := s.runFor(ss, args)
		if err != nil {
			return errResult("%v", err)
		}
		return s.feedback(id, false)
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
	gpu, hints := gpuReport(r, s.M.cfg.GPURule)
	return textResult(map[string]any{
		"run":        s.view(r),
		"gpu":        gpu["gpu"],
		"renderer":   gpu["renderer"],
		"gpu_reason": gpu["gpu_reason"],
		"gpu_detail": gpu,
		"hints":      hints,
		"frame_rate": map[string]any{"avg_fps": round1(r.AvgFPS), "min_fps": round1(r.MinFPS), "slowest_process_ms": round1(r.MaxProcMS), "samples": r.Samples, "note": "from the B.M.O probe, twice a second while the game runs; the first second of each launch is left out"},
		"cpu_and_memory": map[string]any{"limit_cores": r.CPUs, "avg_cores": round1(r.AvgCores), "peak_cores": round1(r.MaxCores),
			"limit_mb": r.MemoryMB, "peak_mb": round1(r.MaxMemMB), "note": "the whole run container (Godot, its virtual screen and the MCP bridge), read every 2 s"},
		"problems":        lines,
		"playtest_notes":  noteCounts(s.M, id),
		"failed_calls":    failed,
		"calls":           calls,
		"screenshots":     r.Shots,
		"screenshot_urls": shotURLs(s.PublicURL, id, r.Shots),
	})
}

// feedback is the run's notes grouped by kind, with the latest playtest.
func (s *MCPServer) feedback(id string, afterPlaytest bool) json.RawMessage {
	if _, err := s.M.db.GetRun(id); err != nil {
		return errResult("no run %s", id)
	}
	notes, _ := s.M.db.Notes(id)
	groups := map[string][]string{}
	for _, n := range notes {
		line := fmt.Sprintf("#%d [%s] %s", n.N, n.Severity, n.Text)
		if !n.Verified {
			line = fmt.Sprintf("#%d [%s, unverified] %s", n.N, n.Severity, n.Text)
		}
		if n.Repro != "" {
			line += " (replayable: bmo_replay_test)"
		}
		if n.Where != "" {
			line += " (at " + n.Where + ")"
		}
		line += " · " + n.By
		if n.Video > 0 {
			line += fmt.Sprintf(" · tagged at %s in video %s/api/runs/%s/videos/%d", clock(n.VideoAt), strings.TrimRight(s.PublicURL, "/"), id, n.Video)
		}
		if n.Shot > 0 {
			line += fmt.Sprintf(" · screenshot %s/api/runs/%s/shots/%d", strings.TrimRight(s.PublicURL, "/"), id, n.Shot)
		}
		groups[n.Kind] = append(groups[n.Kind], line)
	}
	byKind := []map[string]any{}
	for _, k := range NoteKinds {
		if len(groups[k.Name]) > 0 {
			byKind = append(byKind, map[string]any{"kind": k.Name, "label": k.Label, "notes": groups[k.Name]})
		}
	}
	out := map[string]any{"run_id": id, "notes": len(notes), "by_kind": byKind, "dashboard": s.dashLink(id)}
	if ch := s.M.Challenges(id); len(ch) > 0 {
		out["challenges"] = challengeLines(ch)
	}
	if c, ok := s.M.Compare(id); ok {
		out["since_last_run"] = map[string]any{"previous_run": c.Previous, "new_notes": c.New, "gone": c.Gone}
	}
	if p, ok := s.M.PlaytestOf(id); ok {
		out["playtest"] = p
		if afterPlaytest {
			switch p.State {
			case "running":
				out["next"] = "The playtest is still going. Call bmo_feedback in a little while to see the rest."
			default:
				out["next"] = "Now play the game yourself (take_screenshot, simulate_input) and file what you find with bmo_note."
			}
		}
	}
	return textResult(out)
}

func noteCounts(m *Manager, id string) map[string]int {
	notes, _ := m.db.Notes(id)
	out := map[string]int{}
	for _, n := range notes {
		out[n.Kind]++
	}
	return out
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

// clock writes seconds as m:ss.
func clock(sec float64) string {
	t := int(sec + 0.5)
	return fmt.Sprintf("%d:%02d", t/60, t%60)
}
