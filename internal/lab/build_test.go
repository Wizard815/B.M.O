package lab

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// zipOf makes a zip; names ending in "*" are runnable programs.
func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, "*") {
			name, mode = strings.TrimSuffix(name, "*"), 0o755
		}
		h := &zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(mode)
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(body))
	}
	_ = zw.Close()
	return buf.Bytes()
}

func TestLab_BuildRunsFromAnUpload(t *testing.T) {
	m, fd, h := setup(t, Config{})
	z := zipOf(t, map[string]string{"MyGame/MyGame.x86_64*": "\x7fELF", "MyGame/UnityPlayer.so": "\x7fELF", "MyGame/MyGame_Data/level0": "x"})

	req := httptest.NewRequest(http.MethodPost, "/api/builds?name=mygame.zip", bytes.NewReader(z))
	req.Header.Set("Authorization", "Bearer secret-token")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 415 {
		t.Fatalf("a form post must be refused (no Content-Type), got %d", rec.Code)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/builds?name=mygame.zip", bytes.NewReader(z))
	req.Header.Set("Authorization", "Bearer secret-token")
	req.Header.Set("Content-Type", "application/octet-stream")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"build":"upload:`) {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body.String())
	}
	id := strings.Split(strings.Split(rec.Body.String(), `"build":"`)[1], `"`)[0]

	if _, err := m.Start(StartRequest{Build: id, Playtest: &PlaytestRequest{Level: "advanced"}}); err == nil || !strings.Contains(err.Error(), "Godot project") {
		t.Fatalf("advanced on a build should be refused: %v", err)
	}
	r, err := m.Start(StartRequest{Build: id, Exe: "MyGame.x86_64", Args: []string{"-skipintro"}})
	if err != nil {
		t.Fatal(err)
	}
	if r.Label != "uploaded build" || !isBuild(r) {
		t.Fatalf("run: %+v", r)
	}
	if r, err = m.WaitReady(context.Background(), r.ID, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	fd.mu.Lock()
	spec, archive := fd.created[0], fd.archives[0]
	fd.mu.Unlock()
	env := strings.Join(spec.Env, "\n")
	for _, want := range []string{"BMO_MODE=build", "BMO_EXE=MyGame.x86_64", `BMO_GAME_ARGS=["-skipintro"]`} {
		if !strings.Contains(env, want) {
			t.Errorf("no %s in %v", want, spec.Env)
		}
	}
	if spec.Image != "bmo-runner:test" {
		t.Fatalf("builds use the normal runner image: %s", spec.Image)
	}
	// The archive's one top folder is unwrapped, and the program stays runnable.
	tr := tar.NewReader(bytes.NewReader(archive))
	modes := map[string]int64{}
	for {
		hd, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		modes[hd.Name] = hd.Mode
	}
	if modes["project/MyGame.x86_64"] != 0o755 || modes["project/UnityPlayer.so"] != 0o644 {
		t.Fatalf("modes in the copy: %v", modes)
	}
	if _, err := m.StartPlaytest(r.ID, PlaytestRequest{Level: "todo", Todo: "wait 1"}, "test"); err == nil || !strings.Contains(err.Error(), "exported build") {
		t.Fatalf("a to-do list on a build should be refused: %v", err)
	}
}

func TestLab_BuildArchivesStayInside(t *testing.T) {
	dir := t.TempDir()
	z := zipOf(t, map[string]string{"../../escape.txt": "x", "/abs.txt": "y", "ok/game*": "\x7fELF"})
	p := filepath.Join(dir, "b.zip")
	_ = os.WriteFile(p, z, 0o644)
	dst := filepath.Join(dir, "out")
	if err := unpack(p, ".zip", dst, 1<<20); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"escape.txt", "abs.txt", "ok/game"} {
		if _, err := os.Stat(filepath.Join(dst, f)); err != nil {
			t.Errorf("%s should land inside: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "escape.txt")); err == nil {
		t.Fatal("a file escaped the build folder")
	}
	if st, _ := os.Stat(filepath.Join(dst, "ok/game")); st.Mode()&0o100 == 0 {
		t.Fatal("the program lost its run bit")
	}
	big := zipOf(t, map[string]string{"big": strings.Repeat("a", 5000)})
	_ = os.WriteFile(p, big, 0o644)
	if err := unpack(p, ".zip", filepath.Join(dir, "big"), 1000); err == nil {
		t.Fatal("a build over the cap should be refused")
	}
}

func TestLab_BuildLinksAreChecked(t *testing.T) {
	m, _, _ := setup(t, Config{RepoHosts: []string{"forge.home"}})
	for _, c := range []struct {
		req  StartRequest
		want string
	}{
		{StartRequest{Build: "ftp://forge.home/g.zip"}, "link"},
		{StartRequest{Build: "https://me:pw@forge.home/g.zip"}, "credentials"},
		{StartRequest{Build: "https://evil.example/g.zip"}, "BMO_REPO_HOSTS"},
		{StartRequest{Build: "upload:0123456789abcdef"}, "no upload"},
		{StartRequest{Build: "repo"}, "set repo"},
		{StartRequest{Build: "https://forge.home/g.zip", Exe: "../../bin/sh"}, "inside the build"},
		{StartRequest{Exe: "Game.x86_64"}, "set build"},
		{StartRequest{Build: "https://forge.home/g.zip", Args: []string{"a\nb"}}, "one line"},
	} {
		if _, err := m.Start(c.req); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: %v, want %q", c.req, err, c.want)
		}
	}
	r, err := m.Start(StartRequest{Build: "https://forge.home/releases/v1/game-linux.tar.gz"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Label != "game-linux (build)" || r.Repo != "https://forge.home/releases/v1/game-linux.tar.gz" {
		t.Fatalf("run: %+v", r)
	}
}
