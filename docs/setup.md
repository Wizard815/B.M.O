# Setup

## Install

1. Clone the repo on Unraid and make `.env`:

   ```bash
   git clone https://github.com/Wizard815/B.M.O /mnt/user/appdata/bmo-src
   cd /mnt/user/appdata/bmo-src
   cp .env.example .env
   ```

   Set `BMO_TOKEN` to a long random string (`openssl rand -hex 32`) and
   `BMO_PUBLIC_URL` to the address you open it at.

   Give Workshop a `bmo` caller and set `BMO_WORKSHOP_URL` and
   `BMO_WORKSHOP_KEY` ([workshop.md](workshop.md)).

2. Start it: `docker compose up -d --build`. This starts one small container,
   `bmo` (port 8070); the runs live in Workshop. (Standalone, without
   Workshop: `docker compose -f docker-compose.standalone.yml up -d --build`
   starts the lab with its own rootless Docker inside.) The compose file joins `bmo` to
   `ai_net` too, so Hermes Studio and other apps there can reach it as
   `http://bmo:8070`.

3. Build the runner image inside Workshop's Docker: `./scripts/build-runner.sh`
   (standalone: `BMO_TARGET=bmo ./scripts/build-runner.sh`).
   It downloads Godot and Godot MCP Runtime, so it takes a few minutes the
   first time.

4. Open the dashboard, sign in with `BMO_TOKEN`, and start a run with no repo.
   The demo game should appear in the live view within about 20 seconds.

## Update

```bash
git pull && docker compose up -d --build && ./scripts/build-runner.sh
```

Runs that were live when the lab restarted are marked failed and their
containers removed.

## Another Godot version

Godot MCP Runtime needs Godot 4.5 or later. To test with 4.6.3:

```bash
BMO_GODOT=4.6.3 ./scripts/build-runner.sh
```

Then set `BMO_GODOT=4.6.3` and `BMO_RUNNER_IMAGE=bmo-runner:4.6.3` in `.env`
and `docker compose up -d`. C# projects need the .NET build of Godot, which
the runner image does not include yet.

## Sharing the server

Tests should never slow down your models, Plex or anything else on Unraid.
B.M.O does that in layers:

- **A hard cap on all tests together.** Every run lives inside B.M.O's own Docker,
  and the compose file caps it at `BMO_TOTAL_CPUS` cores (4) and
  `BMO_DOCKER_MEMORY` (10 GB). No mix of runs can go past that.
- **Tests give way.** `bmo` has a quarter of a normal container's CPU
  weight and low disk priority, so when something else wants the CPU or the
  disk, it wins. If memory runs out, the kernel kills a test first.
- **A budget inside the lab.** Runs hold their cores and memory from
  `BMO_TOTAL_CPUS` and `BMO_TOTAL_MEMORY_MB`. A run that doesn't fit is
  refused with a message, so agents pick a smaller profile or wait.
- **No new runs while the server is busy.** If the 1-minute load per core is
  above `BMO_BUSY_LOAD` (0.8), starts are refused until it drops. Live runs
  carry on.
- **60 FPS by default.** Software rendering draws as fast as it can, which
  keeps the CPU at its limit even when nothing happens. Runs are capped at
  `BMO_FPS_CAP` unless the agent passes `fps_cap: -1` to measure the top rate.
- **Runs end by themselves** after `BMO_IDLE_LIFE` with no tool calls.

To keep tests off particular cores entirely, uncomment `cpuset` in
`docker-compose.yml` and list cores your other containers don't pin (Unraid
shows pinning under Settings, CPU Pinning). Then set `BMO_TOTAL_CPUS` to the
number of cores in that list or fewer.

Runs start on the CPU, which is fine for checking behaviour. A run that maxes
the CPU or runs slowly moves to a free GPU; see [gpu.md](gpu.md).

## What goes wrong

| What you see | Why | Fix |
| --- | --- | --- |
| Run fails with "No such image: bmo-runner:4.7.2" | The runner image was never built inside B.M.O's own Docker (the host's images don't count) | `./scripts/build-runner.sh` |
| `bmo` keeps restarting (the inner Docker won't start) | Rootless Docker needs `/dev/net/tun` and `privileged` | Check `ls /dev/net/tun` on Unraid; keep `privileged: true` |
| Run fails while cloning, "repo host ... is not in BMO_REPO_HOSTS" | The host isn't allowed | Add it to `BMO_REPO_HOSTS` |
| Clone of a private Forgejo repo asks for a password | No token for that host | Set `BMO_GIT_TOKEN` (read-only) and add the host to `BMO_GIT_TOKEN_HOSTS` |
| "all 3 run slots are busy" | `BMO_MAX_RUNS` live runs | Stop one on the dashboard, or raise the limit if the Xeon has room |
| "this run needs 2 cores but only 1 of the lab's 4 are free" | Other live runs hold the budget | Stop a finished run, pick a smaller profile, or raise `BMO_TOTAL_CPUS` if the Xeon has room |
| "the server is busy (load ... per core)" | Something else is using the CPU (a parity check, a transcode) | Wait a few minutes, or raise `BMO_BUSY_LOAD` |
| Frame rate stops at 60 | The default `BMO_FPS_CAP` | Start the run with `fps_cap: -1` |
| Live view is black | The game hasn't been started in the run yet | Call `run_project`, or wait for the agent to |
| Frame rate is very low | CPU rendering | Expected; the run moves to a free GPU, see [gpu.md](gpu.md) |
| A run ended by itself | `BMO_IDLE_LIFE` (no tool calls) or `BMO_MAX_LIFE` | The reason shows on the run page; raise the limits in `.env` |

## What a run can reach

Each run is a container (in Workshop, or standalone in B.M.O's own Docker)
with all Linux capabilities dropped, `no-new-privileges`, a memory, CPU and
process limit, and no folders from Unraid mounted. The project is copied in,
never mounted. On Workshop, runs have **no network**: only loopback inside,
and B.M.O reaches the runner through Workshop. Standalone, runs can still
reach the network through `bmo`; locking those off the LAN is a later step.
