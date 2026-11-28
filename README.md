# B.M.O

B.M.O is a Godot test lab for the homelab. Agents (Hermes, Claude Code,
Forgejo CI, anything that speaks MCP) start throwaway test runs of a game over
one shared MCP endpoint. Each run is a fresh container with Godot, a virtual
screen and [Godot MCP Runtime](https://github.com/Erodenn/godot-mcp-runtime),
so an agent can run the game, take screenshots, press keys, click buttons, run
GDScript in the live game and profile it. People watch on the **Godot
Dashboard**: a live view of the game, logs, frame rate over time, and every
step the agent took with its screenshots.

![A run on the Godot Dashboard](docs/images/run.png)

## How it fits together

```
Hermes / Claude Code / Forgejo CI ──MCP──┐
You, in a browser ──────────────────────>│ bmo (Go, :8070)
                                          │  shared MCP endpoint, run manager,
                                          │  Godot Dashboard, SQLite run store
                                          │
                                          ▼ starts and removes run containers
                               bmo-docker (rootless Docker, its own daemon)
                                 ├─ run: Godot + Xvfb + noVNC + MCP Runtime
                                 └─ run: ...            (deleted when done)
Overseer ── reads /api/runs with a read-only token
Forgejo ── runs-on: godot jobs ──> forgeplay-1 (optional) ──> jobs in bmo-docker
```

- `cmd/bmo`: the lab. Clones the project, starts a run container, passes
  tool calls through, records steps, logs and frame-rate samples, and serves
  the dashboard.
- `cmd/bmo-runner`: runs inside each run container. It adds a small probe
  autoload to the run's copy of the project (frame rate, process time, draw
  calls, nodes and memory twice a second) and turns on Godot's file log, then
  keeps Godot MCP Runtime going.
- `runner/`: the runner image, the probe and a small demo game.
- `forgeplay-1` (optional, `docker compose --profile runner`): a Forgejo
  Actions runner whose `runs-on: godot` jobs run in `bmo-docker` with Godot,
  see [docs/forgejo-runner.md](docs/forgejo-runner.md).

The lab only talks to its own Docker sidecar (`bmo-docker`), never to
Unraid's Docker socket, so a run cannot see or touch your other containers.

## Quick start (Unraid)

```bash
git clone https://github.com/Wizard815/B.M.O && cd B.M.O
cp .env.example .env          # set BMO_TOKEN: openssl rand -hex 32
docker compose up -d
./scripts/build-runner.sh     # builds the runner image inside bmo-docker
```

Open `http://<unraid>:8070`, sign in with `BMO_TOKEN`, and press **Start run**
with no repo to try the demo game. Then connect an agent: see
[docs/agents.md](docs/agents.md).

## Docs

- [docs/setup.md](docs/setup.md): install, update, Godot versions, what goes wrong
- [docs/agents.md](docs/agents.md): connect Hermes, Claude Code, Studio and Forgejo CI
- [docs/config.md](docs/config.md): every `BMO_*` setting
- [docs/resources.md](docs/resources.md): CPU, memory, the move to the GPU and overdrive (`bmo_compute`)
- [docs/gpu.md](docs/gpu.md): GPU runs on the AMD MI50
- [docs/forgejo-runner.md](docs/forgejo-runner.md): B.M.O as a Forgejo runner for game repos
- [docs/api.md](docs/api.md): the HTTP API (for Overseer)

## Frame rates and resources

Every run starts like a typical player's PC: 6 cores and 16 GB, rendering on
the CPU (Mesa llvmpipe). While the game is pegged it gets more, up to a hard
cap of 10 cores and 32 GB. A game that stays maxed out there moves to the GPU
(AMD MI50 #2), back at 6 cores and 16 GB. For a game that is too heavy even
then, an agent can call `bmo_compute`, BMO's compute skill: overdrive with 24
cores, 64 GB and the GPU. *"This does compute!"* See
[docs/resources.md](docs/resources.md).

CPU frame rates are much lower than on a real graphics card, so the dashboard
labels every run with its renderer and its current limits.

## Development

```bash
go test ./...                      # unit tests, with a fake Docker and a fake runner
docker build -f runner/Dockerfile -t bmo-runner:4.7.2 .
BMO_OPEN=1 BMO_DATA=./build BMO_DOCKER_HOST=unix:///var/run/docker.sock \
  BMO_RUN_HOST=127.0.0.1 BMO_RUN_BIND=127.0.0.1 go run ./cmd/bmo
```

`BMO_OPEN=1` turns the login off. Use it only on your own machine.

## License

B.M.O is source-available under the
[PolyForm Shield License 1.0.0](LICENSE). You can read, run, change and share
it for free, including at work. You can't sell it or offer it as a competing
product or hosted service without permission: open an issue titled
"License request" to ask. [docs/LICENSING.md](docs/LICENSING.md) explains it
in plain English. Godot (MIT) and Godot MCP Runtime (MIT) keep their own
licenses.
