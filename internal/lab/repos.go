package lab

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"sort"
	"strings"
	"time"
)

// Pick lists for the dashboard: the repos B.M.O can reach on Forgejo
// (BMO_FORGE_URL) and GitHub, a repo's branches, the folders holding a
// project.godot, and the Linux builds attached to its releases. Read only:
// B.M.O asks the forge's API and git, and changes nothing there. The git
// token goes only to hosts in BMO_GIT_TOKEN_HOSTS, as everywhere else.

// RepoInfo is one repo in the pick list.
type RepoInfo struct {
	Name     string `json:"name"`      // owner/name
	CloneURL string `json:"clone_url"` // what a run clones
	Branch   string `json:"branch"`    // the default branch
	Private  bool   `json:"private"`
	Source   string `json:"source"` // forgejo or github
	Updated  string `json:"updated"`
}

// RepoFiles is what B.M.O found in a repo at a ref.
type RepoFiles struct {
	Folders []string    `json:"folders"` // folders with a project.godot ("" = top)
	Builds  []BuildLink `json:"builds"`  // release files that look like Linux builds
	Note    string      `json:"note,omitempty"`
}

// BuildLink is a release file.
type BuildLink struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Release string `json:"release"`
}

// RepoSources says which pick lists B.M.O can fill.
func (m *Manager) RepoSources() []string {
	var out []string
	if m.cfg.ForgeURL != "" {
		out = append(out, "forgejo")
	}
	if m.githubOK() {
		out = append(out, "github")
	}
	return out
}

// githubOK: GitHub's API is asked only when the git token may go there.
func (m *Manager) githubOK() bool {
	return m.cfg.GitToken != "" && (contains(m.cfg.GitHosts, "github.com") || contains(m.cfg.GitHosts, "api.github.com"))
}

// apiGet asks a forge's API and decodes the JSON answer. The token is sent
// only to hosts in BMO_GIT_TOKEN_HOSTS.
func (m *Manager) apiGet(ctx context.Context, u string, auth string, out any) error {
	pu, err := url.Parse(u)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	req.Header.Set("Accept", "application/json")
	if m.cfg.GitToken != "" && (contains(m.cfg.GitHosts, pu.Hostname()) || contains(m.cfg.GitHosts, pu.Host) || (pu.Host == "api.github.com" && m.githubOK())) {
		req.Header.Set("Authorization", auth+" "+m.cfg.GitToken)
	}
	hc := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if r.URL.Host != pu.Host {
			r.Header.Del("Authorization")
		}
		return nil
	}}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s", scrub(err.Error(), m.cfg.GitToken))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("%s said %s: %s", pu.Host, resp.Status, scrub(string(b), m.cfg.GitToken))
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(out)
}

// Repos lists the repos B.M.O can reach, newest first, filtered by q.
func (m *Manager) Repos(ctx context.Context, q string) ([]RepoInfo, error) {
	var out []RepoInfo
	var errs []string
	if base := strings.TrimRight(m.cfg.ForgeURL, "/"); base != "" {
		var res struct {
			Data []struct {
				FullName      string `json:"full_name"`
				CloneURL      string `json:"clone_url"`
				DefaultBranch string `json:"default_branch"`
				Private       bool   `json:"private"`
				Updated       string `json:"updated_at"`
				Archived      bool   `json:"archived"`
			} `json:"data"`
		}
		u := base + "/api/v1/repos/search?limit=50&sort=updated&order=desc&q=" + url.QueryEscape(q)
		if err := m.apiGet(ctx, u, "token", &res); err != nil {
			errs = append(errs, "Forgejo: "+err.Error())
		}
		for _, r := range res.Data {
			if !r.Archived {
				out = append(out, RepoInfo{Name: r.FullName, CloneURL: r.CloneURL, Branch: r.DefaultBranch, Private: r.Private, Source: "forgejo", Updated: r.Updated})
			}
		}
	}
	if m.githubOK() {
		var res []struct {
			FullName      string `json:"full_name"`
			CloneURL      string `json:"clone_url"`
			DefaultBranch string `json:"default_branch"`
			Private       bool   `json:"private"`
			Updated       string `json:"pushed_at"`
			Archived      bool   `json:"archived"`
		}
		if err := m.apiGet(ctx, "https://api.github.com/user/repos?per_page=100&sort=pushed", "Bearer", &res); err != nil {
			errs = append(errs, "GitHub: "+err.Error())
		}
		lq := strings.ToLower(q)
		for _, r := range res {
			if !r.Archived && strings.Contains(strings.ToLower(r.FullName), lq) {
				out = append(out, RepoInfo{Name: r.FullName, CloneURL: r.CloneURL, Branch: r.DefaultBranch, Private: r.Private, Source: "github", Updated: r.Updated})
			}
		}
	}
	// Only repos a run may clone (BMO_REPO_HOSTS).
	kept := out[:0]
	for _, r := range out {
		if m.CheckRepo(r.CloneURL) == nil {
			kept = append(kept, r)
		}
	}
	sort.SliceStable(kept, func(i, j int) bool { return kept[i].Updated > kept[j].Updated })
	if len(kept) == 0 && len(errs) > 0 {
		return nil, fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return kept, nil
}

// Branches lists a repo's branches with git (any host), the default first.
func (m *Manager) Branches(ctx context.Context, repo string) ([]string, error) {
	if repo == "" {
		return nil, fmt.Errorf("pick a repo first")
	}
	if err := m.CheckRepo(repo); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(m.gitBase(repo), "ls-remote", "--symref", "--heads", "--", repo)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("git couldn't list the branches: %s", scrub(string(raw), m.cfg.GitToken))
	}
	def := ""
	var out []string
	for _, ln := range strings.Split(string(raw), "\n") {
		f := strings.Fields(ln)
		if len(f) == 3 && f[0] == "ref:" && f[2] == "HEAD" {
			def = strings.TrimPrefix(f[1], "refs/heads/")
		}
		if len(f) == 2 && strings.HasPrefix(f[1], "refs/heads/") {
			out = append(out, strings.TrimPrefix(f[1], "refs/heads/"))
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if (out[i] == def) != (out[j] == def) {
			return out[i] == def
		}
		return out[i] < out[j]
	})
	if len(out) > 200 {
		out = out[:200]
	}
	return out, nil
}

// forgeAPI says which API serves a clone URL: GitHub's, or the Forgejo's
// at BMO_FORGE_URL (its clone host can differ from the URL B.M.O uses, so
// any non-GitHub repo goes there). owner/name comes from the URL's path.
func (m *Manager) forgeAPI(repo string) (base, auth, full string, ok bool) {
	u, err := url.Parse(repo)
	if err != nil {
		return "", "", "", false
	}
	p := strings.Trim(strings.TrimSuffix(u.Path, ".git"), "/")
	if strings.Count(p, "/") < 1 {
		return "", "", "", false
	}
	parts := strings.Split(p, "/")
	full = parts[len(parts)-2] + "/" + parts[len(parts)-1]
	if strings.EqualFold(u.Hostname(), "github.com") {
		return "https://api.github.com/repos/" + full, "Bearer", full, true
	}
	if m.cfg.ForgeURL != "" {
		return strings.TrimRight(m.cfg.ForgeURL, "/") + "/api/v1/repos/" + full, "token", full, true
	}
	return "", "", "", false
}

// Files finds project.godot folders and Linux release builds in a repo.
func (m *Manager) Files(ctx context.Context, repo, ref string) (RepoFiles, error) {
	out := RepoFiles{Folders: []string{}, Builds: []BuildLink{}}
	if err := m.CheckRepo(repo); err != nil || repo == "" {
		return out, fmt.Errorf("pick a repo first")
	}
	if strings.Contains(ref, "..") || strings.HasPrefix(ref, "-") || strings.ContainsAny(ref, " ?#&") {
		return out, fmt.Errorf("bad ref")
	}
	base, auth, _, ok := m.forgeAPI(repo)
	if !ok {
		out.Note = "B.M.O can't look inside this repo (set BMO_FORGE_URL for Forgejo); type the folder"
		return out, nil
	}
	if ref == "" {
		ref = "HEAD"
	}
	var tree struct {
		Tree []struct {
			Path string `json:"path"`
			Type string `json:"type"`
		} `json:"tree"`
		Truncated bool `json:"truncated"`
	}
	treeURL := base + "/git/trees/" + url.PathEscape(ref) + "?recursive=1&per_page=10000"
	if err := m.apiGet(ctx, treeURL, auth, &tree); err != nil {
		out.Note = "couldn't read the files: " + clip(err.Error(), 200)
	}
	for _, e := range tree.Tree {
		if e.Type == "blob" && path.Base(e.Path) == "project.godot" {
			d := path.Dir(e.Path)
			if d == "." {
				d = ""
			}
			out.Folders = append(out.Folders, d)
			if len(out.Folders) == 50 {
				break
			}
		}
	}
	sort.Strings(out.Folders)
	if tree.Truncated && out.Note == "" {
		out.Note = "the repo is big; some folders may be missing"
	}
	var rel []struct {
		Name   string `json:"name"`
		Tag    string `json:"tag_name"`
		Assets []struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		} `json:"assets"`
	}
	if err := m.apiGet(ctx, base+"/releases?limit=10&per_page=10", auth, &rel); err == nil {
		for _, r := range rel {
			for _, a := range r.Assets {
				n := strings.ToLower(a.Name)
				if (strings.HasSuffix(n, ".zip") || strings.HasSuffix(n, ".tar.gz") || strings.HasSuffix(n, ".tgz")) &&
					!strings.Contains(n, "win") && !strings.Contains(n, "mac") && !strings.Contains(n, "android") && !strings.Contains(n, "web") {
					out.Builds = append(out.Builds, BuildLink{Name: a.Name, URL: a.URL, Release: orDefault(r.Name, r.Tag)})
				}
			}
		}
	}
	if len(out.Builds) > 30 {
		out.Builds = out.Builds[:30]
	}
	return out, nil
}
