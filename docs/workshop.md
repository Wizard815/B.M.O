# B.M.O on Workshop

Workshop is the house's place for throwaway containers. B.M.O sends its
Godot test runs there as the caller `bmo`, with its own key and limits.
Workshop owns the containers, the queue, the budget and the history. B.M.O
keeps the Godot Dashboard, the MCP endpoint, steps, screenshots, logs and
frame rates.

## How a run goes

1. An agent (or you) starts a run on B.M.O, as before.
2. B.M.O clones the repo, then asks Workshop for a workspace from the
   `bmo-runner` image, with the run's CPUs and memory, `ports: [7070, 6080]`
   (the runner API and the noVNC live view) and `network: false`.
3. Workshop may queue it until there is room. The dashboard shows "waiting in
   Workshop's queue".
4. When the workspace is ready, B.M.O copies the project in (a `.tar.gz` in
   32 MB pieces) and unpacks it. The runner waits for that, then imports and
   starts Godot.
5. Tool calls, logs, frame rates and the live view go through Workshop's port
   proxy (`/api/runs/<id>/port/7070/...`) with B.M.O's key. Workshop drops
   the key before the request reaches the run. CPU and memory come from
   Workshop's readings.
6. Stopping the run (or B.M.O's idle and life limits) closes the workspace.
   If Workshop ends it first (its own time limit, someone pressed Close), B.M.O
   ends the run and says why.

B.M.O needs no Docker of its own in this setup, and no privileged mode.

## Set it up

In Workshop's `.env`:

```bash
WORKSHOP_KEY_BMO=<openssl rand -hex 32>
WORKSHOP_LIMITS_BMO=cpus=4,memory_mb=8192,minutes=20,runs=3,workspaces=3,hours=2,network=off,ports=on,images=bmo-runner:*,backends=local
```

`runs` and `workspaces` should be at least `BMO_MAX_RUNS`. `cpus` and
`memory_mb` should cover the biggest profile you use (`BMO_RUN_MAX_CPUS`,
`BMO_RUN_MAX_MEMORY_MB`). `hours` must be longer than `BMO_MAX_LIFE` plus 15
minutes. GPU runs: give `bmo` the cards here (e.g. `gpus=p4,mi50`); B.M.O asks for
them in `BMO_GPU_ORDER` ([gpu.md](gpu.md)).

In B.M.O's `.env`:

```bash
BMO_WORKSHOP_URL=http://workshop:8175
BMO_WORKSHOP_KEY=<the same key>
```

Build the runner image inside Workshop's Docker (from this repo):

```bash
./scripts/build-runner.sh        # docker exec into the container "workshop"
```

Then `docker compose up -d --build` here.

## What goes wrong

| What you see | Why | Fix |
| --- | --- | --- |
| "Workshop refused BMO_WORKSHOP_KEY" | The keys don't match | Copy `WORKSHOP_KEY_BMO` into `BMO_WORKSHOP_KEY` |
| "bmo may not serve ports from workspaces" | `ports=on` is missing from `WORKSHOP_LIMITS_BMO` | Add it |
| "bmo may not use image bmo-runner:4.7.2" | The image glob doesn't match | `images=bmo-runner:*` |
| "may keep a workspace N hours at most" | Workshop's `hours` is shorter than B.M.O's runs | Raise `hours`, or lower `BMO_MAX_LIFE` |
| Run fails with "couldn't get the image" | The runner image isn't in Workshop's Docker | `./scripts/build-runner.sh` |
| Run waits a long time in the queue | Workshop's budget is busy (other callers, or its busy-load wait) | Watch L.A.B's (Live Argos Board) Workshop page; stop a run there |
| "the project is ... over BMO_MAX_PROJECT_MB" | A big game | Raise `BMO_MAX_PROJECT_MB`, or test a smaller export |

Runs have no network at all: B.M.O clones the repo itself and copies it in,
and Workshop reaches the runner's ports through exec, not a network. A game
that needs the internet during a test won't get it. In the standalone setup
(`docker-compose.standalone.yml`) runs still reach the network.

## What B.M.O uses of Workshop's GPUs

- Request: `gpu` (`"auto"`, `"none"`, or a choice like `"p4"` or
  `"codebox/mi50"`), `gpu_order` (a list, with `"auto"`), `cpu_node`.
- Run: `gpu` (the kind it got, on the run or in its `spec`; empty = CPU),
  `gpu_reason`, `node`.
- `GET /api/gpus`: `{"gpus":[{"kind","node","where","free","why",...}]}`.
  Optional; a 404 is fine.

All these names sit in one block at the top of `internal/lab/workshop.go`.

## Seeing B.M.O runs elsewhere

Workshop's history keeps every B.M.O run, titled `B.M.O: <label> (<run id>)`.
The labs L.A.B (Live Argos Board) Workshop page tags them "Godot test" and, with
`workshop: bmo_url:` set, links each one to its run on the Godot Dashboard.
