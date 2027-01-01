# Any engine: exported builds (Unity, Unreal, Godot exports)

B.M.O can test a finished Linux build from any engine, not only a Godot
project. It starts the game on the run's virtual screen and plays it from
outside, like a person: keys and mouse through the screen, screenshots, and
the game's own log. Nothing is added to the game.

## What works on a build

| Level | On a build |
| --- | --- |
| 1 · Button masher | Yes: random keys (WASD, arrows, Space, Enter, Shift, Ctrl, E, Q, F, R, Tab, 1–3, sometimes Escape), clicks and mouse moves. Notes crashes, error lines, a screen that stops changing, and `[bmo]` events. |
| 2 · To-do list | No: it finds buttons and nodes inside a Godot game. |
| 3 · Advanced checks | No: same reason. |
| 4 · An agent plays it | Yes, with `run_project`, `take_screenshot`, `simulate_input` (keys and screen positions), `get_debug_output`, `stop_project`. |
| 5 · A model plays by sight | Yes. B.M.O pauses the whole game (it stops the process) while the model looks, then lets it run 200 ms. |

There is no frame-rate chart for builds (B.M.O can't look inside them).
CPU and memory still show.

## Start one

On the dashboard pick **Exported game, any engine**, then give a link to the
`.zip` or `.tar.gz` (a Forgejo or GitHub release download works) or upload
the file. B.M.O finds the program by itself; type it in **Program** if it
picks the wrong one.

Over the API or MCP:

```json
{"build": "https://forgejo.home/you/game/releases/download/v1/game-linux.zip", "playtest": {"level": "basic"}}
```

- `build`: a link, `"upload:<id>"` from `POST /api/builds`, or `"repo"`
  when the git repo (`repo`, `path`) holds the export.
- `exe`: the program inside the build, e.g. `Game.x86_64`.
- `args`: extra options for the game, e.g. `["-skipintro"]`.

Upload: `curl -X POST -H "Authorization: Bearer $BMO_TOKEN" -H "Content-Type: application/octet-stream" --data-binary @game.zip "http://bmo:8070/api/builds?name=game.zip"`.
Uploads are kept 7 days.

## How B.M.O finds and starts the game

| Engine | It looks for | It adds |
| --- | --- | --- |
| Unity | `Game.x86_64` next to `UnityPlayer.so` or `Game_Data/` | `-screen-fullscreen 0 -screen-width 1280 -screen-height 720 -logFile -` |
| Unreal | `Game.sh` next to `Game/Binaries/Linux` | `-windowed -ResX=1280 -ResY=720 -stdout -FullStdOutLogOutput -nosplash -nosound` |
| Godot export | `game.x86_64` next to `game.pck`, or one program with the pack inside (Embed PCK) | `--resolution 1280x720 --position 0,0 --audio-driver Dummy` |
| anything else | the first Linux program (ELF) | nothing |

Crash handlers and `.so` libraries are skipped. Errors in the log are read
for each engine: Unity exceptions and crash reports, Unreal `LogX: Error:`,
fatal errors and failed asserts, Godot's `ERROR:`. A crash (for example a
segmentation fault) is its own error line and a blocker note.

## Tell B.M.O what happens in the game

Any engine can print the same `[bmo] {json}` lines Godot games use
([playtest.md](playtest.md)), and B.M.O checks them on every level:

```csharp
// Unity
Debug.Log("[bmo] {\"bmo\":\"damage\",\"who\":\"player\",\"before\":100,\"amount\":10,\"after\":90,\"max\":100}");
```

```cpp
// Unreal
UE_LOG(LogTemp, Display, TEXT("[bmo] {\"bmo\":\"death\",\"who\":\"player\"}"));
```

The line must start with `[bmo] `, or come right after Unreal's own prefix
(`LogTemp: Display: [bmo] ...`).

In a Godot release build, turn on **Flush stdout on print**
(`application/run/flush_stdout_on_print` in `project.godot`). Without it,
the lines stay in the game's buffer and B.M.O never gets them.

## What goes wrong

- **"this build is for Windows"**: B.M.O runs Linux builds only. In Unity:
  File → Build Profiles → Linux. In Unreal: Platforms → Linux → Package
  (needs the Linux toolchain).
- **The game exits as it starts**: read the game log on the run page.
  Unity: often a missing graphics API. Runs render on the CPU (Mesa
  llvmpipe for OpenGL, lavapipe for Vulkan): turn on OpenGL Core in Unity's
  player settings, or keep Vulkan and expect it to be slow. Unreal 5 needs
  Vulkan; on the CPU it is very slow (a few frames a second). GPU runs are
  on hold.
- **A Godot game crashes (segmentation fault) while it starts**: runs
  draw on the CPU, and Godot's Vulkan renderer can crash there (seen with
  a shader warm-up screen). The crash note says so. Run again with
  `"args": ["--rendering-driver", "opengl3"]`: if it still crashes, it's
  the game.
- **"terminated, code 143" notes**: older B.M.O counted its own restart
  between rounds as a crash. Fixed; ignore them on old runs.
- **Keys do nothing**: the game must have keyboard focus. B.M.O puts the
  mouse on the screen's middle when the game starts; a launcher or a
  "press any key" screen needs a click first (agents: `mouse_button`).
- **The window is the wrong size**: pass the engine's own size options in
  `args`.
- **Timing in the vision playtest**: the game is paused between steps. It
  sees one long frame when it wakes, so physics can jump a little. Unity
  caps a frame at 1/3 s by default; Unreal clamps too.
- **No network**: runs are offline. A game that needs to sign in or
  download at start will stop there.
- **Big builds**: the limit is `BMO_BUILD_MAX_MB` (4096 by default) for the
  archive, four times that unpacked.
