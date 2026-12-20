package lab

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

func TestLab_FixListGoesToTargetsAndRepoIssues(t *testing.T) {
	var mu sync.Mutex
	got := map[string]string{} // path -> auth header + body
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got[r.URL.EscapedPath()] = r.Header.Get("Authorization") + "|" + r.Header.Get("PRIVATE-TOKEN") + "|" + string(b)
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, "/issues") && strings.Contains(r.URL.Path, "/api/v4/"):
			rw.WriteHeader(201)
			_, _ = rw.Write([]byte(`{"web_url":"https://gitlab.example/me/game/-/issues/1"}`))
		case strings.HasSuffix(r.URL.Path, "/issues"):
			rw.WriteHeader(201)
			_, _ = rw.Write([]byte(`{"html_url":"https://forge.example/me/game/issues/7"}`))
		case r.URL.Path == "/hook/broken":
			http.Error(rw, "nope", 500)
		default:
			_, _ = rw.Write([]byte("ok"))
		}
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	targets, err := ParseFixTargets("studio="+srv.URL+"/hook/studio,broken="+srv.URL+"/hook/broken", func(n string) string {
		if n == "studio" {
			return "studio-key"
		}
		return ""
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseFixTargets("issue=https://x.example", func(string) string { return "" }); err == nil {
		t.Fatal(`a target can't be called "issue"`)
	}
	if _, err := ParseFixTargets("x=file:///etc/passwd", func(string) string { return "" }); err == nil {
		t.Fatal("targets must be http(s)")
	}
	m, _, _ := setup(t, Config{PublicURL: "http://bmo.test", FixTargets: targets, GitToken: "git-tok", GitHosts: []string{u.Host}})
	run := startRun(t, m)
	for _, n := range []store.Note{
		{Kind: "looks_bad", Text: "tip cut off [click](http://evil.example) <b>", Severity: "minor", Source: "bot"},
		{Kind: "crash", Text: "game closed after jumping", Severity: "blocker", Where: "/root/Main/Player", Source: "bot", Shot: 1},
		{Kind: "glitch", Text: "fell through the floor", Severity: "major", Source: "person", Video: 1, VideoAt: 32},
	} {
		n.RunID, n.By = run, "bmo-bot basic"
		if _, _, err := m.AddNote(n); err != nil {
			t.Fatal(err)
		}
	}
	repo := srv.URL + "/me/game.git"
	f := PlanRun{ID: "pr1", Name: "Full check", Game: repo + " @ main", Repo: repo, Ref: "main", Result: "found", Notes: 3,
		Runs: []string{run}, Ended: time.Now(), Tests: []FireTest{{Run: run, Level: "basic", Writeup: []string{"📝 ok", "🔧 test: step 2 clicks a button that isn't there"}}}}
	m.putRun(f)

	l, err := m.FixList("pr1")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Items) != 3 || l.Items[0].Severity != "blocker" || l.Items[2].Severity != "minor" {
		t.Fatalf("blockers first: %+v", l.Items)
	}
	for _, want := range []string{"### Blocker", "game closed after jumping", "at `/root/Main/Player`", "[0:32 in the video](http://bmo.test/api/runs/" + run + "/videos/1)",
		"(http://bmo.test/api/runs/" + run + "/shots/1)", "unverified", "The test may be wrong", "step 2 clicks a button", `bmo_run_plan {"path":"","plan":"Full check","repo":"` + repo} {
		if !strings.Contains(l.Markdown, want) {
			t.Fatalf("fix list lacks %q:\n%s", want, l.Markdown)
		}
	}
	if strings.Contains(l.Markdown, "[click](http") || strings.Contains(l.Markdown, "<b>") {
		t.Fatalf("note text must not become links or HTML:\n%s", l.Markdown)
	}

	if _, err := m.SendFixes(t.Context(), "pr1", "elsewhere", "test"); err == nil {
		t.Fatal("only configured targets")
	}
	if _, err := m.SendFixes(t.Context(), "pr1", "broken", "test"); err == nil || strings.Contains(err.Error(), srv.URL) {
		t.Fatalf("a failing target is an error that doesn't show its URL: %v", err)
	}
	if where, err := m.SendFixes(t.Context(), "pr1", "studio", "test"); err != nil || where != "studio" {
		t.Fatalf("send: %q %v", where, err)
	}
	mu.Lock()
	hook := got["/hook/studio"]
	mu.Unlock()
	var body map[string]any
	_ = json.Unmarshal([]byte(strings.SplitN(hook, "|", 3)[2]), &body)
	if !strings.HasPrefix(hook, "Bearer studio-key|") || body["text"] == "" || body["plan_run"] != "pr1" || body["repo"] != repo {
		t.Fatalf("hook got: %s", hook)
	}

	issue, err := m.SendFixes(t.Context(), "pr1", "issue", "test")
	if err != nil || issue != "https://forge.example/me/game/issues/7" {
		t.Fatalf("forgejo issue: %q %v", issue, err)
	}
	mu.Lock()
	fg := got["/api/v1/repos/me/game/issues"]
	mu.Unlock()
	if !strings.HasPrefix(fg, "token git-tok|") || !strings.Contains(fg, `"title":"B.M.O: 3 things from Full check on main"`) {
		t.Fatalf("forgejo got: %s", fg)
	}
	if again, _ := m.SendFixes(t.Context(), "pr1", "issue", "test"); again != issue {
		t.Fatal("one issue per plan run")
	}
	if g, _ := m.PlanRunOf("pr1"); g.Issue != issue || len(g.Sent) != 2 {
		t.Fatalf("the plan run should remember: %+v", g)
	}

	// GitLab hosts use /api/v4 and PRIVATE-TOKEN.
	m.cfg.GitLabHosts = []string{u.Hostname()}
	f.ID, f.Issue = "pr2", ""
	m.putRun(f)
	if issue, err := m.SendFixes(t.Context(), "pr2", "issue", "test"); err != nil || !strings.Contains(issue, "gitlab") {
		t.Fatalf("gitlab issue: %q %v", issue, err)
	}
	mu.Lock()
	gl := got["/api/v4/projects/me%2Fgame/issues"]
	mu.Unlock()
	if !strings.HasPrefix(gl, "|git-tok|") || !strings.Contains(gl, `"description"`) {
		t.Fatalf("gitlab got: %s", gl)
	}

	// No token for a host that isn't listed; GitHub goes to its API.
	m.cfg.GitHosts = nil
	f.ID = "pr3"
	m.putRun(f)
	if _, err := m.SendFixes(t.Context(), "pr3", "issue", "test"); err == nil || !strings.Contains(err.Error(), "BMO_GIT_TOKEN_HOSTS") {
		t.Fatalf("the token only goes to listed hosts: %v", err)
	}
	if kind, api, _, _ := m.issueAPI("https://github.com/me/game.git"); kind != "github" || api != "https://api.github.com/repos/me/game/issues" {
		t.Fatalf("github: %s %s", kind, api)
	}
	f.ID, f.Repo, f.Game = "pr4", "", "demo game"
	m.putRun(f)
	if _, err := m.SendFixes(t.Context(), "pr4", "issue", "test"); err == nil {
		t.Fatal("the demo game has no repo for an issue")
	}
}
