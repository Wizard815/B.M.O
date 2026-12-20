// bmo-runner runs inside each throwaway run container. It sets up the
// virtual display and the browser view, imports the project, starts Godot
// MCP Runtime and serves the runner API on :7070 for the Lab.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wizard815/bmo/internal/mcp"
	"github.com/wizard815/bmo/internal/runner"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	work := env("BMO_WORK", "/work")
	demo := env("BMO_DEMO", "/opt/bmo/demo")
	probe := env("BMO_PROBE", "/opt/bmo/bmo_probe.gd")
	godot := env("GODOT_PATH", "/usr/local/bin/godot")
	display := env("BMO_DISPLAY", ":99")
	screen := env("BMO_SCREEN", "1280x720x24")
	addr := env("BMO_RUNNER_ADDR", ":7070")
	mcpCmd := strings.Fields(env("BMO_MCP_CMD", "godot-mcp-runtime"))

	logs := filepath.Join(work, "logs")
	_ = os.MkdirAll(logs, 0o755)
	perfFile := filepath.Join(work, "perf.jsonl")
	godotLog := filepath.Join(logs, "godot.log")
	importLog := filepath.Join(logs, "import.log")
	mcpLog := filepath.Join(logs, "mcp.log")
	gameLog := filepath.Join(logs, "game.log")
	buildMode := os.Getenv("BMO_MODE") == "build"

	w := runner.NewWatcher(map[string]string{"godot": godotLog, "import": importLog, "mcp": mcpLog, "game": gameLog}, perfFile)
	srv := &runner.Server{Watcher: w}
	if _, err := exec.LookPath("ffmpeg"); err == nil {
		size := screen
		if i := strings.LastIndex(size, "x"); strings.Count(size, "x") == 2 {
			size = size[:i]
		}
		srv.Video = &runner.Recorder{Display: display, Size: size, Dir: env("BMO_VIDEO_DIR", "/tmp/bmo-video")}
	}
	srv.SetState("preparing", "")
	stop := make(chan struct{})
	go w.Run(stop, 500*time.Millisecond)

	go func() {
		log.Printf("runner API on %s", addr)
		if err := http.ListenAndServe(addr, srv.Handler()); err != nil {
			log.Fatal(err)
		}
	}()

	var children []*exec.Cmd
	var build *runner.Build
	fail := func(format string, a ...any) {
		srv.SetState("failed", fmt.Sprintf(format, a...))
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)

	go func() {
		// On Workshop the container starts before B.M.O copies the project
		// in, so the runner waits for B.M.O's go-ahead file.
		if os.Getenv("BMO_WAIT_PROJECT") == "1" {
			srv.SetState("waiting for the project", "")
			if !waitFor(filepath.Join(work, ".bmo-go"), 30*time.Minute) {
				fail("B.M.O didn't copy the project in within 30 minutes")
				return
			}
			// The go-ahead file carries settings for the GPU Workshop picked.
			for k, v := range runner.GoEnv(filepath.Join(work, ".bmo-go")) {
				_ = os.Setenv(k, v)
				w.Note("runner", "GPU setting "+k+"="+v)
			}
		}
		root := filepath.Join(work, "project")
		if buildMode {
			b, err := startBuild(root, display, screen, gameLog, w)
			if err != nil {
				fail("%v", err)
				return
			}
			children = append(children, startDisplay(display, screen)...)
			build = b
			srv.ProjectDir, srv.Engine = root, b.Engine
			srv.SetReady(b, b.Tools())
			return
		}
		if _, err := os.Stat(root); os.IsNotExist(err) {
			w.Note("runner", "no project was copied in; using the built-in demo game")
			if err := copyDir(demo, root); err != nil {
				fail("copy demo: %v", err)
				return
			}
		}
		if sub := os.Getenv("BMO_PROJECT_SUBDIR"); sub != "" {
			clean := filepath.Clean("/" + sub)
			root = filepath.Join(root, clean)
		}
		dir, err := runner.FindProject(root)
		if err != nil {
			fail("%v", err)
			return
		}
		srv.ProjectDir = dir
		if err := runner.Prepare(dir, probe, godotLog); err != nil {
			fail("%v", err)
			return
		}
		if fps := os.Getenv("BMO_MAX_FPS"); fps != "" {
			if err := runner.CapFPS(dir, fps); err != nil {
				fail("%v", err)
				return
			}
			w.Note("runner", "frame rate capped at "+fps+" FPS")
		}

		children = append(children, startDisplay(display, screen)...)

		srv.SetState("importing", "")
		if err := importProject(godot, dir, importLog); err != nil {
			w.Note("runner", "import reported a problem (the run goes on): "+err.Error())
		}
		if runner.UsesCSharp(dir) {
			if _, err := exec.LookPath("dotnet"); err != nil {
				fail("this game uses C# (Godot .NET), and this runner has no .NET: use the .NET runner image (BMO_RUNNER_IMAGE_DOTNET, see docs/dotnet.md)")
				return
			}
			srv.SetState("building C#", "")
			if err := buildCSharp(godot, dir, importLog); err != nil {
				fail("the C# build failed: %v (the import log has the compiler's errors)", err)
				return
			}
			w.Note("runner", "built the C# project")
		}

		srv.SetState("starting", "")
		cmd := exec.Command(mcpCmd[0], mcpCmd[1:]...)
		cmd.Env = append(os.Environ(),
			"GODOT_PATH="+godot,
			"DISPLAY="+display,
			"GODOT_MCP_DISABLE_ELICITATION=true", // the container is the sandbox
			"BMO_PERF_FILE="+perfFile,
		)
		cmd.Dir = dir
		errf, _ := os.Create(mcpLog)
		cmd.Stderr = errf
		in, _ := cmd.StdinPipe()
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			fail("start Godot MCP Runtime: %v", err)
			return
		}
		children = append(children, cmd)
		client := mcp.NewClient(out, in, nil)
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		if _, err := client.Initialize(ctx, "bmo-runner", "1"); err != nil {
			fail("Godot MCP Runtime did not answer: %v", err)
			return
		}
		tools, err := client.ListTools(ctx)
		if err != nil {
			fail("list tools: %v", err)
			return
		}
		srv.SetReady(client, tools)
		<-client.Done()
		fail("Godot MCP Runtime stopped; see the mcp log")
	}()

	<-sig
	close(stop)
	if build != nil {
		build.Stop()
	}
	for _, c := range children {
		if c != nil && c.Process != nil {
			_ = c.Process.Signal(syscall.SIGTERM)
		}
	}
	time.Sleep(500 * time.Millisecond)
}

// startDisplay starts the virtual display, VNC on it, and noVNC for the
// dashboard's live view.
func startDisplay(display, screen string) []*exec.Cmd {
	out := []*exec.Cmd{start("Xvfb", display, "-screen", "0", screen, "-nolisten", "tcp")}
	time.Sleep(700 * time.Millisecond)
	if env("BMO_VNC", "1") == "1" {
		out = append(out, start("x11vnc", "-display", display, "-forever", "-shared", "-nopw", "-quiet", "-rfbport", "5900", "-localhost"))
		out = append(out, start("websockify", "--web", "/usr/share/novnc", "6080", "localhost:5900"))
	}
	return out
}

// startBuild sets up an exported game from any engine (BMO_MODE=build):
// the run's project folder holds the build, BMO_EXE may name its program,
// BMO_GAME_ARGS (a JSON list) adds command-line options.
func startBuild(root, display, screen, gameLog string, w *runner.Watcher) (*runner.Build, error) {
	if _, err := os.Stat(root); err != nil {
		return nil, fmt.Errorf("no build was copied in")
	}
	runner.MakeRunnable(root)
	exe, engine, err := runner.FindBuild(root, os.Getenv("BMO_EXE"))
	if err != nil {
		return nil, err
	}
	var extra []string
	if a := os.Getenv("BMO_GAME_ARGS"); a != "" {
		if err := json.Unmarshal([]byte(a), &extra); err != nil {
			return nil, fmt.Errorf("BMO_GAME_ARGS is not a JSON list of strings: %v", err)
		}
	}
	sw, sh := 1280, 720
	_, _ = fmt.Sscanf(screen, "%dx%d", &sw, &sh)
	_ = os.WriteFile(gameLog, nil, 0o644)
	rel, _ := filepath.Rel(root, exe)
	w.Note("runner", fmt.Sprintf("exported %s build; the game is %s", engine, rel))
	return &runner.Build{Root: root, Exe: exe, Engine: engine, Args: extra, Display: display, W: sw, H: sh,
		LogPath: gameLog, X: runner.RealX{Display: display}, Note: func(s string) { w.Note("runner", s) }}, nil
}

func start(name string, args ...string) *exec.Cmd {
	c := exec.Command(name, args...)
	c.Stdout, c.Stderr = io.Discard, os.Stderr
	if err := c.Start(); err != nil {
		log.Printf("start %s: %v", name, err)
		return nil
	}
	return c
}

func importProject(godot, dir, logPath string) error {
	f, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, godot, "--headless", "--path", dir, "--import")
	c.Stdout, c.Stderr = f, f
	return c.Run()
}

// buildCSharp builds a Godot .NET project's assemblies with Godot itself,
// which uses Godot's own NuGet packages (cached in the image, so it works
// with the run's network off).
func buildCSharp(godot, dir, logPath string) error {
	f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	c := exec.CommandContext(ctx, godot, "--headless", "--path", dir, "--build-solutions", "--quit")
	c.Stdout, c.Stderr = f, f
	if err := c.Run(); err != nil {
		return err
	}
	// --build-solutions exits 0 even when the build fails; the assembly
	// tells.
	if m, _ := filepath.Glob(filepath.Join(dir, ".godot", "mono", "temp", "bin", "*", "*.dll")); len(m) == 0 {
		return fmt.Errorf("no assembly was built")
	}
	return nil
}

func copyDir(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o644)
	})
}

// waitFor waits until a file exists.
func waitFor(p string, max time.Duration) bool {
	end := time.Now().Add(max)
	for time.Now().Before(end) {
		if _, err := os.Stat(p); err == nil {
			return true
		}
		time.Sleep(300 * time.Millisecond)
	}
	return false
}
