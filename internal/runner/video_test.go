package runner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunner_RecorderStopsFFmpegAndServesOnlyItsVideos(t *testing.T) {
	dir := t.TempDir()
	// A stand-in ffmpeg: writes its last argument and waits to be stopped.
	fake := filepath.Join(t.TempDir(), "ffmpeg")
	script := "#!/bin/sh\nfor a; do out=$a; done\necho \"$@\" > \"$out.args\"\nprintf video > \"$out\"\ntrap 'exit 0' INT\nwhile :; do sleep 0.1; done\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r := &Recorder{Display: ":99", Size: "1280x720", Dir: dir, FFmpeg: fake}
	mux := http.NewServeMux()
	r.routes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()

	resp, err := http.Post(srv.URL+"/video/start", "application/json", strings.NewReader(`{"FPS":500,"Width":641,"MaxSeconds":60}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if err := r.Start(8, 640, 60); err == nil {
		t.Fatal("two recordings at once")
	}
	for i := 0; i < 100; i++ {
		if st, err := os.Stat(filepath.Join(dir, "1.mp4")); err == nil && st.Size() > 0 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	resp, _ = http.Post(srv.URL+"/video/stop", "application/json", nil)
	var out struct{ File string }
	_ = json.NewDecoder(resp.Body).Decode(&out)
	resp.Body.Close()
	if out.File != "1.mp4" {
		t.Fatalf("stop: %+v", out)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "1.mp4.args"))
	if !strings.Contains(string(args), "-framerate 30") || !strings.Contains(string(args), "scale=640:-2") || !strings.Contains(string(args), "-i :99") {
		t.Fatalf("limits not applied: %s", args)
	}
	resp, _ = http.Get(srv.URL + "/video/1.mp4")
	if resp.StatusCode != 200 {
		t.Fatalf("get: %d", resp.StatusCode)
	}
	resp.Body.Close()
	for _, bad := range []string{"/video/1.mp4.args", "/video/..%2Fetc%2Fpasswd"} {
		resp, _ = http.Get(srv.URL + bad)
		if resp.StatusCode == 200 {
			t.Fatalf("%s should not be served", bad)
		}
		resp.Body.Close()
	}
	if r.Stop() != "" {
		t.Fatal("stop with nothing recording")
	}
}
