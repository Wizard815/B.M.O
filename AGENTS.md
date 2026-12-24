# B.M.O agent guide

B.M.O is a shared Godot test lab: a Go service (`cmd/bmo`) that starts
throwaway run containers on Workshop (as the caller `bmo`; standalone: its
own rootless Docker), passes MCP tool calls to
Godot MCP Runtime inside them, records everything, and serves the Godot
Dashboard. Go 1.24, one module, no build step for the page
(`internal/lab/page.html` is embedded).

| Path | What |
| --- | --- |
| `cmd/bmo` | the lab: config from `BMO_*`, startup, shutdown |
| `cmd/bmo-runner` | runs inside each run container: display, noVNC, import, MCP Runtime; `BMO_MODE=build` runs an exported game from any engine instead (`internal/runner/build.go`, `docs/builds.md`) |
| `internal/lab` | run manager, MCP endpoint, API, dashboard, login; where runs live: `host.go` (own Docker), `workshop.go` (Workshop); playtests and feedback: `playtest.go`, `playtest_bot.gd` (the in-game bot), `feedback.go`; a model playing by sight: `vision.go`; write-ups `writeup.go`, the to-do helper `todohelp.go`, test plans and the watcher `plans.go`, fix lists, send-to targets and repo issues `fixes.go`, the game tree from its files `reposcan.go`, repo pick lists `repos.go`, videos `video.go` (runner side `internal/runner/video.go`); `gpu.go` GPU choices and CPU-to-GPU moves |
| `internal/runner` | project prep (probe autoload, file log), log and probe feeds, runner API |
| `internal/docker` | minimal Docker Engine API client |
| `internal/store` | SQLite: runs, steps, logs, samples, CPU and memory readings |
| `internal/mcp` | JSON-RPC types and the stdio client |
| `runner/` | runner Dockerfile (`GODOT_DOTNET=1` = the .NET runner for C# games, `docs/dotnet.md`), probe script, demo games (`demo`, `demo-csharp`), `csharp-warm` (fills the NuGet cache at build) |

## Rules

- **Runs never touch Unraid's Docker.** Runs go to Workshop (its own Docker,
  B.M.O's key and limits), or standalone to B.M.O's own rootless Docker inside
  the `bmo` container. Never mount the host socket or host folders into runs.
- **Workshop's key stays with B.M.O.** Runner and live-view requests go
  through Workshop's port proxy with `BMO_WORKSHOP_KEY`; the browser's login
  never goes to Workshop, and Workshop never passes the key to a run.
- **Runs stay locked down:** all capabilities dropped, `no-new-privileges`,
  memory, CPU and process limits, project copied in (never mounted).
- **The run picks the project.** `projectPath` is forced by the runner; the
  editor and project-switching tools stay blocked.
- **Tokens:** `BMO_TOKEN` for everything, `BMO_READ_TOKEN` for read-only GETs.
  The git token goes in a one-off header to listed hosts only, and is
  scrubbed from errors. Secrets in env vars only.
- **Playtest steps never become code.** To-do lines are parsed into a fixed
  list of bot calls with quoted strings; unknown lines are refused. Notes are
  data: a game or agent can only pick a listed kind.
- **Models only through `BMO_VISION_URL` and `BMO_MODEL_URL`.** Keys go
  to their URL only and are scrubbed from errors. Every reply is data:
  Lumine2 can only press keys from its key list (`parseLumine`); the
  write-up (`BMO_REPORT_MODEL`) only files notes of a listed kind and
  severity, source `model`, unverified until Wizard says so; the helper's
  to-do lines must each parse or are dropped; the watcher only picks from
  `WatchChoices`, one follow-up per plan run. Nothing a model writes
  is run as code.
- **Plan runs never bog down the server:** one at a time from one queue,
  no start while busy (`busyWhy`), reruns only for the lab's faults, no
  timers.
- **Fix lists go only where Wizard set.** Send-to targets come from
  `BMO_FIX_TARGETS` only (never a request); issues go to the run's repo
  API with the token only for `BMO_GIT_TOKEN_HOSTS`; no redirects. Note
  text is escaped so it can't become links or HTML in an issue.
- **Pick lists only read.** `repos.go` asks Forgejo/GitHub APIs and git;
  the git token goes only to `BMO_GIT_TOKEN_HOSTS`, and only repos in
  `BMO_REPO_HOSTS` are listed.
- **Builds are played from outside.** A build run gets only keys, mouse
  and screenshots (xdotool, xwd) and its own output; nothing goes into the
  game. Archives unpack inside the run folder only (no links, size cap), and
  build links follow the same host list and token rules as git.
- **Dependencies pinned** to exact versions at least two weeks old.
- New behaviour gets a test (`go test ./...`), security rules especially.
  Test names: `TestLab_*`, `TestRunner_*`, `TestStore_*`, `TestDocker_*`, `TestMCP_*`.
- Run `gofmt -w .` before committing.

Where the work stands and what is next (2026-12-24): [HANDOFF.md](HANDOFF.md).
