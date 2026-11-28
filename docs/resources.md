# CPU, memory and the GPU for runs

B.M.O tests games on something like the PC a real player has, and only gives
a game more when it needs it.

| Stage | CPU | Memory | Renders on |
| --- | --- | --- | --- |
| Start (a typical player's PC) | 6 cores | 16 GB | CPU |
| Pegged for 10 s: grow | +2 cores at a time | +8 GB at a time (at once at 80% use) | CPU |
| Hard cap | 10 cores | 32 GB | CPU |
| Maxed out at the cap for 20 s: move to the GPU | back to 6 cores | back to 16 GB | GPU (MI50 #2) |
| Pegged again: grow again | up to 10 cores | up to 32 GB | GPU |
| Overdrive (`bmo_compute`) | 24 cores | 64 GB | GPU |

- **Shrinking:** after 30 s of low use (CPU under 40% of the limit, memory
  under half), the limits step back down, never below the start, and memory
  never below 125% of what is in use.
- **Moving to the GPU** starts a new container with the same project and the
  card passed in. The game restarts, so an agent calls `run_project` again.
  The run's log says why it moved. It only moves when the GPU is free
  (`BMO_GPU_STATUS_URL`) and no other run has it.
- **Maxed out on the GPU too:** the run stays as it is and the log and
  `bmo_run_report` say so. For a game meant for a normal PC, that is a finding
  worth reporting.
- **Overdrive** is BMO's compute skill: an agent calls `bmo_compute` for a game
  that is too heavy or badly optimized even then, and BMO answers
  *"This does compute!"*. One run at a time; `bmo_compute` with `off: true`
  goes back to normal.
- `gpu: "cpu"` on `bmo_start_run` keeps a run on the CPU; `gpu: "gpu"` starts
  it on the GPU.
- The GPU only speeds up games on Godot's Vulkan renderers (Forward+, Mobile)
  for now; Compatibility (OpenGL) games still draw on the CPU there
  ([gpu.md](gpu.md)). The extra cores still help them.

## How the limits are enforced

Rootless Docker without systemd has no cgroup driver, so `docker run --cpus`,
`--memory` and `--pids-limit` are silently ignored inside `bmo-docker`.
Before this, runs had no limits at all.

`bmo-docker` is now `docker:29.9.2-dind-rootless` plus `bmo-governor`
(`docker/Dockerfile`):

1. The entrypoint (`docker/start.sh`) runs as root just long enough to turn on
   cgroup v2 nesting (the same trick as the official `docker:dind` image) and
   start `bmo-governor`. Docker itself still runs rootless.
2. `bmo-governor` finds each container's `containerd-shim` in `/proc`, moves
   the shim and everything under it into `/sys/fs/cgroup/bmo/<id>`, and writes
   `cpu.max`, `memory.high`, `memory.max` and `pids.max` (no swap). Memory's
   current step is `memory.high`: past it the kernel slows the game down
   instead of killing it, which gives the governor time to grow the box. The
   hard cap is `memory.max`. Every second it boxes new
   containers; every 2 s it samples use and moves the limits.
3. B.M.O reads and changes boxes over `/run/bmo-docker/governor.sock`.

This covers **every** container in `bmo-docker`: B.M.O's runs and forgeplay's
CI jobs alike.

## Settings

| Variable | Default | What it does |
| --- | --- | --- |
| `BMO_BASE_CPUS`, `BMO_MAX_CPUS`, `BMO_STEP_CPUS` | `6`, `10`, `2` | Start, hard cap and step for CPU cores |
| `BMO_BASE_MEMORY_MB`, `BMO_MAX_MEMORY_MB`, `BMO_STEP_MEMORY_MB` | `16384`, `32768`, `8192` | The same for memory |
| `BMO_RUN_PIDS` | `4096` | Process limit per container |
| `BMO_AUTO_GPU` | `1` | `0` turns off the move to the GPU |
| `BMO_AUTO_GPU_AFTER` | `20s` | How long a run must stay maxed at the cap before it moves |
| `BMO_OVERDRIVE_CPUS`, `BMO_OVERDRIVE_MEMORY_MB` | `24`, `65536` | The compute skill's limits |

The Xeon's cores are slower than a desktop's, so 6 of them feel like less than
a 6-core gaming CPU; raise `BMO_BASE_CPUS` if you want the start closer to a
real one. Three runs at the cap plus a forgeplay job use up to 40 of the 88
threads.

## Checking it

```bash
docker logs bmo-docker 2>&1 | grep bmo-governor     # every box and limit change
# every box, straight from the governor's socket:
docker run --rm -v bmo_bmo-docker-sock:/run/bmo-docker curlimages/curl:8.11.1 \
  -s --unix-socket /run/bmo-docker/governor.sock http://governor/boxes
```

The dashboard shows each live run's cores and memory (use, limit, cap) next
to the renderer, and the run's log has a line for every change.
