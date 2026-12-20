package lab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// Fix lists: what a plan run found, as one Markdown list a person can
// paste, an agent can read (bmo_fix_list), a send-to target gets
// (BMO_FIX_TARGETS: a Hermes Studio hook, UpstreamManager, Mattermost...)
// or an issue on the game's repo holds (GitHub, GitLab, Forgejo, Gitea).
// Target addresses come only from B.M.O's settings, never from a request.

// FixTarget is a place fix lists can be sent: a name and a URL from
// BMO_FIX_TARGETS, with an optional key from BMO_FIX_KEY_<NAME>.
type FixTarget struct {
	Name string `json:"name"`
	URL  string `json:"-"`
	Key  string `json:"-"`
	Host string `json:"host"` // shown on the page; the full URL can hold a secret
}

// FixItem is one thing to fix.
type FixItem struct {
	Severity string `json:"severity"`
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	Where    string `json:"where,omitempty"`
	Test     string `json:"test,omitempty"` // which test found it, when known
	Shot     string `json:"screenshot,omitempty"`
	Video    string `json:"video,omitempty"`
	VideoAt  string `json:"video_at,omitempty"`
	By       string `json:"by"`
	Verified bool   `json:"verified"`
}

// FixList is a plan run's fix list.
type FixList struct {
	PlanRun   string    `json:"plan_run"`
	Plan      string    `json:"plan"`
	Game      string    `json:"game"`
	Repo      string    `json:"repo,omitempty"`
	Ref       string    `json:"ref,omitempty"`
	Path      string    `json:"path,omitempty"`
	Result    string    `json:"result"`
	Items     []FixItem `json:"items"`
	TestFixes []string  `json:"test_fixes"` // the write-ups' 🔧 lines: the test is wrong, not the game
	Title     string    `json:"title"`
	Markdown  string    `json:"markdown"`
	Dashboard string    `json:"dashboard"`
	Issue     string    `json:"issue,omitempty"`
	Sent      []string  `json:"sent,omitempty"`
}

var sevOrder = map[string]int{"blocker": 0, "major": 1, "minor": 2}

// FixList builds the fix list of a plan run ("" or "latest" = the newest
// finished one). It reads the notes as they are now, so notes people
// tagged on the videos afterwards are in it too.
func (m *Manager) FixList(id string) (FixList, error) {
	f, ok := m.finishedRun(id)
	if !ok {
		return FixList{}, fmt.Errorf("no finished plan run %s", id)
	}
	repo, ref, path := f.Repo, f.Ref, f.Path
	if p, ok := m.plan(f.Plan); ok && repo == "" && f.Build == "" {
		repo, path = p.Repo, p.Path
		if ref == "" {
			ref = p.Ref
		}
	}
	base := strings.TrimRight(m.cfg.PublicURL, "/")
	out := FixList{PlanRun: f.ID, Plan: f.Name, Game: f.Game, Repo: repo, Ref: ref, Path: path, Result: f.Result,
		Items: []FixItem{}, TestFixes: []string{}, Dashboard: base + "/#/plans", Issue: f.Issue, Sent: f.Sent}
	if out.Game == "" {
		out.Game = "the plan's game"
	}
	level := map[int]string{}
	for _, t := range f.Tests {
		for _, n := range t.Feedback {
			level[n.N] = t.Level
		}
		for _, w := range t.Writeup {
			if strings.HasPrefix(w, "🔧") {
				out.TestFixes = append(out.TestFixes, oneLine(strings.TrimSpace(strings.TrimPrefix(w, "🔧")), 400))
			}
		}
	}
	if len(f.Runs) > 0 {
		run := f.Runs[len(f.Runs)-1]
		notes, _ := m.db.Notes(run)
		for _, n := range notes {
			out.Items = append(out.Items, fixItem(base, run, n, level[n.N]))
		}
	}
	sort.SliceStable(out.Items, func(i, j int) bool { return sevOrder[out.Items[i].Severity] < sevOrder[out.Items[j].Severity] })
	out.Title = fmt.Sprintf("B.M.O: %d %s from %s", len(out.Items), plural(len(out.Items), "thing", "things"), f.Name)
	if ref != "" {
		out.Title += " on " + clip(ref, 40)
	}
	out.Markdown = fixMarkdown(out, f)
	return out, nil
}

func fixItem(base, run string, n store.Note, test string) FixItem {
	it := FixItem{Severity: n.Severity, Kind: n.Kind, Text: oneLine(n.Text, 600), Where: oneLine(n.Where, 200), Test: test, By: n.By, Verified: n.Verified}
	if n.Shot > 0 {
		it.Shot = fmt.Sprintf("%s/api/runs/%s/shots/%d", base, run, n.Shot)
	}
	if n.Video > 0 {
		it.Video = fmt.Sprintf("%s/api/runs/%s/videos/%d", base, run, n.Video)
		it.VideoAt = clock(n.VideoAt)
	}
	return it
}

// mdSafe keeps note text from becoming Markdown structure (links,
// headings, HTML) in an issue: notes are data.
func mdSafe(s string) string {
	r := strings.NewReplacer("<", "&lt;", ">", "&gt;", "[", "\\[", "]", "\\]", "`", "'", "@", "@\u200b")
	return r.Replace(s)
}

func fixMarkdown(l FixList, f PlanRun) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## B.M.O fix list: %s\n\n", mdSafe(l.Plan))
	fmt.Fprintf(&b, "- **Game:** %s\n", mdSafe(l.Game))
	if l.Path != "" && !strings.Contains(l.Game, l.Path) {
		fmt.Fprintf(&b, "- **Folder:** %s\n", mdSafe(l.Path))
	}
	fmt.Fprintf(&b, "- **Result:** %s, %d %s (plan run %s, %s)\n", l.Result, len(l.Items), plural(len(l.Items), "note", "notes"), l.PlanRun, f.Ended.Format("2006-01-02 15:04"))
	if l.Dashboard != "/#/plans" {
		fmt.Fprintf(&b, "- **Dashboard:** %s\n", l.Dashboard)
	}
	if len(l.Items) == 0 {
		b.WriteString("\nNothing to fix: B.M.O found no problems.\n")
	}
	last := ""
	for _, it := range l.Items {
		if it.Severity != last {
			last = it.Severity
			fmt.Fprintf(&b, "\n### %s\n\n", strings.ToUpper(it.Severity[:1])+it.Severity[1:])
		}
		fmt.Fprintf(&b, "- [ ] **%s:** %s", strings.ReplaceAll(it.Kind, "_", " "), mdSafe(it.Text))
		var extra []string
		if it.Where != "" {
			extra = append(extra, "at `"+strings.ReplaceAll(it.Where, "`", "'")+"`")
		}
		if it.Test != "" {
			extra = append(extra, "found by the "+it.Test+" test")
		} else {
			extra = append(extra, "by "+mdSafe(it.By))
		}
		if !it.Verified {
			extra = append(extra, "unverified")
		}
		if it.Video != "" {
			extra = append(extra, fmt.Sprintf("[%s in the video](%s)", it.VideoAt, it.Video))
		}
		if it.Shot != "" {
			extra = append(extra, fmt.Sprintf("[screenshot](%s)", it.Shot))
		}
		fmt.Fprintf(&b, " (%s)\n", strings.Join(extra, ", "))
	}
	if len(l.TestFixes) > 0 {
		b.WriteString("\n### The test may be wrong, not the game\n\n")
		for _, t := range l.TestFixes {
			fmt.Fprintf(&b, "- %s\n", mdSafe(t))
		}
	}
	b.WriteString("\n### Check the fix\n\nPush the fix, then run the plan again: ")
	args := map[string]string{"plan": l.Plan}
	if l.Repo != "" {
		args["repo"] = l.Repo
		args["path"] = l.Path
	}
	j, _ := json.Marshal(args)
	fmt.Fprintf(&b, "`bmo_run_plan %s` (with the new ref), or **Run…** on B.M.O's Test plans page.\n", strings.ReplaceAll(string(j), "`", "'"))
	return b.String()
}

func plural(n int, one, many string) string {
	if n == 1 {
		return one
	}
	return many
}

// finishedRun finds a finished plan run by id, or the newest one.
func (m *Manager) finishedRun(id string) (PlanRun, bool) {
	for _, f := range m.PlanRuns(300) {
		if f.Result == "queued" || f.Result == "running" {
			continue
		}
		if id == "" || id == "latest" || f.ID == id {
			return f, true
		}
	}
	return PlanRun{}, false
}

// FixTargets are the send-to targets from BMO_FIX_TARGETS.
func (m *Manager) FixTargets() []FixTarget {
	return append([]FixTarget{}, m.cfg.FixTargets...)
}

func (m *Manager) fixTarget(name string) (FixTarget, bool) {
	for _, t := range m.cfg.FixTargets {
		if strings.EqualFold(t.Name, name) {
			return t, true
		}
	}
	return FixTarget{}, false
}

// SendFixes posts a plan run's fix list to a target: "issue" (the game's
// repo) or a name from BMO_FIX_TARGETS. It gives back where it went.
func (m *Manager) SendFixes(ctx context.Context, id, target, by string) (string, error) {
	l, err := m.FixList(id)
	if err != nil {
		return "", err
	}
	var where string
	if strings.EqualFold(target, "issue") {
		if l.Issue != "" {
			return l.Issue, nil // one issue per plan run
		}
		where, err = m.openIssue(ctx, l)
	} else {
		t, ok := m.fixTarget(target)
		if !ok {
			return "", fmt.Errorf("no send-to target %q; set it in BMO_FIX_TARGETS", target)
		}
		where, err = m.postFixes(ctx, t, l)
	}
	if err != nil {
		return "", err
	}
	m.markSent(l.PlanRun, target, where, by)
	return where, nil
}

func (m *Manager) markSent(id, target, where, by string) {
	f, ok := m.PlanRunOf(id)
	if !ok {
		return
	}
	if strings.EqualFold(target, "issue") {
		f.Issue = where
	}
	f.Sent = append(f.Sent, target)
	f.Log = append(f.Log, fmt.Sprintf("%s 📤 fix list sent to %s by %s", time.Now().Format("15:04"), where, by))
	m.putRun(f)
}

// postFixes sends the fix list to a webhook. The body works as it is for
// Mattermost and Slack incoming webhooks ("text"); Hermes Studio,
// UpstreamManager and anything else read the rest.
func (m *Manager) postFixes(ctx context.Context, t FixTarget, l FixList) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"text": l.Markdown, "title": l.Title, "markdown": l.Markdown, "source": "bmo", "event": "fix_list",
		"plan": l.Plan, "plan_run": l.PlanRun, "game": l.Game, "repo": l.Repo, "ref": l.Ref, "path": l.Path,
		"result": l.Result, "items": l.Items, "test_fixes": l.TestFixes, "dashboard": l.Dashboard,
	})
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, t.URL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if t.Key != "" {
		req.Header.Set("Authorization", "Bearer "+t.Key)
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s didn't answer: %s", t.Name, scrub(scrub(err.Error(), t.Key), t.URL))
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return "", fmt.Errorf("%s said %s: %s", t.Name, resp.Status, scrub(scrub(string(b), t.Key), t.URL))
	}
	return t.Name, nil
}

var noRedirects = &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

// issueAPI works out where and how to open an issue for a repo URL:
// GitHub, GitLab (hosts in BMO_GITLAB_HOSTS), else Forgejo/Gitea.
func (m *Manager) issueAPI(repo string) (kind, api, header string, err error) {
	u, err := url.Parse(repo)
	if err != nil || u.Host == "" {
		return "", "", "", fmt.Errorf("this plan run has no repo to open an issue on (a build or the demo game)")
	}
	p := strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/")
	if strings.Count(p, "/") < 1 {
		return "", "", "", fmt.Errorf("%s doesn't look like owner/name", repo)
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "github.com":
		parts := strings.Split(p, "/")
		return "github", "https://api.github.com/repos/" + parts[len(parts)-2] + "/" + parts[len(parts)-1] + "/issues", "Bearer", nil
	case contains(m.cfg.GitLabHosts, host) || contains(m.cfg.GitLabHosts, u.Host):
		return "gitlab", u.Scheme + "://" + u.Host + "/api/v4/projects/" + url.PathEscape(p) + "/issues", "PRIVATE-TOKEN", nil
	}
	parts := strings.Split(p, "/")
	full := parts[len(parts)-2] + "/" + parts[len(parts)-1]
	base := u.Scheme + "://" + u.Host
	if f, err := url.Parse(m.cfg.ForgeURL); err == nil && f.Host != "" && strings.EqualFold(f.Host, u.Host) {
		base = strings.TrimRight(m.cfg.ForgeURL, "/")
	}
	return "forgejo", base + "/api/v1/repos/" + full + "/issues", "token", nil
}

// openIssue opens an issue holding the fix list on the game's repo. The
// token (BMO_ISSUE_TOKEN, else BMO_GIT_TOKEN) goes only to hosts in
// BMO_GIT_TOKEN_HOSTS.
func (m *Manager) openIssue(ctx context.Context, l FixList) (string, error) {
	if err := m.CheckRepo(l.Repo); err != nil || l.Repo == "" {
		return "", fmt.Errorf("this plan run has no repo to open an issue on (a build or the demo game)")
	}
	kind, api, header, err := m.issueAPI(l.Repo)
	if err != nil {
		return "", err
	}
	tok := m.cfg.IssueToken
	if tok == "" {
		tok = m.cfg.GitToken
	}
	au, _ := url.Parse(api)
	host := au.Hostname()
	if host == "api.github.com" {
		host = "github.com"
	}
	if tok == "" || !(contains(m.cfg.GitHosts, host) || contains(m.cfg.GitHosts, au.Host) || contains(m.cfg.GitHosts, "api.github.com") && host == "github.com") {
		return "", fmt.Errorf("no token for %s: set BMO_ISSUE_TOKEN (or BMO_GIT_TOKEN) and put %s in BMO_GIT_TOKEN_HOSTS", au.Host, host)
	}
	payload := map[string]any{"title": l.Title, "body": l.Markdown}
	if kind == "gitlab" {
		payload = map[string]any{"title": l.Title, "description": l.Markdown}
	}
	body, _ := json.Marshal(payload)
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, api, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if header == "PRIVATE-TOKEN" {
		req.Header.Set("PRIVATE-TOKEN", tok)
	} else {
		req.Header.Set("Authorization", header+" "+tok)
	}
	resp, err := noRedirects.Do(req)
	if err != nil {
		return "", fmt.Errorf("%s", scrub(err.Error(), tok))
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%s said %s: %s", au.Host, resp.Status, clip(scrub(string(b), tok), 300))
	}
	var res struct {
		HTML string `json:"html_url"`
		Web  string `json:"web_url"`
	}
	_ = json.Unmarshal(b, &res)
	if res.HTML != "" {
		return res.HTML, nil
	}
	if res.Web != "" {
		return res.Web, nil
	}
	return au.Host + " (issue opened)", nil
}

// autoSend sends a finished plan run's fix list where its plan says,
// when it found something.
func (m *Manager) autoSend(ctx context.Context, s Plan, f PlanRun) {
	if f.Notes == 0 || f.Result == "failed" {
		return
	}
	for _, t := range s.SendTo {
		if _, err := m.SendFixes(ctx, f.ID, t, "the plan"); err != nil {
			g, _ := m.PlanRunOf(f.ID)
			g.Log = append(g.Log, fmt.Sprintf("%s ✗ fix list not sent to %s: %s", time.Now().Format("15:04"), t, clip(err.Error(), 200)))
			m.putRun(g)
		}
	}
}

// ParseFixTargets reads BMO_FIX_TARGETS ("studio=https://...,mm=https://...")
// and each target's key from keyOf(name).
func ParseFixTargets(s string, keyOf func(string) string) ([]FixTarget, error) {
	var out []FixTarget
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		name, raw, ok := strings.Cut(part, "=")
		name = strings.TrimSpace(name)
		u, err := url.Parse(strings.TrimSpace(raw))
		if !ok || name == "" || strings.EqualFold(name, "issue") || err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, fmt.Errorf("BMO_FIX_TARGETS: %q should be name=https://... (and not called issue)", part)
		}
		out = append(out, FixTarget{Name: name, URL: u.String(), Key: keyOf(name), Host: u.Host})
	}
	return out, nil
}
