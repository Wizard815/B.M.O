# HTTP API

Send `Authorization: Bearer <token>`. `BMO_READ_TOKEN` can use the GET
routes; changing anything needs `BMO_TOKEN`.

| Route | What |
| --- | --- |
| `GET /api/runs?limit=100` | Runs, newest first, with roll-ups: steps, errors, warnings, shots, samples, avg_fps, min_fps, max_process_ms, profile, cpus, memory_mb, fps_cap, avg_cores, max_cores, max_mem_mb, and the GPU: gpu (kind, empty = CPU), node, gpu_mode, gpu_order, cpu_node, gpu_reason, renderer, moved, moved_at, gpu_note |
| `GET /api/runs/{id}` | One run and its steps (tool, who called it, arguments, result summary, time, screenshot number) |
| `GET /api/runs/{id}/logs?after=0&level=warning` | Log lines (src: godot, import, mcp, runner; level: error, warning, info) |
| `GET /api/runs/{id}/samples?after=0` | Probe rows: t, launch, fps, process_ms, physics_ms, draw_calls, objects, nodes, mem_mb, vram_mb |
| `GET /api/runs/{id}/usage?after=0` | CPU and memory readings every 2 s: at (unix ms), cores, mem_mb |
| `GET /api/runs/{id}/shots/{n}` | Screenshot PNG |
| `POST /api/runs` | Start a run: `{"repo","ref","path","label","gpu","gpu_order","cpu_node","profile","cpus","memory_mb","fps_cap"}`. `gpu`: empty (CPU first), `cpu`, `gpu`/`auto`, or a choice like `p4` or `codebox/mi50`; `gpu_order` is a list ([gpu.md](gpu.md)) |
| `POST /api/runs/{id}/stop` | End a run |
| `GET /api/info` | Runner image, limits, live runs, MCP address, `gpu_order`, `cpu_node`, `gpus` (Workshop's GPU list, when it has one), and `budget`: cores and memory held by live runs out of the totals, server load per core, busy limit, default FPS cap |
| `POST /mcp` | The MCP endpoint (see [agents.md](agents.md)) |

## Overseer

Overseer can poll `GET /api/runs` with `BMO_READ_TOKEN` and fetch the steps,
logs and samples of finished runs. Steps hold the exact tool calls agents made
and what came back, which is useful training data for how models test games.
Runs carry the MCP client name (`by`), not a person's name.
