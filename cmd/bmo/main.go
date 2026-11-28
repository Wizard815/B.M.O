// bmo is the B.M.O Godot test lab: the shared MCP endpoint, the run
// manager and the Godot Dashboard. Settings come from BMO_* variables; see
// docs/config.md.
package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/wizard815/bmo/internal/docker"
	"github.com/wizard815/bmo/internal/governor"
	"github.com/wizard815/bmo/internal/lab"
	"github.com/wizard815/bmo/internal/store"
)

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func envInt(k string, def int) int {
	if v, err := strconv.Atoi(env(k, "")); err == nil {
		return v
	}
	return def
}

func envDur(k string, def time.Duration) time.Duration {
	if v, err := time.ParseDuration(env(k, "")); err == nil {
		return v
	}
	return def
}

func list(k string) []string {
	var out []string
	for _, s := range strings.Split(env(k, ""), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out = append(out, s)
		}
	}
	return out
}

func main() {
	cpus, _ := strconv.ParseFloat(env("BMO_RUN_CPUS", "2"), 64)
	cfg := lab.Config{
		Addr:         env("BMO_ADDR", ":8070"),
		DataDir:      env("BMO_DATA", "/data"),
		PublicURL:    env("BMO_PUBLIC_URL", "http://localhost:8070"),
		Token:        env("BMO_TOKEN", ""),
		ReadToken:    env("BMO_READ_TOKEN", ""),
		Open:         env("BMO_OPEN", "") == "1",
		DockerHost:   env("BMO_DOCKER_HOST", "tcp://bmo-docker:2375"),
		RunHost:      env("BMO_RUN_HOST", ""),
		BindIP:       env("BMO_RUN_BIND", ""),
		Network:      env("BMO_RUN_NETWORK", ""),
		RunnerImage:  env("BMO_RUNNER_IMAGE", "bmo-runner:4.7.2"),
		GodotLabel:   env("BMO_GODOT", "4.7.2"),
		MaxRuns:      envInt("BMO_MAX_RUNS", 3),
		MaxLife:      envDur("BMO_MAX_LIFE", 60*time.Minute),
		IdleLife:     envDur("BMO_IDLE_LIFE", 15*time.Minute),
		MemoryMB:     int64(envInt("BMO_RUN_MEMORY_MB", 4096)),
		CPUs:         cpus,
		GPU:          env("BMO_GPU", "") == "nvidia" || env("BMO_GPU", "") == "amd",
		GPUKind:      env("BMO_GPU", ""),
		GPUName:      env("BMO_GPU_NAME", ""),
		GPUDevices:   list("BMO_GPU_DEVICES"),
		GPUStatusID:  env("BMO_GPU_STATUS_ID", ""),
		AutoGPU:      env("BMO_AUTO_GPU", "1") != "0",
		AutoGPUAfter: envDur("BMO_AUTO_GPU_AFTER", 20*time.Second),
		Overdrive: governor.Profile{Name: "overdrive",
			BaseCPUs: float64(envInt("BMO_OVERDRIVE_CPUS", 24)), MaxCPUs: float64(envInt("BMO_OVERDRIVE_CPUS", 24)),
			BaseMemMB: int64(envInt("BMO_OVERDRIVE_MEMORY_MB", 65536)), MaxMemMB: int64(envInt("BMO_OVERDRIVE_MEMORY_MB", 65536))},
		GPUStatusURL: env("BMO_GPU_STATUS_URL", ""),
		RepoHosts:    list("BMO_REPO_HOSTS"),
		GitToken:     env("BMO_GIT_TOKEN", ""),
		GitHosts:     list("BMO_GIT_TOKEN_HOSTS"),
		Keep:         envInt("BMO_KEEP_RUNS", 200),
	}
	if cfg.Token == "" && !cfg.Open {
		log.Fatal("set BMO_TOKEN (a long random string). Agents send it as a Bearer token and you log in to the dashboard with it. BMO_OPEN=1 runs with no login, for a local demo only.")
	}
	if cfg.RunHost == "" {
		// Run ports are published on the Docker daemon's host.
		cfg.RunHost = "localhost"
		if h := cfg.DockerHost; strings.HasPrefix(h, "tcp://") {
			cfg.RunHost = strings.Split(strings.TrimPrefix(h, "tcp://"), ":")[0]
		}
	}
	if err := os.MkdirAll(filepath.Join(cfg.DataDir, "runs"), 0o755); err != nil {
		log.Fatal(err)
	}
	db, err := store.Open(filepath.Join(cfg.DataDir, "bmo.db"))
	if err != nil {
		log.Fatal(err)
	}
	if sock := env("BMO_GOVERNOR_SOCK", ""); sock != "" {
		cfg.Governor = governor.NewClient(sock)
	}
	if cfg.GPUKind == "amd" && len(cfg.GPUDevices) == 0 {
		log.Fatal("BMO_GPU=amd needs BMO_GPU_DEVICES (for example /dev/kfd,/dev/dri/card3,/dev/dri/renderD130), and docker-compose.amd-gpu.yml so bmo-docker has them")
	}
	dk, err := docker.New(cfg.DockerHost)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	for i := 0; ; i++ {
		if err := dk.Ping(ctx); err == nil {
			break
		} else if i == 19 {
			log.Printf("Docker at %s is not answering (%v); runs will fail until it does", cfg.DockerHost, err)
			break
		}
		time.Sleep(time.Second)
	}
	cancel()

	m := lab.NewManager(cfg, db, dk)
	rctx, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
	m.Recover(rctx)
	rcancel()
	web := &lab.Web{M: m, MCP: &lab.MCPServer{M: m, PublicURL: cfg.PublicURL}, Cfg: cfg}
	srv := &http.Server{Addr: cfg.Addr, Handler: web.Handler(), ReadHeaderTimeout: 10 * time.Second}

	go func() {
		log.Printf("B.M.O on %s (dashboard %s, MCP %s/mcp, runner image %s)", cfg.Addr, cfg.PublicURL, strings.TrimRight(cfg.PublicURL, "/"), cfg.RunnerImage)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	log.Print("stopping: ending live runs")
	for _, id := range m.ActiveIDs() {
		_, _ = m.Stop(id, "B.M.O was shut down")
	}
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
}
