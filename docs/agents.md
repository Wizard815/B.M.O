# Connecting agents

B.M.O is one MCP server for every agent, over streamable HTTP:

- URL: `http://<unraid>:8070/mcp` (or `http://bmo:8070/mcp` from `ai_net`)
- Header: `Authorization: Bearer <BMO_TOKEN>`

Each agent gets its own session and its own current run, so Hermes and Claude
Code can test two games at once. The dashboard shows who started each run and
who made each tool call.

## Tools

B.M.O's own tools:

| Tool | What it does |
| --- | --- |
| `bmo_start_run` | Clone `repo` at `ref` (or use the demo game), start a run, wait until it's ready. Optional `path` (folder with `project.godot`), `label`, `gpu`, `gpu_order`, `cpu_node` (see GPUs below), and weaker-hardware limits: `profile`, `cpus`, `memory_mb`, `fps_cap` |
| `bmo_list_runs` | Recent runs with state, errors and frame rate |
| `bmo_use_run` | Switch to another live run, e.g. one you started on the dashboard |
| `bmo_run_report` | GPU (`gpu`, `renderer`, `gpu_reason`, and whether the run moved), errors and warnings from the logs, frame rate, CPU cores and memory used (average and peak against the limits), failed calls, screenshot links |
| `bmo_playtest` | Run B.M.O's playtest bot: `level` basic (press every button, mash keys), todo (a to-do list), advanced (plus a preset test, animation, looks, movement and health checks). Both run the game's `bmo/playtest.gd`, `bmo/tests/*.gd` and `bmo/replays/*.gd`. Takes `preset` (auto, menus, platformer, topdown, 3d, none) and `rounds` (1-5). See [playtest.md](playtest.md) |
| `bmo_template` | Starter files: todo, game_test, bmo_events, agent, vision_goals ([tests-guide.md](tests-guide.md)) |
| `bmo_vision_models` | The models the vision playtest can use (level `vision`: a model such as Lumine2 plays by sight, [vision.md](vision.md)) |
| `bmo_scan` | What the running game has: buttons (and whether anything is connected), input actions, the player, health and resource values, its `bmo/` tests. Use it before writing a test |
| `bmo_todo_to_test` | Turn a to-do list into a `bmo/tests/<name>.gd` file |
| `bmo_replay_test` | A note's recorded inputs as a replay test file for the game's `bmo/replays/` |
| `bmo_note` | File playtester feedback: `kind` (crash, control, glitch, animation, numbers, too_hard, cramped, looks_bad, slow, other), `text`, `where`, `severity`; takes a screenshot |
| `bmo_feedback` | Every note on the run, grouped by kind, unverified and replayable marks, what's new since the last run, and how the latest playtest went |
| `bmo_stop_run` | End the run and delete its container |

Plus every Godot MCP Runtime tool, passed through to the run: `run_project`,
`take_screenshot`, `simulate_input`, `get_ui_elements`, `run_script`,
`get_debug_output`, `profile_project`, `start_profiler` / `stop_profiler`,
`render_movie`, the scene and node editing tools, `validate`, and more.
`projectPath` is filled in by the run, and each takes an optional `run_id`.
The editor and project-switching tools are left out.

The server also offers two MCP prompts:

- **playtest** (argument `goals`): the brief for an agent to play the game
  as a first-time player and file notes. An agent's notes stay unverified
  until a person confirms them.
- **write_playtest** (argument `what`): for the agent building the game. It
  writes a `bmo/tests/<feature>.gd` test for what it just made, runs a
  playtest, and fixes what B.M.O finds.

`bmo_start_run` takes `"playtest": {"level": "advanced"}` to start a
playtest as soon as the game is up.

A typical test:

1. `bmo_start_run` with `repo` and `ref`
2. `run_project` with `profiling: true`
3. `get_ui_elements`, `simulate_input`, `take_screenshot`, as many times as needed
4. `profile_project` for a frame-rate window, `get_debug_output` for errors
5. `bmo_run_report`, then `bmo_stop_run`

Edits made with the scene tools change only the run's copy of the project.
Commit real changes to the repo, then start a new run.

## GPUs

A run starts on the CPU. If the game keeps the CPU maxed or runs under 30
FPS, B.M.O moves it to the first free GPU (P4 first, then MI50 #2, unless
`gpu_order` says otherwise). The run id stays the same and the game is
started again there. If no GPU is free, it stays on the CPU and the report
says so.

- `gpu: "cpu"`: never a GPU.
- `gpu: "gpu"`: the first free GPU now, the CPU if none is free.
- `gpu: "p4"`, `"mi50"` or `"codebox/mi50"`: that GPU (`machine/kind`).
- `gpu_order: ["mi50", "p4"]`: try these, in this order.

`bmo_run_report` shows what Godot draws with (`renderer`). Games on the
Compatibility (OpenGL) renderer draw on the CPU even on a GPU. Details in
[gpu.md](gpu.md).

## Testing on weaker hardware

Start the run with a `profile`, or exact `cpus` and `memory_mb`:

| Profile | CPU | Memory |
| --- | --- | --- |
| `server` (default) | `BMO_RUN_CPUS` | `BMO_RUN_MEMORY_MB` |
| `desktop` | 4 cores | 8 GB |
| `laptop` | 2 cores | 4 GB |
| `low-end` | 1 core | 2 GB |
| `potato` | half a core | 1 GB |

`fps_cap` sets Godot's `max_fps` in the run's copy of the project, e.g. 30
to see how the game plays locked at 30. Runs without `fps_cap` get the lab's
default cap (`BMO_FPS_CAP`, 60) to save power; pass `fps_cap: -1` to measure
the top frame rate.

The lab shares the server, so a start can be refused when the server is busy
or the lab's cores are all held by other runs. The message says which. Pick a
smaller profile, stop a run you're done with, or try again in a few minutes.

What the limits do: Docker caps the CPU time and memory the run may use, so
the game gets less of the Xeon, and is killed if it goes over the memory
limit (the run log says so). It does not make each core slower or the
graphics weaker. On CPU rendering the limit also slows drawing, so a low
profile there exaggerates; on a GPU run it limits only the game's own work.

The dashboard draws CPU cores and memory over the run against the limit, so
you can see whether the game hit the ceiling.

## Hermes

In the Hermes profile's `config.yaml`:

```yaml
mcp_servers:
  bmo:
    url: http://192.168.20.5:8070/mcp
    headers:
      Authorization: "Bearer <BMO_TOKEN>"
```

Hermes Studio: MCP page, add a server with the same URL and header.

## Claude Code

```bash
claude mcp add --transport http bmo http://192.168.20.5:8070/mcp \
  --header "Authorization: Bearer <BMO_TOKEN>"
```

## Forgejo CI

A workflow step can call the MCP endpoint with curl. Use a token kept in the
repo's secrets, never in the workflow file. `scripts/ci-smoke.sh` in this repo
does a start, run, screenshot, report and stop, and fails the job when the
report has errors:

```yaml
- name: Smoke test in B.M.O
  env:
    BMO_URL: http://192.168.20.5:8070
    BMO_TOKEN: ${{ secrets.BMO_TOKEN }}
  run: ./scripts/ci-smoke.sh "${{ github.server_url }}/${{ github.repository }}" "${{ github.sha }}"
```

## Watching

Every tool result from `bmo_start_run` carries a `dashboard` link to the run.
Click inside the live view to take over the keyboard and mouse; agents' input
goes to the same game, so tell the agent before you play.
