package lab

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wizard815/bmo/internal/store"
)

// Build runs: an exported Linux game from any engine (Unity, Unreal, a
// Godot export, anything else) instead of a Godot project. The runner
// starts it on the virtual screen and plays it from outside (BMO_MODE=build,
// internal/runner/build.go). Basic playtests, agents and the vision
// playtest work; to-do lists and advanced checks look inside a Godot game,
// so they need a project.

// buildMark is the run's Godot field until the runner says which engine
// made the build ("Unity build", "Unreal build", ...).
const buildMark = "build"

func isBuild(r store.Run) bool {
	return r.Godot == buildMark || strings.HasSuffix(r.Godot, " "+buildMark)
}

// buildLevels are the playtest levels a build can have.
var buildLevels = map[string]bool{"basic": true, "vision": true}

var uploadID = regexp.MustCompile(`^upload:[0-9a-f]{16}$`)

// checkBuild checks a run's build fields.
func (m *Manager) checkBuild(req StartRequest) error {
	if req.Build == "" {
		if req.Exe != "" || len(req.Args) > 0 {
			return fmt.Errorf("exe and args are for builds; set build too")
		}
		return nil
	}
	switch {
	case req.Build == "repo":
		if req.Repo == "" {
			return fmt.Errorf("build \"repo\" means the repo holds the exported game; set repo too")
		}
	case uploadID.MatchString(req.Build):
		if _, err := m.uploadPath(req.Build); err != nil {
			return err
		}
	default:
		u, err := url.Parse(req.Build)
		if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
			return fmt.Errorf("build must be a link to a .zip or .tar.gz of a Linux export (http or https), an upload (upload:<id> from POST /api/builds), or \"repo\"")
		}
		if u.User != nil {
			return fmt.Errorf("put no credentials in the build link; B.M.O adds BMO_GIT_TOKEN itself for the hosts in BMO_GIT_TOKEN_HOSTS")
		}
		if len(m.cfg.RepoHosts) > 0 && !contains(m.cfg.RepoHosts, u.Hostname()) && !contains(m.cfg.RepoHosts, u.Host) {
			return fmt.Errorf("build host %s is not in BMO_REPO_HOSTS (%s)", u.Host, strings.Join(m.cfg.RepoHosts, ", "))
		}
	}
	if strings.Contains(req.Exe, "..") || strings.ContainsAny(req.Exe, "\n\r\x00") {
		return fmt.Errorf("exe must be a path inside the build, like Game.x86_64 or Game.sh")
	}
	if len(req.Args) > 30 {
		return fmt.Errorf("at most 30 args")
	}
	for _, a := range req.Args {
		if len(a) > 200 || strings.ContainsAny(a, "\n\r\x00") {
			return fmt.Errorf("each arg is one line of at most 200 characters")
		}
	}
	if req.Playtest != nil && !buildLevels[req.Playtest.Level] {
		return fmt.Errorf("a build can have the basic or vision playtest; %s looks inside a Godot game, so it needs a Godot project", req.Playtest.Level)
	}
	return nil
}

func (m *Manager) buildMaxBytes() int64 {
	if m.cfg.BuildMaxMB > 0 {
		return m.cfg.BuildMaxMB << 20
	}
	return 4096 << 20
}

func (m *Manager) uploadDir() string { return filepath.Join(m.cfg.DataDir, "builds") }

func (m *Manager) uploadPath(id string) (string, error) {
	if !uploadID.MatchString(id) {
		return "", fmt.Errorf("no upload %s", id)
	}
	hits, _ := filepath.Glob(filepath.Join(m.uploadDir(), strings.TrimPrefix(id, "upload:")+".*"))
	if len(hits) == 0 {
		return "", fmt.Errorf("no upload %s (uploads are kept for 7 days)", id)
	}
	return hits[0], nil
}

// SaveUpload keeps an uploaded build (a .zip or .tar.gz) and returns its
// id for StartRequest.Build. Uploads older than 7 days are removed.
func (m *Manager) SaveUpload(name string, body io.Reader) (string, int64, error) {
	ext := archiveExt(name)
	if ext == "" {
		return "", 0, fmt.Errorf("upload a .zip, .tar.gz or .tgz of the Linux export")
	}
	if err := os.MkdirAll(m.uploadDir(), 0o755); err != nil {
		return "", 0, err
	}
	m.pruneUploads()
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	id := hex.EncodeToString(b)
	p := filepath.Join(m.uploadDir(), id+ext)
	f, err := os.Create(p)
	if err != nil {
		return "", 0, err
	}
	n, err := io.Copy(f, io.LimitReader(body, m.buildMaxBytes()+1))
	f.Close()
	if err == nil && n > m.buildMaxBytes() {
		err = fmt.Errorf("the build is over %d MB (BMO_BUILD_MAX_MB)", m.buildMaxBytes()>>20)
	}
	if err != nil {
		_ = os.Remove(p)
		return "", 0, err
	}
	return "upload:" + id, n, nil
}

func (m *Manager) pruneUploads() {
	entries, _ := os.ReadDir(m.uploadDir())
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > 7*24*time.Hour {
			_ = os.Remove(filepath.Join(m.uploadDir(), e.Name()))
		}
	}
}

func archiveExt(name string) string {
	n := strings.ToLower(name)
	for _, e := range []string{".tar.gz", ".tgz", ".zip"} {
		if strings.HasSuffix(n, e) {
			return e
		}
	}
	return ""
}

// fetchBuild puts the build in dst: unpacked from an upload or a link.
func (m *Manager) fetchBuild(ctx context.Context, build, dst string) error {
	var archive, ext string
	if uploadID.MatchString(build) {
		p, err := m.uploadPath(build)
		if err != nil {
			return err
		}
		archive, ext = p, archiveExt(p)
	} else {
		u, _ := url.Parse(build)
		ext = archiveExt(u.Path)
		ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, build, nil)
		if err != nil {
			return err
		}
		if m.cfg.GitToken != "" && (contains(m.cfg.GitHosts, u.Hostname()) || contains(m.cfg.GitHosts, u.Host)) {
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("bmo:"+m.cfg.GitToken)))
		}
		hc := &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			if r.URL.Host != u.Host {
				r.Header.Del("Authorization") // the token stays with the listed host
			}
			return nil
		}}
		resp, err := hc.Do(req)
		if err != nil {
			return fmt.Errorf("download the build: %s", scrub(err.Error(), m.cfg.GitToken))
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("download the build: %s answered %s", u.Host, resp.Status)
		}
		if ext == "" {
			ext = archiveExt(resp.Header.Get("Content-Disposition"))
		}
		if ext == "" {
			return fmt.Errorf("the build link must end in .zip, .tar.gz or .tgz")
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		f, err := os.CreateTemp(filepath.Dir(dst), "build-*"+ext)
		if err != nil {
			return err
		}
		archive = f.Name()
		defer os.Remove(archive)
		n, err := io.Copy(f, io.LimitReader(resp.Body, m.buildMaxBytes()+1))
		f.Close()
		if err != nil {
			return fmt.Errorf("download the build: %v", err)
		}
		if n > m.buildMaxBytes() {
			return fmt.Errorf("the build is over %d MB (BMO_BUILD_MAX_MB)", m.buildMaxBytes()>>20)
		}
	}
	return unpack(archive, ext, dst, m.buildMaxBytes()*4)
}

// unpack opens a .zip or .tar.gz into dst. Nothing may land outside dst,
// links are skipped, run bits are kept, and the total is capped.
func unpack(archive, ext, dst string, maxTotal int64) error {
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	var total int64
	put := func(name string, mode os.FileMode, dir bool, r io.Reader) error {
		clean := filepath.Clean("/" + filepath.ToSlash(name))
		if clean == "/" {
			return nil
		}
		target := filepath.Join(dst, clean)
		if dir {
			return os.MkdirAll(target, 0o755)
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		perm := os.FileMode(0o644)
		if mode&0o111 != 0 {
			perm = 0o755
		}
		f, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			return err
		}
		n, err := io.Copy(f, io.LimitReader(r, maxTotal-total+1))
		f.Close()
		total += n
		if err != nil {
			return err
		}
		if total > maxTotal {
			return fmt.Errorf("the build unpacks to over %d MB", maxTotal>>20)
		}
		return nil
	}
	if ext == ".zip" {
		zr, err := zip.OpenReader(archive)
		if err != nil {
			return fmt.Errorf("open the zip: %v", err)
		}
		defer zr.Close()
		for _, f := range zr.File {
			mode := f.Mode()
			if mode&os.ModeSymlink != 0 {
				continue
			}
			if f.FileInfo().IsDir() {
				if err := put(f.Name, 0, true, nil); err != nil {
					return err
				}
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = put(f.Name, mode, false, rc)
			rc.Close()
			if err != nil {
				return err
			}
		}
		return nil
	}
	fh, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer fh.Close()
	gz, err := gzip.NewReader(fh)
	if err != nil {
		return fmt.Errorf("open the tar.gz: %v", err)
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the tar.gz: %v", err)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = put(h.Name, 0, true, nil)
		case tar.TypeReg:
			err = put(h.Name, os.FileMode(h.Mode), false, tr)
		}
		if err != nil {
			return err
		}
	}
}

// buildRoot is the folder in an unpacked build that holds the game: an
// archive often wraps everything in one top folder.
func buildRoot(dir string) string {
	for i := 0; i < 3; i++ {
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 1 || !entries[0].IsDir() {
			return dir
		}
		dir = filepath.Join(dir, entries[0].Name())
	}
	return dir
}
