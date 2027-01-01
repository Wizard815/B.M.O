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

func envFloat(k string, def float64) float64 {
	if v, err := strconv.ParseFloat(env(k, ""), 64); err == nil {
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
	var err error
	cpus, _ := strconv.ParseFloat(env("BMO_RUN_CPUS", "2"), 64)
	pass, _ := strconv.ParseFloat(env("BMO_CHALLENGE_PASS", "0.3"), 64)
	// BMO_VISION_REPORT_MODEL is the older name, from when only level 5 had a write-up.
	report := env("BMO_REPORT_MODEL", env("BMO_VISION_REPORT_MODEL", ""))
	buildMax, _ := strconv.ParseInt(env("BMO_BUILD_MAX_MB", "4096"), 10, 64)
	cfg := lab.Config{
		Addr:              env("BMO_ADDR", ":8070"),
		DataDir:           env("BMO_DATA", "/data"),
		PublicURL:         env("BMO_PUBLIC_URL", "http://localhost:8070"),
		Token:             env("BMO_TOKEN", ""),
		NoSweep:           env("BMO_SWEEP", "") == "off",
		ReadToken:         env("BMO_READ_TOKEN", ""),
		Open:              env("BMO_OPEN", "") == "1",
		DockerHost:        env("BMO_DOCKER_HOST", "tcp://bmo-docker:2375"),
		RunHost:           env("BMO_RUN_HOST", ""),
		BindIP:            env("BMO_RUN_BIND", ""),
		Network:           env("BMO_RUN_NETWORK", ""),
		RunnerImage:       env("BMO_RUNNER_IMAGE", "bmo-runner:4.7.2"),
		GodotLabel:        env("BMO_GODOT", "4.7.2"),
		BuildMaxMB:        buildMax,
		RunnerImageDotnet: env("BMO_RUNNER_IMAGE_DOTNET", env("BMO_RUNNER_IMAGE", "bmo-runner:4.7.2")+"-dotnet"),
		MaxRuns:           envInt("BMO_MAX_RUNS", 3),
		MaxLife:           envDur("BMO_MAX_LIFE", 60*time.Minute),
		IdleLife:          envDur("BMO_IDLE_LIFE", 15*time.Minute),
		DieFast:           envDur("BMO_DIE_FAST", 15*time.Second),
		ChallengePass:     pass,

		VisionURL:        env("BMO_VISION_URL", ""),
		VisionKey:        env("BMO_VISION_KEY", ""),
		VisionServer:     env("BMO_VISION_SERVER", "argos"),
		VisionModels:     list("BMO_VISION_MODELS"),
		VisionWidth:      envInt("BMO_VISION_WIDTH", 0),
		VisionHistory:    envInt("BMO_VISION_HISTORY", 8),
		VisionMaxMinutes: envInt("BMO_VISION_MAX_MINUTES", 30),
		ModelURL:         env("BMO_MODEL_URL", ""),
		ModelKey:         env("BMO_MODEL_KEY", ""),
		MenuModel:        env("BMO_MENU_MODEL", ""),
		ReportModel:      report,
		HelperModel:      env("BMO_HELPER_MODEL", report),
		WatchModel:       env("BMO_WATCH_MODEL", report),
		Record:           env("BMO_RECORD", "on") != "off",
		RecordFPS:        envInt("BMO_RECORD_FPS", 8),
		MemoryMB:         int64(envInt("BMO_RUN_MEMORY_MB", 4096)),
		CPUs:             cpus,
		GPU:              env("BMO_GPU", "") == "nvidia",
		RepoHosts:        list("BMO_REPO_HOSTS"),
		GitToken:         env("BMO_GIT_TOKEN", ""),
		GitHosts:         list("BMO_GIT_TOKEN_HOSTS"),
		IssueToken:       env("BMO_ISSUE_TOKEN", ""),
		DemoDir:          env("BMO_DEMO_DIR", "/usr/share/bmo/demo"),
		GitLabHosts:      append(list("BMO_GITLAB_HOSTS"), "gitlab.com"),
		ForgeURL:         env("BMO_FORGE_URL", ""),
		Keep:             envInt("BMO_KEEP_RUNS", 200),
		MaxCPUs:          envFloat("BMO_RUN_MAX_CPUS", 4),
		MaxMemoryMB:      int64(envInt("BMO_RUN_MAX_MEMORY_MB", 8192)),

		TotalCPUs:     envFloat("BMO_TOTAL_CPUS", 4),
		TotalMemoryMB: int64(envInt("BMO_TOTAL_MEMORY_MB", 8192)),
		BusyLoad:      envFloat("BMO_BUSY_LOAD", 0.8),
		FPSCap:        envInt("BMO_FPS_CAP", 60),

		WorkshopURL:  env("BMO_WORKSHOP_URL", ""),
		WorkshopKey:  env("BMO_WORKSHOP_KEY", ""),
		MaxProjectMB: int64(envInt("BMO_MAX_PROJECT_MB", 2048)),
		CPUNode:      strings.ToLower(env("BMO_CPU_NODE", "")),
		GPURule: lab.GPURule{
			Settle:     envDur("BMO_GPU_SETTLE", 20*time.Second),
			Window:     envDur("BMO_GPU_WINDOW", 30*time.Second),
			Retry:      envDur("BMO_GPU_RETRY", 2*time.Minute),
			MinFPS:     envFloat("BMO_GPU_MIN_FPS", 30),
			MaxedShare: envFloat("BMO_GPU_MAXED", 0.9),
		},
	}
	// The GPU order. BMO_WORKSHOP_GPU (one kind, before BMO_GPU_ORDER) still
	// works when BMO_GPU_ORDER isn't set.
	order := env("BMO_GPU_ORDER", env("BMO_WORKSHOP_GPU", "p4,mi50"))
	if cfg.GPUOrder, err = lab.ParseOrder(order); err != nil {
		log.Fatalf("BMO_GPU_ORDER: %v", err)
	}
	targets, terr := lab.ParseFixTargets(env("BMO_FIX_TARGETS", ""), func(name string) string {
		return env("BMO_FIX_KEY_"+strings.ToUpper(strings.NewReplacer("-", "_", ".", "_").Replace(name)), "")
	})
	if terr != nil {
		log.Fatal(terr)
	}
	cfg.FixTargets = targets
	if cfg.UseWorkshop() && cfg.WorkshopKey == "" {
		log.Fatal("BMO_WORKSHOP_URL is set but BMO_WORKSHOP_KEY isn't: give B.M.O the key Workshop has as WORKSHOP_KEY_BMO (see docs/workshop.md)")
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
	var dk lab.Docker
	if cfg.UseWorkshop() {
		log.Printf("runs go to Workshop at %s as caller bmo; B.M.O uses no Docker of its own", cfg.WorkshopURL)
	} else {
		dk = ownDocker(cfg.DockerHost)
	}

	m := lab.NewManager(cfg, db, dk)
	rctx, rcancel := context.WithTimeout(context.Background(), 30*time.Second)
	m.Recover(rctx)
	rcancel()
	schedCtx, schedStop := context.WithCancel(context.Background())
	defer schedStop()
	go m.RunPlans(schedCtx)
	web := &lab.Web{M: m, MCP: &lab.MCPServer{M: m, PublicURL: cfg.PublicURL}, Cfg: cfg}
	srv := &http.Server{Addr: cfg.Addr, Handler: web.Handler(), ReadHeaderTimeout: 10 * time.Second}

	go func() {
		log.Printf("B.M.O on %s (dashboard %s, MCP %s/mcp, runner image %s, runs on %s)", cfg.Addr, cfg.PublicURL, strings.TrimRight(cfg.PublicURL, "/"), cfg.RunnerImage, m.RunsOn())
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal(err)
		}
	}()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	log.Print("stopping: ending live runs")
	schedStop()
	for _, id := range m.ActiveIDs() {
		_, _ = m.Stop(id, "B.M.O was shut down")
	}
	sctx, scancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer scancel()
	_ = srv.Shutdown(sctx)
}

// ownDocker connects to B.M.O's own Docker (standalone mode, no Workshop).
func ownDocker(host string) lab.Docker {
	dk, err := docker.New(host)
	if err != nil {
		log.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for i := 0; ; i++ {
		if err := dk.Ping(ctx); err == nil {
			break
		} else if i == 19 {
			log.Printf("Docker at %s is not answering (%v); runs will fail until it does", host, err)
			break
		}
		time.Sleep(time.Second)
	}
	return dk
}
