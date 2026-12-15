package lab

import (
	"context"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// gitServer serves one repo with these files over smart HTTP (git http-backend).
func gitServer(t *testing.T, files map[string]string) string {
	t.Helper()
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("needs git")
	}
	src, root := t.TempDir(), t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(src, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, args := range [][]string{
		{"-C", src, "init", "-q", "-b", "main"},
		{"-C", src, "add", "."},
		{"-C", src, "-c", "user.email=t@t", "-c", "user.name=t", "commit", "-qm", "game"},
		{"clone", "-q", "--bare", src, filepath.Join(root, "game.git")},
	} {
		if out, err := exec.Command(gitBin, args...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	srv := httptest.NewServer(&cgi.Handler{
		Path: gitBin,
		Args: []string{"http-backend"},
		Env:  []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"},
	})
	t.Cleanup(srv.Close)
	return srv.URL + "/game.git"
}

const csharpGame = `config_version=5

[application]
config/name="C# game"
config/features=PackedStringArray("4.5", "C#")

[dotnet]
project/assembly_name="Game"
`

func TestLab_CSharpGamesRunOnTheDotnetImage(t *testing.T) {
	m, fd, _ := setup(t, Config{GodotLabel: "4.7.2", RunnerImageDotnet: "bmo-runner:test-dotnet"})
	gd := gitServer(t, map[string]string{"project.godot": "config_version=5\n"})
	cs := gitServer(t, map[string]string{"project.godot": csharpGame, "Game.csproj": `<Project Sdk="Godot.NET.Sdk/4.7.2"/>`})

	for _, c := range []struct{ repo, image, godot string }{
		{gd, "bmo-runner:test", "4.7.2"},
		{cs, "bmo-runner:test-dotnet", "4.7.2 .NET"},
	} {
		r, err := m.Start(StartRequest{Repo: c.repo})
		if err != nil {
			t.Fatal(err)
		}
		r, err = m.WaitReady(context.Background(), r.ID, 20*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		fd.mu.Lock()
		spec := fd.created[len(fd.created)-1]
		fd.mu.Unlock()
		if spec.Image != c.image || r.Godot != c.godot {
			t.Fatalf("%s: image %q godot %q, want %q %q", c.repo, spec.Image, r.Godot, c.image, c.godot)
		}
		if _, err := m.Stop(r.ID, "next"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLab_CSharpGameWithNoDotnetImageFailsClearly(t *testing.T) {
	m, fd, _ := setup(t, Config{})
	cs := gitServer(t, map[string]string{"project.godot": csharpGame, "Game.csproj": `<Project Sdk="Godot.NET.Sdk/4.7.2"/>`})
	r, err := m.Start(StartRequest{Repo: cs})
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.WaitReady(context.Background(), r.ID, 20*time.Second)
	if err == nil || !strings.Contains(err.Error(), "BMO_RUNNER_IMAGE_DOTNET") {
		t.Fatalf("want a clear .NET error, got %v", err)
	}
	if len(fd.created) != 0 {
		t.Fatal("no container should start")
	}
}
