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
| `BMO_DOCKER_HOST` | `tcp://bmo-docker:2375` | B.M.O's own Docker (the compose file sets the sidecar's socket) |
| `BMO_RUN_HOST` | Docker host name | Where the lab reaches a run's published ports |
| `BMO_RUN_BIND` | empty (all) | Address run ports are published on inside the sidecar |
| `BMO_RUN_NETWORK` | empty | Docker network for runs, if not the default bridge |
| `BMO_RUNNER_IMAGE` | `bmo-runner:4.7.2` | Image each run starts from |
| `BMO_GODOT` | `4.7.2` | Godot version shown on runs (and built by `build-runner.sh`) |
| `BMO_MAX_RUNS` | `3` | Live runs at once |
| `BMO_BASE_CPUS` … `BMO_OVERDRIVE_MEMORY_MB` | see [resources.md](resources.md) | CPU and memory for runs and jobs: start, cap, steps, overdrive |
| `BMO_AUTO_GPU`, `BMO_AUTO_GPU_AFTER` | `1`, `20s` | Move a run that stays maxed out at the cap to the GPU |
| `BMO_GOVERNOR_SOCK` | set by compose | bmo-governor's socket; without it limits can't change |
| `BMO_IDLE_LIFE` | `15m` | A run with no tool calls for this long ends |
| `BMO_MAX_LIFE` | `60m` | No run lives longer than this |
| `BMO_KEEP_RUNS` | `200` | Screenshots are kept for this many recent runs; older runs keep their logs and numbers |
| `BMO_REPO_HOSTS` | empty (any) | Comma list of git hosts runs may clone from |
| `BMO_GIT_TOKEN` | empty | Read-only token for private repos |
| `BMO_GIT_TOKEN_HOSTS` | empty | Hosts the token is sent to; it is never sent anywhere else |
| `BMO_GPU` | empty | `amd` (or `nvidia`) allows GPU runs; see [gpu.md](gpu.md) |
| `BMO_GPU_NAME` | `AMD GPU` / `Tesla P4` | Name shown on the dashboard and to agents |
| `BMO_GPU_DEVICES` | empty | Device files passed into AMD GPU runs (comma list) |
| `BMO_GPU_STATUS_ID` | `amd1` / `nvidia` | The card's id in the gpu-status JSON |
| `BMO_GPU_STATUS_URL` | empty | gpu-status endpoint; GPU runs only start while it reports the NVIDIA card free. Empty = no check |

Compose and script settings (read by `docker-compose.yml` and the scripts, not the lab):

| Variable | Default | What it does |
| --- | --- | --- |
| `BMO_DIR` | `/mnt/cache/appdata/_data/bmo` | Where the database and screenshots (`data/`), `bmo-docker`'s images and runs (`docker/`) and the runner config (`forgebot/`) live, outside Unraid's `docker.img`. Use the `/mnt/cache/...` path, not `/mnt/user/...`: rootless Docker's overlay storage doesn't work on Unraid's `/mnt/user` share |
| `BMO_RUN_DNS` | `8.8.8.8` | DNS server for containers inside `bmo-docker`; set it to your LAN DNS so local names resolve |
| `BMO_PORT` | `8070` | Port the dashboard is published on |
| `BMO_FORGEPLAY_*`, `BMO_FORGEJO_*` | see [forgejo-runner.md](forgejo-runner.md) | The optional Forgejo runner |

The token goes in a one-off git header, never in a URL, and is scrubbed from
error messages. Give B.M.O a read-only token: it only ever clones.
