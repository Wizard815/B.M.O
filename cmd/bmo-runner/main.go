// bmo-runner runs inside each throwaway run container. It sets up the
// virtual display and the browser view, imports the project, starts Godot
// MCP Runtime and serves the runner API on :7070 for the Lab.
package main

import (
	"context"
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

	w := runner.NewWatcher(map[string]string{"godot": godotLog, "import": importLog, "mcp": mcpLog}, perfFile)
	srv := &runner.Server{Watcher: w}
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
		}
		root := filepath.Join(work, "project")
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

		// Virtual display, VNC on it, and noVNC for the dashboard.
		children = append(children, start("Xvfb", display, "-screen", "0", screen, "-nolisten", "tcp"))
		time.Sleep(700 * time.Millisecond)
		if env("BMO_VNC", "1") == "1" {
			children = append(children, start("x11vnc", "-display", display, "-forever", "-shared", "-nopw", "-quiet", "-rfbport", "5900", "-localhost"))
			children = append(children, start("websockify", "--web", "/usr/share/novnc", "6080", "localhost:5900"))
		}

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
	for _, c := range children {
		if c != nil && c.Process != nil {
			_ = c.Process.Signal(syscall.SIGTERM)
		}
	}
	time.Sleep(500 * time.Millisecond)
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
