# B.M.O agent guide

B.M.O is a shared Godot test lab: a Go service (`cmd/bmo`) that starts
throwaway run containers in its own rootless Docker, passes MCP tool calls to
Godot MCP Runtime inside them, records everything, and serves the Godot
Dashboard. Go 1.24, one module, no build step for the page
(`internal/lab/page.html` is embedded).

| Path | What |
| --- | --- |
| `cmd/bmo` | the lab: config from `BMO_*`, startup, shutdown |
| `cmd/bmo-runner` | runs inside each run container: display, noVNC, import, MCP Runtime |
| `internal/lab` | run manager, MCP endpoint, API, dashboard, login |
| `internal/runner` | project prep (probe autoload, file log), log and probe feeds, runner API |
| `internal/docker` | minimal Docker Engine API client |
| `internal/governor`, `cmd/bmo-governor` | per-container CPU/memory/process limits that follow the load (runs as root in bmo-docker) |
| `docker/` | the bmo-docker image: dind-rootless + bmo-governor |
| `internal/store` | SQLite: runs, steps, logs, samples |
| `internal/mcp` | JSON-RPC types and the stdio client |
| `runner/` | runner Dockerfile, probe script, demo game |
| `scripts/setup-forgeplay.sh` | registers the optional Forgejo runner (forgeplay-1, `runs-on: godot`) |

## Rules

- **Runs never touch Unraid's Docker.** The lab talks only to `bmo-docker`.
  Never mount the host socket or host folders into runs. The same goes for
  forgeplay-1's jobs (`docker_host: "-"`, no volumes).
- **`bmo-docker` listens on its unix socket only.** Keep its compose command
  starting with `dockerd`; starting it with a flag makes the entrypoint add an
  unauthenticated `tcp://0.0.0.0:2375` listener.
- **GPU runs are shared-card aware:** one at a time, and only while
  `BMO_GPU_STATUS_URL` reports the card free (refuse when it can't be read).
- **Resources follow docs/resources.md:** start like a typical player's PC,
  grow to the cap, move to the GPU at the base, overdrive only through
  `bmo_compute` (one run at a time). Docker's own `--cpus/--memory` don't work
  rootless; limits come from bmo-governor.
- **Runs stay locked down:** all capabilities dropped, `no-new-privileges`,
  memory, CPU and process limits, project copied in (never mounted).
- **The run picks the project.** `projectPath` is forced by the runner; the
  editor and project-switching tools stay blocked.
- **Tokens:** `BMO_TOKEN` for everything, `BMO_READ_TOKEN` for read-only GETs.
  The git token goes in a one-off header to listed hosts only, and is
  scrubbed from errors. Secrets in env vars only.
- **Dependencies pinned** to exact versions at least two weeks old.
- New behaviour gets a test (`go test ./...`), security rules especially.
  Test names: `TestLab_*`, `TestRunner_*`, `TestStore_*`, `TestDocker_*`, `TestMCP_*`, `TestGovernor_*`.
- Run `gofmt -w .` before committing.
