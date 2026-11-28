# Setup

## Install

1. Clone the repo on Unraid and make `.env`:

   ```bash
   git clone https://github.com/Wizard815/B.M.O /mnt/user/appdata/bmo
   cd /mnt/user/appdata/bmo
   cp .env.example .env
   ```

   Set `BMO_TOKEN` to a long random string (`openssl rand -hex 32`) and
   `BMO_PUBLIC_URL` to the address you open it at.

   Set `BMO_RUN_DNS` to your LAN DNS server (the router, `192.168.20.1`), so
   runs can find local names such as `repo.thefellashub.com`.

2. Start it: `docker compose up -d`. This starts `bmo` (the lab, port 8070)
   and `bmo-docker` (its own rootless Docker). The compose file joins `bmo` to
   `ai_net` too, so Hermes Studio and other apps there can reach it as
   `http://bmo:8070`.

   Everything B.M.O stores goes under `BMO_DIR` (default
   `/mnt/cache/appdata/_data/bmo`): `data/` for the database and screenshots,
   `docker/` for `bmo-docker`'s images and run containers. Keeping them on the
   cache pool means test runs never fill Unraid's `docker.img`.

3. Build the runner image inside `bmo-docker`: `./scripts/build-runner.sh`.
   It downloads Godot and Godot MCP Runtime, so it takes a few minutes the
   first time.

4. Open the dashboard, sign in with `BMO_TOKEN`, and start a run with no repo.
   The demo game should appear in the live view within about 20 seconds.

5. Optional: make B.M.O a Forgejo runner for game repos (`runs-on: godot`):
   see [forgejo-runner.md](forgejo-runner.md).

## Update

```bash
git pull && docker compose up -d --build && ./scripts/build-runner.sh
# with the Forgejo runner: docker compose --profile runner up -d --build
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
| Run fails while cloning, "Could not resolve host" | Containers in `bmo-docker` use `BMO_RUN_DNS` | Set it to your LAN DNS server |
| Clone of a private Forgejo repo asks for a password | No token for that host | Set `BMO_GIT_TOKEN` (read-only) and add the host to `BMO_GIT_TOKEN_HOSTS` |
| "all 3 run slots are busy" | `BMO_MAX_RUNS` live runs | Stop one on the dashboard, or raise the limit if the Xeon has room |
| Live view is black | The game hasn't been started in the run yet | Call `run_project`, or wait for the agent to |
| Frame rate is very low | CPU rendering | Expected; see [gpu.md](gpu.md) |
| A run ended by itself | `BMO_IDLE_LIFE` (no tool calls) or `BMO_MAX_LIFE` | The reason shows on the run page; raise the limits in `.env` |

## What a run can reach

Each run is a container in `bmo-docker` with all Linux capabilities dropped,
`no-new-privileges`, CPU, memory and process limits from bmo-governor
([resources.md](resources.md)), and no folders from Unraid mounted. The project is copied in, never mounted. Runs can reach the
network through `bmo-docker` (the same as any container), which a game that
downloads things needs. Locking runs off the LAN is a later step.

`bmo-docker` listens only on its unix socket in a volume shared with `bmo`
(and `forgeplay-1`). Its command starts with `dockerd` on purpose: when it
starts with a flag, the image's entrypoint also opens an unauthenticated
`tcp://0.0.0.0:2375` listener that anything on the network, a run included,
could use to drive B.M.O's Docker. `bmo-docker` itself is privileged (rootless
Docker needs that to set up its user namespace), so don't put port 8070 on a
public tunnel.
