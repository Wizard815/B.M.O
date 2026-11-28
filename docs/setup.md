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

2. Start it: `docker compose up -d`. This starts `bmo` (the lab, port 8070)
   and `bmo-docker` (its own rootless Docker). The compose file joins `bmo` to
   `ai_net` too, so Hermes Studio and other apps there can reach it as
   `http://bmo:8070`.

3. Build the runner image inside `bmo-docker`: `./scripts/build-runner.sh`.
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

## What goes wrong

| What you see | Why | Fix |
| --- | --- | --- |
| Run fails with "No such image: bmo-runner:4.7.2" | The runner image was never built inside `bmo-docker` (the host's images don't count) | `./scripts/build-runner.sh` |
| `bmo-docker` keeps restarting | Rootless Docker needs `/dev/net/tun` and `privileged` | Check `ls /dev/net/tun` on Unraid; keep `privileged: true` |
| Run fails while cloning, "repo host ... is not in BMO_REPO_HOSTS" | The host isn't allowed | Add it to `BMO_REPO_HOSTS` |
| Clone of a private Forgejo repo asks for a password | No token for that host | Set `BMO_GIT_TOKEN` (read-only) and add the host to `BMO_GIT_TOKEN_HOSTS` |
| "all 3 run slots are busy" | `BMO_MAX_RUNS` live runs | Stop one on the dashboard, or raise the limit if the Xeon has room |
| Live view is black | The game hasn't been started in the run yet | Call `run_project`, or wait for the agent to |
| Frame rate is very low | CPU rendering | Expected; see [gpu.md](gpu.md) |
| A run ended by itself | `BMO_IDLE_LIFE` (no tool calls) or `BMO_MAX_LIFE` | The reason shows on the run page; raise the limits in `.env` |

## What a run can reach

Each run is a container in `bmo-docker` with all Linux capabilities dropped,
`no-new-privileges`, a memory, CPU and process limit, and no folders from
Unraid mounted. The project is copied in, never mounted. Runs can reach the
network through `bmo-docker` (the same as any container), which a game that
downloads things needs. Locking runs off the LAN is a later step.
