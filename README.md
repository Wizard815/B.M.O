# B.M.O: Button Mashing Operator

B.M.O is a Godot test lab for the homelab. Agents (Hermes, Claude Code,
Forgejo CI, anything that speaks MCP) start throwaway test runs of a game over
one shared MCP endpoint. Each run is a fresh container with Godot, a virtual
screen and [Godot MCP Runtime](https://github.com/Erodenn/godot-mcp-runtime),
so an agent can run the game, take screenshots, press keys, click buttons, run
GDScript in the live game and profile it. People watch on the **Godot
Dashboard**: a live view of the game, logs, frame rate over time, and every
step the agent took with its screenshots, plus CPU and memory use. Runs can be
limited to weaker hardware (laptop, low-end, potato, or exact cores and
memory, with an FPS cap) to see how a game copes. Tests share the server
politely: they're capped as a group, give way to other containers, wait
while the server is busy, and run at 60 FPS unless asked not to
([setup](docs/setup.md#sharing-the-server)).

![A run on the Godot Dashboard](docs/images/run.png)

## How it fits together

```
Hermes / Claude Code / Forgejo CI ──MCP──┐
You, in a browser ──────────────────────>│ bmo (Go, :8070)
                                          │  shared MCP endpoint, run manager,
                                          │  Godot Dashboard, SQLite run store
                                          │
                                          ▼ asks for one workspace per run (key bmo)
                               Workshop (:8175): queue, limits, history, its own Docker
                                 ├─ run: Godot + Xvfb + noVNC + MCP Runtime
                                 └─ run: ...            (closed when done)
Overseer ── reads /api/runs with a read-only token
```

- `cmd/bmo`: the lab. Clones the project, starts a run container, passes
  tool calls through, records steps, logs and frame-rate samples, and serves
  the dashboard.
- `cmd/bmo-runner`: runs inside each run container. It adds a small probe
  autoload to the run's copy of the project (frame rate, process time, draw
  calls, nodes and memory twice a second) and turns on Godot's file log, then
  keeps Godot MCP Runtime going.
- `runner/`: the runner image, the probe and a small demo game (with a few
  bugs on purpose, for the playtests to find).

Every run has a **Feedback** list: playtester notes like "cramped here",
"died too fast", "this button does nothing", "the hands animation is
broken", "the health math is off". B.M.O's playtest bot files them at four
levels (button masher, your to-do list, advanced checks with your own
script, or an agent playing over MCP), and so can you, agents and the game
itself ([docs/playtest.md](docs/playtest.md)). The simple way: start a run with
**Playtest right away** and read the list. Preset tests (menus, platformer,
top-down, 3D) need nothing in the game; a game can ship its own tests in
`bmo/tests/`, and any note B.M.O saw can become a replay test. Level 5 lets a
game-playing model (Lumine2, on Argos's MI50) play by sight, with the game
paused while it thinks ([docs/vision.md](docs/vision.md)).

Workshop runs the containers: B.M.O is a caller there with its own key and
limits, and reaches each run's runner and live view through Workshop
([docs/workshop.md](docs/workshop.md)). Runs never touch Unraid's Docker.
Without Workshop, B.M.O can still run standalone with its own rootless Docker
inside its container (`docker-compose.standalone.yml`).

## Quick start (Unraid)

```bash
git clone https://github.com/Wizard815/B.M.O && cd B.M.O
cp .env.example .env          # set BMO_TOKEN, BMO_WORKSHOP_URL, BMO_WORKSHOP_KEY
./scripts/build-runner.sh     # builds the runner image inside Workshop's Docker
docker compose up -d
```

Open `http://<unraid>:8070`, sign in with `BMO_TOKEN`, and press **Start run**
with no repo to try the demo game. Then connect an agent: see
[docs/agents.md](docs/agents.md).

## Docs

- [docs/workshop.md](docs/workshop.md): runs on Workshop (the key, the limits, what goes wrong)
- [docs/setup.md](docs/setup.md): install, update, Godot versions, what goes wrong
- [docs/tests-guide.md](docs/tests-guide.md): the five playtest levels on one page, with a template for each
- [docs/playtest.md](docs/playtest.md): playtests (button masher, to-do list, advanced checks, an agent) and playtester feedback
- [docs/plans.md](docs/plans.md): test plans (run by button, agent or Forgejo runner), repo pick lists, the watcher, write-ups for every level, the to-do helper, videos
- [docs/vision.md](docs/vision.md): a game-playing model (Lumine2) plays by sight in lockstep; Argos and official-server setups
- [docs/dotnet.md](docs/dotnet.md): C# games (the .NET runner)
- [docs/builds.md](docs/builds.md): any engine: exported Linux builds from Unity, Unreal or Godot
- [docs/agents.md](docs/agents.md): connect Hermes, Claude Code, Studio and Forgejo CI
- [docs/config.md](docs/config.md): every `BMO_*` setting
- [docs/gpu.md](docs/gpu.md): GPU runs (P4, MI50 #2) and moving from the CPU
- [docs/api.md](docs/api.md): the HTTP API (for Overseer)

## Frame rates

Runs render on the CPU by default (Mesa llvmpipe). That is right for "does it
load, does the button work, did an error appear", and it lets several runs go
at once. The frame rate it reports is much lower than on a real graphics card,
so the dashboard labels every run with its renderer. Use GPU runs
([docs/gpu.md](docs/gpu.md)) when the number itself matters.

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
