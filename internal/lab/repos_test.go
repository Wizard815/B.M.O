package lab

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestLab_RepoPickListsFromForgejo(t *testing.T) {
	var mu sync.Mutex
	auths := map[string]string{}
	forge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths[r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/repos/search":
			_, _ = w.Write([]byte(`{"data":[
				{"full_name":"wiz/old","clone_url":"http://forge.lan/wiz/old.git","default_branch":"main","updated_at":"2026-01-01T00:00:00Z"},
				{"full_name":"wiz/game","clone_url":"http://forge.lan/wiz/game.git","default_branch":"dev","private":true,"updated_at":"2026-12-01T00:00:00Z"},
				{"full_name":"wiz/gone","clone_url":"http://forge.lan/wiz/gone.git","archived":true},
				{"full_name":"x/elsewhere","clone_url":"https://evil.example/x/elsewhere.git"}]}`))
		case "/api/v1/repos/wiz/game/git/trees/dev":
			_, _ = w.Write([]byte(`{"tree":[{"path":"project.godot","type":"blob"},{"path":"demos/level1/project.godot","type":"blob"},{"path":"src/main.gd","type":"blob"},{"path":"docs/project.godot","type":"tree"}]}`))
		case "/api/v1/repos/wiz/game/releases":
			_, _ = w.Write([]byte(`[{"name":"v1","tag_name":"v1","assets":[
				{"name":"game-linux.zip","browser_download_url":"http://forge.lan/wiz/game/releases/download/v1/game-linux.zip"},
				{"name":"game-windows.zip","browser_download_url":"http://forge.lan/x.zip"},
				{"name":"notes.txt","browser_download_url":"http://forge.lan/n.txt"}]}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer forge.Close()
	fu, _ := url.Parse(forge.URL)
	m, _, _ := setup(t, Config{ForgeURL: forge.URL, GitToken: "git-secret", GitHosts: []string{fu.Host}, RepoHosts: []string{"forge.lan"}})
	if got := m.RepoSources(); strings.Join(got, ",") != "forgejo" {
		t.Fatalf("sources: %v (GitHub only with its host in BMO_GIT_TOKEN_HOSTS)", got)
	}
	repos, err := m.Repos(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(repos) != 2 || repos[0].Name != "wiz/game" || repos[0].Branch != "dev" || !repos[0].Private {
		t.Fatalf("repos (newest first, no archived, only BMO_REPO_HOSTS): %+v", repos)
	}
	f, err := m.Files(t.Context(), "http://forge.lan/wiz/game.git", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.Folders, "|") != "|demos/level1" {
		t.Fatalf("folders: %q", f.Folders)
	}
	if len(f.Builds) != 1 || f.Builds[0].Name != "game-linux.zip" || f.Builds[0].Release != "v1" {
		t.Fatalf("builds: %+v", f.Builds)
	}
	mu.Lock()
	if auths["/api/v1/repos/search"] != "token git-secret" {
		t.Fatalf("the forge in BMO_GIT_TOKEN_HOSTS gets the token: %q", auths["/api/v1/repos/search"])
	}
	mu.Unlock()
	if _, err := m.Files(t.Context(), "https://evil.example/x/y.git", ""); err == nil {
		t.Fatal("repos outside BMO_REPO_HOSTS are refused")
	}

	// A forge not in BMO_GIT_TOKEN_HOSTS never sees the token.
	m2, _, _ := setup(t, Config{ForgeURL: forge.URL, GitToken: "git-secret", GitHosts: []string{"other.lan"}})
	if _, err := m2.Repos(t.Context(), "game"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if auths["/api/v1/repos/search"] != "" {
		t.Fatal("token sent to a host not in BMO_GIT_TOKEN_HOSTS")
	}
}

func TestLab_RepoBranchesComeFromGit(t *testing.T) {
	repo := gitServer(t, map[string]string{"project.godot": "config_version=5\n"})
	m, _, _ := setup(t, Config{})
	got, err := m.Branches(t.Context(), repo)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(got, ",") != "main" {
		t.Fatalf("branches: %v", got)
	}
	if _, err := m.Branches(t.Context(), "file:///etc"); err == nil {
		t.Fatal("only http(s) repos")
	}
}
