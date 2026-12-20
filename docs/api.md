# HTTP API

Send `Authorization: Bearer <token>`. `BMO_READ_TOKEN` can use the GET
routes; changing anything needs `BMO_TOKEN`.

| Route | What |
| --- | --- |
| `GET /api/runs?limit=100` | Runs, newest first, with roll-ups: steps, errors, warnings, shots, samples, avg_fps, min_fps, max_process_ms, profile, cpus, memory_mb, fps_cap, avg_cores, max_cores, max_mem_mb, notes, and the GPU: gpu (kind, empty = CPU), node, gpu_mode, gpu_order, cpu_node, gpu_reason, renderer, moved, moved_at, gpu_note |
| `GET /api/runs/{id}` | One run and its steps (tool, who called it, arguments, result summary, time, screenshot number) |
| `GET /api/runs/{id}/logs?after=0&level=warning` | Log lines (src: godot, import, mcp, runner; level: error, warning, info) |
| `GET /api/runs/{id}/samples?after=0` | Probe rows: t, launch, fps, process_ms, physics_ms, draw_calls, objects, nodes, mem_mb, vram_mb |
| `GET /api/runs/{id}/usage?after=0` | CPU and memory readings every 2 s: at (unix ms), cores, mem_mb |
| `GET /api/runs/{id}/shots/{n}` | Screenshot PNG |
| `POST /api/runs` | Start a run: `{"repo","ref","path","label","gpu","gpu_order","cpu_node","profile","cpus","memory_mb","fps_cap","playtest","build","exe","args"}`. `gpu`: empty (CPU first), `cpu`, `gpu`/`auto`, or a choice like `p4` or `codebox/mi50`; `gpu_order` is a list ([gpu.md](gpu.md)); `playtest` takes the same fields as below and starts once the game is up; `build` tests an exported game from any engine ([builds.md](builds.md)) |
| `POST /api/builds?name=game.zip` | Upload a build (`.zip`, `.tar.gz`) as the raw body with `Content-Type: application/octet-stream`; returns `{"build":"upload:<id>"}` for `POST /api/runs` |
| `POST /api/runs/{id}/stop` | End a run |
| `GET /api/runs/{id}/notes` | Playtester feedback (kind, severity, text, where, by, source, shot, step, repro, verified) plus the kinds, presets, the latest playtest `compare` (previous run, new and gone notes), `challenges` (what, tries, done, fails, rate, hard), `pass_rate` and `playtests` (finished playtests with `did`, `video`) |
| `POST /api/runs/{id}/notes` | Add a note: `{"kind","text","where","severity","screenshot":true}` |
| `GET /api/runs/{id}/notes/{n}/replay.gd` | The note's inputs as a replay test (read token works) |
| `GET /api/runs/{id}/replays.zip` | Every replay test on the run, in a `bmo/replays/` folder (read token works) |
| `GET /api/templates`, `GET /api/templates/{name}` | Starter files for each playtest level (read token works) |
| `GET /api/vision` | Whether the vision playtest is set up, its server type and models |
| `GET /api/runs/{id}/scan` | What the running game has: buttons, actions, player, health and resource values, tests |
| `POST /api/todo.gd` | `{"todo","name"}`: a to-do list as a game test file for `bmo/tests/` |
| `POST /api/runs/{id}/notes/{n}/verify` | Mark an agent's note as seen by a person |
| `DELETE /api/runs/{id}/notes/{n}` | Remove a note |
| `GET /api/plans`, `POST /api/plans`, `DELETE /api/plans/{id}`, `POST /api/plans/{name or id}/run`, `GET /api/plan-runs/{id}` | Test plans and plan runs ([plans.md](plans.md)) |
| `GET /api/repos`, `/api/repos/branches`, `/api/repos/files` | Repo, branch, folder and build pick lists (full token) |
| `POST /api/runs/{id}/todo-help` | The to-do helper: `{"goal","todo"}` → lines that parse, dropped lines, warnings |
| `GET /api/runs/{id}/videos/{n}` | A playtest's video (read token works) |
| `POST /api/runs/{id}/playtest` | Start a playtest: `{"level":"basic|todo|advanced|vision","seconds","rounds","preset","todo","script","player","scene","keep_game","seed","model","goal","mode","game","no_report"}` ([playtest.md](playtest.md)) |
| `GET /api/info` | Runner image, limits, live runs, MCP address, `gpu_order`, `cpu_node`, `gpus` (Workshop's GPU list, when it has one), and `budget`: cores and memory held by live runs out of the totals, server load per core, busy limit, default FPS cap |
| `POST /mcp` | The MCP endpoint (see [agents.md](agents.md)) |

## Overseer

Overseer can poll `GET /api/runs` with `BMO_READ_TOKEN` and fetch the steps,
logs and samples of finished runs. Steps hold the exact tool calls agents made
and what came back, which is useful training data for how models test games.
Runs carry the MCP client name (`by`), not a person's name.
