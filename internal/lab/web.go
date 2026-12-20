package lab

import (
	"archive/zip"
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

//go:embed page.html
var pageHTML []byte

// Web serves the dashboard, the API and the MCP endpoint behind one login.
type Web struct {
	M   *Manager
	MCP *MCPServer
	Cfg Config

	mu       sync.Mutex
	sessions map[string]time.Time
}

const cookieName = "bmo_session"

func eq(a, b string) bool {
	return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// access is what a request may do: "" none, "read", "full".
func (w *Web) access(r *http.Request) string {
	if w.Cfg.Open {
		return "full"
	}
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		t := strings.TrimPrefix(h, "Bearer ")
		switch {
		case eq(t, w.Cfg.Token):
			return "full"
		case eq(t, w.Cfg.ReadToken):
			return "read"
		}
		return ""
	}
	if c, err := r.Cookie(cookieName); err == nil {
		w.mu.Lock()
		exp, ok := w.sessions[c.Value]
		w.mu.Unlock()
		if ok && time.Now().Before(exp) {
			return "full"
		}
	}
	return ""
}

func (w *Web) need(level string, h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		a := w.access(r)
		if a == "" || (level == "full" && a != "full") {
			rw.Header().Set("WWW-Authenticate", `Bearer realm="bmo"`)
			http.Error(rw, "sign in first: send Authorization: Bearer <BMO_TOKEN>, or log in on the dashboard", http.StatusUnauthorized)
			return
		}
		h(rw, r)
	}
}

// Handler is every route.
func (w *Web) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		rw.Header().Set("Cache-Control", "no-store")
		_, _ = rw.Write(pageHTML)
	})
	mux.HandleFunc("GET /health", func(rw http.ResponseWriter, r *http.Request) { _, _ = rw.Write([]byte("ok\n")) })
	mux.HandleFunc("POST /login", w.login)
	mux.HandleFunc("POST /logout", func(rw http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie(cookieName); err == nil {
			w.mu.Lock()
			delete(w.sessions, c.Value)
			w.mu.Unlock()
		}
		http.SetCookie(rw, &http.Cookie{Name: cookieName, Value: "", Path: "/", MaxAge: -1})
		rw.WriteHeader(http.StatusNoContent)
	})
	mux.Handle("/mcp", w.need("full", w.MCP.ServeHTTP))

	mux.HandleFunc("GET /api/me", func(rw http.ResponseWriter, r *http.Request) {
		writeJSON(rw, map[string]any{"access": w.access(r), "open": w.Cfg.Open})
	})
	mux.HandleFunc("GET /api/info", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		writeJSON(rw, map[string]any{
			"runner_image": w.Cfg.RunnerImage, "godot": w.Cfg.GodotLabel, "max_runs": w.Cfg.MaxRuns,
			"active": len(w.M.ActiveIDs()), "gpu": w.Cfg.GPU, "max_life": w.Cfg.MaxLife.String(), "idle_life": w.Cfg.IdleLife.String(),
			"mcp_url": strings.TrimRight(w.Cfg.PublicURL, "/") + "/mcp", "tools": len(AgentTools(w.M.RuntimeTools())),
			"profiles": w.M.Profiles(), "budget": w.M.Budget(), "watch_model": w.M.cfg.WatchModel, "report_model": w.M.cfg.ReportModel, "helper_model": w.M.cfg.HelperModel, "repo_sources": w.M.RepoSources(), "fix_targets": w.M.FixTargets(),
			"gpu_order": w.M.cfg.GPUOrder, "cpu_node": w.Cfg.CPUNode, "gpus": w.M.GPUList(r.Context()),
		})
	}))
	mux.HandleFunc("GET /api/runs", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 500 {
			limit = 100
		}
		runs, err := w.M.db.ListRuns(limit)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		if runs == nil {
			runs = []store.Run{}
		}
		writeJSON(rw, map[string]any{"runs": runs})
	}))
	// An exported build to test (any engine): the .zip or .tar.gz as the raw
	// body, its file name in ?name=. Returns {"build": "upload:<id>"} for
	// POST /api/runs.
	mux.HandleFunc("POST /api/builds", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		switch ct := r.Header.Get("Content-Type"); ct {
		case "application/octet-stream", "application/zip", "application/gzip", "application/x-gzip", "application/x-tar":
		default:
			http.Error(rw, "send the archive as the body with Content-Type: application/octet-stream", http.StatusUnsupportedMediaType)
			return
		}
		id, n, err := w.M.SaveUpload(r.URL.Query().Get("name"), r.Body)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, map[string]any{"build": id, "bytes": n})
	}))
	mux.HandleFunc("POST /api/runs", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var req StartRequest
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<16)).Decode(&req); err != nil {
			http.Error(rw, "bad request", 400)
			return
		}
		req.By = "dashboard"
		run, err := w.M.Start(req)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, run)
	}))
	mux.HandleFunc("GET /api/runs/{id}", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		run, err := w.M.db.GetRun(id)
		if err != nil {
			http.Error(rw, "no such run", 404)
			return
		}
		steps, _ := w.M.db.Steps(id)
		if steps == nil {
			steps = []store.Step{}
		}
		writeJSON(rw, map[string]any{"run": run, "steps": steps, "live_view": run.Active() && run.VNCURL != ""})
	}))
	mux.HandleFunc("POST /api/runs/{id}/stop", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		run, err := w.M.Stop(r.PathValue("id"), "stopped from the dashboard")
		if err != nil {
			http.Error(rw, err.Error(), 404)
			return
		}
		writeJSON(rw, run)
	}))
	mux.HandleFunc("GET /api/runs/{id}/logs", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		lines, err := w.M.db.Logs(r.PathValue("id"), after, r.URL.Query().Get("level"), 2000)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		if lines == nil {
			lines = []store.LogLine{}
		}
		writeJSON(rw, map[string]any{"lines": lines})
	}))
	mux.HandleFunc("GET /api/runs/{id}/samples", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		samples, err := w.M.db.Samples(r.PathValue("id"), after, 20000)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		if samples == nil {
			samples = []store.Sample{}
		}
		writeJSON(rw, map[string]any{"samples": samples})
	}))
	mux.HandleFunc("GET /api/runs/{id}/usage", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		u, err := w.M.db.UsageAfter(r.PathValue("id"), after, 20000)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		if u == nil {
			u = []store.Usage{}
		}
		writeJSON(rw, map[string]any{"usage": u})
	}))
	mux.HandleFunc("GET /api/runs/{id}/shots/{n}", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.PathValue("n"))
		id := r.PathValue("id")
		if err != nil || n < 1 || strings.ContainsAny(id, "/\\.") {
			http.NotFound(rw, r)
			return
		}
		f, err := os.Open(w.M.ShotPath(id, n))
		if err != nil {
			http.NotFound(rw, r)
			return
		}
		defer f.Close()
		rw.Header().Set("Content-Type", "image/png")
		rw.Header().Set("Cache-Control", "private, max-age=86400")
		http.ServeContent(rw, r, "", time.Time{}, f)
	}))
	mux.HandleFunc("GET /api/runs/{id}/notes", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, err := w.M.db.GetRun(id); err != nil {
			http.Error(rw, "no such run", 404)
			return
		}
		notes, err := w.M.db.Notes(id)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		if notes == nil {
			notes = []store.Note{}
		}
		out := map[string]any{"notes": notes, "kinds": NoteKinds, "severities": Severities, "levels": PlaytestLevels, "presets": Presets, "todo_help": todoHelp}
		if c, ok := w.M.Compare(id); ok {
			out["compare"] = c
		}
		out["challenges"] = w.M.Challenges(id)
		out["pass_rate"] = w.M.passRate()
		if p, ok := w.M.PlaytestOf(id); ok {
			out["playtest"] = p
		}
		out["playtests"] = w.M.Playtests(id)
		writeJSON(rw, out)
	}))
	mux.HandleFunc("GET /api/runs/{id}/videos/{n}", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.PathValue("n"))
		id := r.PathValue("id")
		if err != nil || n < 1 || strings.ContainsAny(id, "/\\.") {
			http.NotFound(rw, r)
			return
		}
		f, err := os.Open(w.M.VideoPath(id, n))
		if err != nil {
			http.NotFound(rw, r)
			return
		}
		defer f.Close()
		rw.Header().Set("Content-Type", "video/mp4")
		rw.Header().Set("Cache-Control", "private, max-age=86400")
		http.ServeContent(rw, r, "", time.Time{}, f)
	}))
	mux.HandleFunc("POST /api/runs/{id}/notes", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			store.Note
			Screenshot bool `json:"screenshot"`
			// Frame: a PNG of the video at video_at, from the browser.
			Frame string `json:"frame"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 8<<20)).Decode(&in); err != nil {
			http.Error(rw, "bad request (a frame is 6 MB at most)", 400)
			return
		}
		nt := store.Note{RunID: r.PathValue("id"), By: "dashboard", Source: "person", Kind: in.Kind, Text: in.Text, Where: in.Where, Severity: in.Severity}
		if in.Video > 0 {
			if _, err := os.Stat(w.M.VideoPath(nt.RunID, in.Video)); err != nil || in.VideoAt < 0 || in.VideoAt > 4*3600 {
				http.Error(rw, "no such video on this run, or the time is outside it", 400)
				return
			}
			nt.Video, nt.VideoAt = in.Video, math.Round(in.VideoAt*10)/10
		}
		switch {
		case in.Frame != "":
			n, err := w.M.SaveFrame(nt.RunID, in.Frame)
			if err != nil {
				http.Error(rw, err.Error(), 400)
				return
			}
			nt.Shot = n
		case in.Screenshot:
			nt.Shot = w.M.SnapShot(r.Context(), nt.RunID, "dashboard")
		}
		kept, _, err := w.M.AddNote(nt)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, kept)
	}))
	mux.HandleFunc("GET /api/runs/{id}/notes/{n}/replay.gd", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("n"))
		nt, ok := w.M.Note(r.PathValue("id"), n)
		if !ok {
			http.NotFound(rw, r)
			return
		}
		src, err := ReplayScript(nt)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("Content-Disposition", `attachment; filename="`+ReplayName(nt)+`"`)
		_, _ = rw.Write([]byte(src))
	}))
	mux.HandleFunc("GET /api/runs/{id}/replays.zip", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		notes, err := w.M.db.Notes(id)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		files := ReplayFiles(notes)
		if len(files) == 0 {
			http.Error(rw, "no note on this run has recorded inputs to replay", 404)
			return
		}
		names := make([]string, 0, len(files))
		for k := range files {
			names = append(names, k)
		}
		sort.Strings(names)
		rw.Header().Set("Content-Type", "application/zip")
		rw.Header().Set("Content-Disposition", `attachment; filename="bmo-replays-`+safeName.ReplaceAllString(id, "_")+`.zip"`)
		zw := zip.NewWriter(rw)
		for _, k := range names {
			f, err := zw.Create("bmo/replays/" + k)
			if err != nil {
				return
			}
			_, _ = f.Write([]byte(files[k]))
		}
		_ = zw.Close()
	}))
	mux.HandleFunc("GET /api/templates", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		writeJSON(rw, templateList())
	}))
	mux.HandleFunc("GET /api/templates/{name}", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		t, ok := Templates[r.PathValue("name")]
		if !ok {
			http.NotFound(rw, r)
			return
		}
		rw.Header().Set("Content-Type", templateType(t.File))
		rw.Header().Set("Content-Disposition", `attachment; filename="`+t.File+`"`)
		_, _ = rw.Write([]byte(t.Body))
	}))
	mux.HandleFunc("GET /api/vision", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		if w.M.cfg.VisionURL == "" {
			writeJSON(rw, map[string]any{"enabled": false})
			return
		}
		list, _ := w.M.VisionModels(r.Context())
		writeJSON(rw, map[string]any{"enabled": true, "server": orDefault(w.M.cfg.VisionServer, "argos"), "models": list})
	}))
	mux.HandleFunc("GET /api/runs/{id}/scan", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		res, err := w.M.Scan(r.Context(), r.PathValue("id"))
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, res)
	}))
	mux.HandleFunc("POST /api/runs/{id}/todo-help", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Goal string `json:"goal"`
			Todo string `json:"todo"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<16)).Decode(&in); err != nil {
			http.Error(rw, "bad request", 400)
			return
		}
		res, err := w.M.TodoHelp(r.Context(), r.PathValue("id"), in.Goal, in.Todo)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, res)
	}))
	mux.HandleFunc("GET /api/repos", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		list, err := w.M.Repos(r.Context(), clip(r.URL.Query().Get("q"), 100))
		if err != nil {
			http.Error(rw, err.Error(), 502)
			return
		}
		if list == nil {
			list = []RepoInfo{}
		}
		writeJSON(rw, map[string]any{"repos": list, "sources": w.M.RepoSources()})
	}))
	mux.HandleFunc("GET /api/repos/branches", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		list, err := w.M.Branches(r.Context(), r.URL.Query().Get("repo"))
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, map[string]any{"branches": list})
	}))
	mux.HandleFunc("GET /api/repos/files", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		f, err := w.M.Files(r.Context(), r.URL.Query().Get("repo"), r.URL.Query().Get("ref"))
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, f)
	}))
	mux.HandleFunc("GET /api/plans", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		if limit <= 0 || limit > 300 {
			limit = 100
		}
		writeJSON(rw, map[string]any{"plans": w.M.Plans(), "runs": w.M.PlanRuns(limit), "watch_choices": WatchChoices,
			"busy": w.M.busyWhy(), "watch_model": w.M.cfg.WatchModel, "report_model": w.M.cfg.ReportModel, "helper_model": w.M.cfg.HelperModel, "fix_targets": w.M.FixTargets()})
	}))
	mux.HandleFunc("POST /api/plans", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var in Plan
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<18)).Decode(&in); err != nil {
			http.Error(rw, "bad request: "+err.Error(), 400)
			return
		}
		out, err := w.M.SavePlan(in)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, out)
	}))
	mux.HandleFunc("DELETE /api/plans/{id}", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		if !w.M.DeletePlan(r.PathValue("id")) {
			http.NotFound(rw, r)
			return
		}
		writeJSON(rw, map[string]any{"deleted": true})
	}))
	mux.HandleFunc("POST /api/plans/{id}/run", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var o RunOptions
		if r.ContentLength != 0 {
			if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<14)).Decode(&o); err != nil {
				http.Error(rw, "bad request: "+err.Error(), 400)
				return
			}
		}
		f, err := w.M.RunPlan(r.PathValue("id"), o)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, f)
	}))
	mux.HandleFunc("GET /api/repos/scan", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		s, err := w.M.ScanRepo(r.Context(), q.Get("repo"), q.Get("ref"), q.Get("path"))
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, s)
	}))
	mux.HandleFunc("POST /api/repos/todo-help", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var in struct{ Repo, Ref, Path, Goal, Todo string }
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<16)).Decode(&in); err != nil {
			http.Error(rw, "bad request", 400)
			return
		}
		h, err := w.M.RepoTodoHelp(r.Context(), in.Repo, in.Ref, in.Path, in.Goal, in.Todo)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, h)
	}))
	mux.HandleFunc("GET /api/plan-runs/{id}/fixes", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		l, err := w.M.FixList(r.PathValue("id"))
		if err != nil {
			http.Error(rw, err.Error(), 404)
			return
		}
		if r.URL.Query().Get("format") == "md" {
			rw.Header().Set("Content-Type", "text/markdown; charset=utf-8")
			_, _ = rw.Write([]byte(l.Markdown))
			return
		}
		writeJSON(rw, l)
	}))
	mux.HandleFunc("POST /api/plan-runs/{id}/send", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			To string `json:"to"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<12)).Decode(&in); err != nil || in.To == "" {
			http.Error(rw, `bad request: send {"to": "issue" or a target name}`, 400)
			return
		}
		where, err := w.M.SendFixes(r.Context(), r.PathValue("id"), in.To, "dashboard")
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		writeJSON(rw, map[string]any{"sent": where})
	}))
	mux.HandleFunc("GET /api/plan-runs/{id}", w.need("read", func(rw http.ResponseWriter, r *http.Request) {
		f, ok := w.M.PlanRunOf(r.PathValue("id"))
		if !ok {
			http.NotFound(rw, r)
			return
		}
		writeJSON(rw, f)
	}))
	mux.HandleFunc("POST /api/todo.gd", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Todo string `json:"todo"`
			Name string `json:"name"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<17)).Decode(&in); err != nil {
			http.Error(rw, "bad request", 400)
			return
		}
		src, err := TodoScript(in.Todo, in.Name)
		if err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
		rw.Header().Set("Content-Disposition", `attachment; filename="`+TestName(in.Name)+`"`)
		_, _ = rw.Write([]byte(src))
	}))
	mux.HandleFunc("POST /api/runs/{id}/notes/{n}/verify", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("n"))
		ok, err := w.M.db.VerifyNote(r.PathValue("id"), n)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		if !ok {
			http.NotFound(rw, r)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("DELETE /api/runs/{id}/notes/{n}", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		n, err := strconv.Atoi(r.PathValue("n"))
		if err != nil {
			http.NotFound(rw, r)
			return
		}
		ok, err := w.M.db.DeleteNote(r.PathValue("id"), n)
		if err != nil {
			http.Error(rw, err.Error(), 500)
			return
		}
		if !ok {
			http.NotFound(rw, r)
			return
		}
		rw.WriteHeader(http.StatusNoContent)
	}))
	mux.HandleFunc("POST /api/runs/{id}/playtest", w.need("full", func(rw http.ResponseWriter, r *http.Request) {
		var req PlaytestRequest
		if err := json.NewDecoder(http.MaxBytesReader(rw, r.Body, 1<<17)).Decode(&req); err != nil {
			http.Error(rw, "bad request", 400)
			return
		}
		id := r.PathValue("id")
		if _, err := w.M.StartPlaytest(id, req, "dashboard"); err != nil {
			http.Error(rw, err.Error(), 400)
			return
		}
		p, _ := w.M.PlaytestOf(id)
		writeJSON(rw, p)
	}))
	// Live view: noVNC in the run, proxied so the browser needs only B.M.O.
	mux.HandleFunc("/runs/{id}/vnc/", w.need("full", w.vnc))
	return securityHeaders(mux)
}

func securityHeaders(h http.Handler) http.Handler {
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("X-Content-Type-Options", "nosniff")
		rw.Header().Set("Referrer-Policy", "same-origin")
		if !strings.HasPrefix(r.URL.Path, "/runs/") {
			rw.Header().Set("X-Frame-Options", "DENY")
		} else {
			rw.Header().Set("X-Frame-Options", "SAMEORIGIN")
		}
		h.ServeHTTP(rw, r)
	})
}

func (w *Web) vnc(rw http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	target, ok := w.M.VNCTarget(id)
	if !ok {
		http.Error(rw, "this run has no live view (it has ended or is still starting)", http.StatusNotFound)
		return
	}
	u, err := url.Parse(target)
	if err != nil {
		http.Error(rw, "bad live view address", 500)
		return
	}
	prefix := "/runs/" + id + "/vnc"
	p := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(u)
			rest := strings.TrimPrefix(pr.In.URL.Path, prefix)
			if rest == "" {
				rest = "/"
			}
			// Workshop's address has a path (/api/runs/<id>/port/6080).
			pr.Out.URL.Path = strings.TrimRight(u.Path, "/") + rest
			pr.Out.URL.RawPath = ""
			pr.Out.Header.Del("Cookie")
			pr.Out.Header.Del("Authorization")
			pr.Out.Host = u.Host
			// On Workshop the live view goes through its port proxy, which
			// needs B.M.O's Workshop key (never the browser's login).
			w.M.AuthRun(pr.Out.Header)
		},
		ModifyResponse: func(resp *http.Response) error {
			// B.M.O's own headers decide framing for its dashboard.
			resp.Header.Del("X-Frame-Options")
			resp.Header.Del("Referrer-Policy")
			return nil
		},
	}
	p.ServeHTTP(rw, r)
}

func (w *Web) login(rw http.ResponseWriter, r *http.Request) {
	var in struct {
		Token string `json:"token"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(rw, r.Body, 4096)).Decode(&in)
	if !eq(in.Token, w.Cfg.Token) {
		time.Sleep(700 * time.Millisecond)
		http.Error(rw, "that token is not BMO_TOKEN", http.StatusUnauthorized)
		return
	}
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	sid := hex.EncodeToString(b)
	w.mu.Lock()
	if w.sessions == nil {
		w.sessions = map[string]time.Time{}
	}
	for k, exp := range w.sessions {
		if time.Now().After(exp) {
			delete(w.sessions, k)
		}
	}
	w.sessions[sid] = time.Now().Add(30 * 24 * time.Hour)
	w.mu.Unlock()
	secure := strings.HasPrefix(w.Cfg.PublicURL, "https://")
	http.SetCookie(rw, &http.Cookie{Name: cookieName, Value: sid, Path: "/", HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: 30 * 24 * 3600})
	rw.WriteHeader(http.StatusNoContent)
}

func writeJSON(rw http.ResponseWriter, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(rw).Encode(v)
}
