# Settings

All settings are environment variables, usually in `.env`.

| Variable | Default | What it does |
| --- | --- | --- |
| `BMO_TOKEN` | (required) | Full access: agents send it as a Bearer token, you log in to the dashboard with it |
| `BMO_READ_TOKEN` | empty | Read-only API access (run list and details), for Overseer |
| `BMO_OPEN` | empty | `1` turns the login off. Local testing only |
| `BMO_PUBLIC_URL` | `http://localhost:8070` | Address used in dashboard links that tools return |
| `BMO_ADDR` | `:8070` | Listen address |
| `BMO_DATA` | `/data` | Database and screenshots |
| `BMO_WORKSHOP_URL` | empty | Workshop's address. Set, runs go there and B.M.O uses no Docker of its own ([workshop.md](workshop.md)) |
| `BMO_WORKSHOP_KEY` | (required with Workshop) | The key Workshop has as `WORKSHOP_KEY_BMO` |
| `BMO_SWEEP` | on | `off` = at start, don't close the Workshop runs left under this key. For a second, temporary copy that shares the live one's key ([station.md](station.md)) |
| `BMO_GPU_ORDER` | `p4,mi50` | GPUs to ask Workshop for, first choice first: a kind or `machine/kind` (`codebox/mi50`). `none` = CPU runs only ([gpu.md](gpu.md)) |
| `BMO_CPU_NODE` | empty | Machine for CPU runs, passed to Workshop as `cpu_node`; empty = Workshop's default |
| `BMO_GPU_SETTLE` | `20s` | A game runs this long before B.M.O judges whether it needs a GPU |
| `BMO_GPU_WINDOW` | `30s` | How long CPU and frame-rate readings are averaged over |
| `BMO_GPU_MAXED` | `0.9` | Share of the run's cores that counts as maxed |
| `BMO_GPU_MIN_FPS` | `30` | Under this on average, the run is slow. `0` = frame rate never moves a run |
| `BMO_GPU_RETRY` | `2m` | While no GPU is free, ask again at most this often |
| `BMO_WORKSHOP_GPU` | empty | Old name: one GPU kind. Used as `BMO_GPU_ORDER` when that isn't set. Move it to `BMO_GPU_ORDER` |
| `BMO_MAX_PROJECT_MB` | `2048` | Biggest packed project B.M.O copies into Workshop |
| `BMO_DOCKER_HOST` | `unix:///run/bmo-docker/docker.sock` in the image | B.M.O's own Docker, inside the same container |
| `BMO_RUN_HOST` | Docker host name | Where the lab reaches a run's published ports |
| `BMO_RUN_BIND` | empty (all) | Address run ports are published on inside B.M.O's own Docker |
| `BMO_RUN_NETWORK` | empty | Docker network for runs, if not the default bridge |
| `BMO_RUNNER_IMAGE` | `bmo-runner:4.7.2` | Image each run starts from |
| `BMO_RUNNER_IMAGE_DOTNET` | `BMO_RUNNER_IMAGE` + `-dotnet` | Image for C# (Godot .NET) games. B.M.O picks it when the game has a `.csproj`, `.sln` or a `[dotnet]` section. See [dotnet.md](dotnet.md) |
| `BMO_GODOT` | `4.7.2` | Godot version shown on runs (and built by `build-runner.sh`) |
| `BMO_MAX_RUNS` | `3` | Live runs at once |
| `BMO_RUN_CPUS` | `2` | CPUs per run |
| `BMO_RUN_MEMORY_MB` | `4096` | Memory per run |
| `BMO_RUN_MAX_CPUS` | `4` | Most CPUs a run may ask for |
| `BMO_RUN_MAX_MEMORY_MB` | `8192` | Most memory a run may ask for |
| `BMO_TOTAL_CPUS` | `4` | Cores all live runs may hold together; a run that doesn't fit is refused. The compose file also caps `bmo` at this many cores. `0` = no budget |
| `BMO_TOTAL_MEMORY_MB` | `8192` | Memory all live runs may hold together. `0` = no budget |
| `BMO_DOCKER_MEMORY` | `10g` | Hard memory cap on `bmo` (compose only). Keep it above `BMO_TOTAL_MEMORY_MB` plus about 1 GB for Docker itself |
| `BMO_BUSY_LOAD` | `0.8` | No new runs while the server's 1-minute load per core is above this. `0` = off |
| `BMO_FPS_CAP` | `60` | Frame-rate cap for runs that don't set `fps_cap`, so an idle game doesn't spin the CPU. `0` = no cap |
| `BMO_IDLE_LIFE` | `15m` | A run with no tool calls for this long ends |
| `BMO_DIE_FAST` | `15s` | A death sooner than this after spawning is noted as "died too fast" ([playtest.md](playtest.md)) |
| `BMO_VISION_URL` | empty (off) | The vision playtest's model server (`/v1`, e.g. Argos). See [vision.md](vision.md) for `BMO_VISION_KEY`, `BMO_VISION_SERVER`, `BMO_VISION_MODELS`, `BMO_VISION_WIDTH`, `BMO_VISION_HISTORY`, `BMO_VISION_MAX_MINUTES` |
| `BMO_MODEL_URL`, `BMO_MODEL_KEY` | `BMO_VISION_URL` and its key | Where chat models are asked (Argos's `/v1`) |
| `BMO_MENU_MODEL` | empty (off) | Vision model that gets a vision playtest past loading screens and menus ([vision.md](vision.md)) |
| `BMO_REPORT_MODEL` | empty (off) | Writes up every playtest; old name `BMO_VISION_REPORT_MODEL` ([plans.md](plans.md)) |
| `BMO_HELPER_MODEL` | the report model | Writes to-do lists from what B.M.O sees |
| `BMO_WATCH_MODEL` | the report model | Picks one follow-up after a plan run (empty = code rules only) |
| `BMO_RECORD` | `on` | Film each playtest (`off` = no videos) |
| `BMO_RECORD_FPS` | `8` | Video frames a second |
| `BMO_CHALLENGE_PASS` | `0.3` | Challenges made by fewer than this share of tries (5 tries or more) get a `too_hard` note ([playtest.md](playtest.md#challenges-did-the-jump-work)) |
| `BMO_MAX_LIFE` | `60m` | No run lives longer than this |
| `BMO_KEEP_RUNS` | `200` | Screenshots are kept for this many recent runs; older runs keep their logs and numbers |
| `BMO_REPO_HOSTS` | empty (any) | Comma list of git hosts runs may clone from, and download builds from |
| `BMO_BUILD_MAX_MB` | `4096` | Largest build archive (download or upload); unpacked it may be four times that ([builds.md](builds.md)) |
| `BMO_GIT_TOKEN` | empty | Read-only token for private repos |
| `BMO_GIT_TOKEN_HOSTS` | empty | Hosts the token is sent to; it is never sent anywhere else |
| `BMO_FIX_TARGETS` | empty | Where fix lists can be sent: `name=https://...` pairs, comma-separated (a Hermes Studio or UpstreamManager hook, a Mattermost incoming webhook). Only these addresses are ever posted to ([plans.md](plans.md#fix-lists)) |
| `BMO_FIX_KEY_<NAME>` | empty | A Bearer key for one target (`BMO_FIX_KEY_STUDIO`) |
| `BMO_ISSUE_TOKEN` | `BMO_GIT_TOKEN` | Opens issues with the fix list. Sent only to hosts in `BMO_GIT_TOKEN_HOSTS` |
| `BMO_GITLAB_HOSTS` | `gitlab.com` | Repo hosts that are GitLab (others are GitHub or Forgejo/Gitea) |
| `BMO_DEMO_DIR` | `/usr/share/bmo/demo` | The demo game's files, for the step picker |
| `BMO_FORGE_URL` | empty | Forgejo (e.g. `http://Forgejo:3000`) for the repo, branch, folder and build pick lists; put its host in `BMO_GIT_TOKEN_HOSTS` for private repos ([plans.md](plans.md)) |
| `BMO_GPU` | empty | Standalone only: `nvidia` allows `gpu: "gpu"` runs; see [gpu.md](gpu.md) |

The Docker settings (`BMO_DOCKER_HOST`, `BMO_RUN_HOST`, `BMO_RUN_BIND`,
`BMO_RUN_NETWORK`, `BMO_DOCKER_MEMORY`) only matter standalone.

The token goes in a one-off git header, never in a URL, and is scrubbed from
error messages. Give B.M.O a read-only token: it only ever clones.
