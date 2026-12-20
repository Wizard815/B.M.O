package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/wizard815/bmo/internal/mcp"
)

// Blocked tools make no sense in a run: the editor GUI is for people, and
// the run has exactly one project, which the runner picks.
var Blocked = map[string]string{
	"launch_editor":  "the Godot editor is not opened in a test run; watch the run in the B.M.O dashboard instead",
	"list_projects":  "a run holds one project; check_project describes it",
	"switch_project": "a run holds one project; start another run for another project",
}

// Caller runs one MCP tool.
type Caller interface {
	CallTool(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, error)
}

// Server is the runner's HTTP API on port 7070.
type Server struct {
	ProjectDir string
	Engine     string // for build runs: the engine that made the build
	Watcher    *Watcher
	Video      *Recorder // nil = no recordings

	mu      sync.Mutex
	state   string // preparing, importing, starting, ready, failed
	errText string
	tools   []mcp.Tool
	caller  Caller
	calls   sync.Mutex // one runtime call at a time, as the runtime itself does
}

// SetState records the runner's progress, shown on the dashboard.
func (s *Server) SetState(state, errText string) {
	s.mu.Lock()
	s.state, s.errText = state, errText
	s.mu.Unlock()
	if s.Watcher != nil {
		msg := "runner: " + state
		if errText != "" {
			msg += ": " + errText
		}
		s.Watcher.Note("runner", msg)
	}
}

// SetReady installs the MCP client and its tools.
func (s *Server) SetReady(c Caller, tools []mcp.Tool) {
	s.mu.Lock()
	s.caller, s.tools = c, tools
	s.mu.Unlock()
	s.SetState("ready", "")
}

// HasProjectPath reports whether a tool's input schema takes projectPath.
func HasProjectPath(t mcp.Tool) bool {
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	_ = json.Unmarshal(t.InputSchema, &schema)
	_, ok := schema.Properties["projectPath"]
	return ok
}

// ForceProject sets projectPath in args to dir, whatever the caller sent.
func ForceProject(args json.RawMessage, dir string) json.RawMessage {
	m := map[string]json.RawMessage{}
	if len(args) > 0 {
		_ = json.Unmarshal(args, &m)
	}
	p, _ := json.Marshal(dir)
	m["projectPath"] = p
	out, _ := json.Marshal(m)
	return out
}

// Handler returns the HTTP API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeJSON(w, map[string]any{"state": s.state, "error": s.errText, "tools": len(s.tools), "project": s.ProjectDir, "engine": s.Engine})
	})
	mux.HandleFunc("GET /tools", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		writeJSON(w, map[string]any{"tools": s.tools})
	})
	mux.HandleFunc("POST /call", s.call)
	mux.HandleFunc("GET /logs", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		lines, next := s.Watcher.Logs.After(after, 2000)
		writeJSON(w, map[string]any{"lines": lines, "next": next})
	})
	mux.HandleFunc("GET /perf", func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		samples, next := s.Watcher.Samples.After(after, 2000)
		writeJSON(w, map[string]any{"samples": samples, "next": next})
	})
	if s.Video != nil {
		s.Video.routes(mux)
	}
	return mux
}

func (s *Server) call(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		http.Error(w, "bad request: "+err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	caller, tools, state, errText := s.caller, s.tools, s.state, s.errText
	s.mu.Unlock()
	if why, ok := Blocked[req.Name]; ok {
		writeJSON(w, mcp.ErrorResult(why))
		return
	}
	if caller == nil {
		msg := "the run is not ready yet (" + state + ")"
		if errText != "" {
			msg = "the run failed to start: " + errText
		}
		writeJSON(w, mcp.ErrorResult(msg))
		return
	}
	var tool *mcp.Tool
	for i := range tools {
		if tools[i].Name == req.Name {
			tool = &tools[i]
		}
	}
	if tool == nil {
		if s.Engine != "" {
			writeJSON(w, mcp.ErrorResult(req.Name+" needs a Godot project; this run is an exported "+s.Engine+" build, played from outside: use run_project, take_screenshot, simulate_input (keys and screen positions), get_debug_output and stop_project"))
			return
		}
		writeJSON(w, mcp.ErrorResult("no tool named "+req.Name))
		return
	}
	args := req.Arguments
	if HasProjectPath(*tool) {
		args = ForceProject(args, s.ProjectDir)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	s.calls.Lock()
	res, err := caller.CallTool(ctx, req.Name, args)
	s.calls.Unlock()
	if err != nil {
		writeJSON(w, mcp.ErrorResult("tool call failed: "+err.Error()))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(res)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
