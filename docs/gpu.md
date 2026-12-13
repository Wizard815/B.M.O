# GPU runs

Runs start on the CPU (Mesa llvmpipe). A run that needs more moves to a
free GPU by itself. Workshop owns the cards and picks which one is free;
B.M.O only says which ones it wants, in order.

## The choices

| Choice | What |
| --- | --- |
| `p4` | Tesla P4 (NVIDIA). First in the default order. Godot on it is **untested** |
| `mi50` | MI50 #2 (AMD), Vulkan through Mesa's RADV driver |
| CPU | llvmpipe, software rendering. Always there |

The server has no iGPU. A choice can also name a machine: `codebox/mi50`,
`codebox/cpu`. B.M.O passes machine names to Workshop as they are and only
checks their spelling; Workshop decides what they mean.

`BMO_GPU_ORDER` (default `p4,mi50`) is the order B.M.O asks for, and the
list of GPUs the dashboard offers. `none` turns GPU runs off.

## How a run picks

`bmo_start_run` (or `POST /api/runs`) takes `gpu`:

| `gpu` | What happens |
| --- | --- |
| empty (default) | Start on the CPU. Move to the first free GPU if the game needs it (below) |
| `cpu` | CPU only, never a GPU |
| `gpu` or `auto` | The first free GPU in the order now. The CPU if none is free |
| `p4`, `mi50`, `codebox/mi50` | That GPU. Workshop refuses or queues it if it isn't free |
| `codebox/cpu` | The CPU of that machine, never a GPU |

`gpu_order` (a list, e.g. `["mi50","p4"]`) changes the order for one run.
`cpu_node` (or `BMO_CPU_NODE`) picks the machine for the CPU part. The old
names `nvidia` and `amd` still work: they take the first card of that make
in the order.

## Moving to a GPU

For a default run, B.M.O watches the CPU readings (every 2 s) and the probe's
frame rate (twice a second). Once the game has run `BMO_GPU_SETTLE` (20 s),
it looks at the next `BMO_GPU_WINDOW` (30 s):

- **maxed:** the run used 90% or more of its cores on average
  (`BMO_GPU_MAXED`, 0.9).
- **slow:** the frame rate averaged under `BMO_GPU_MIN_FPS` (30). Not when
  the run's `fps_cap` is below that, and frames at 0 (loading) don't count.

Either one starts a move:

1. B.M.O asks Workshop's GPU list first (`GET /api/gpus`, if Workshop has
   it). If no GPU in the order is free, the run stays on the CPU.
2. It asks Workshop for a new workspace with `gpu: "auto"`, the order,
   and the same project and limits.
3. If Workshop gave a GPU, B.M.O copies the project in, waits for the
   runner, and switches the run over. The run id stays the same, so agents'
   calls keep working. If a game was running (`run_project`), B.M.O starts
   it again there. The old workspace closes.
4. If Workshop put it on the CPU, B.M.O closes the new workspace, keeps the
   old one, and says "no free GPU" with Workshop's reason. It asks again at
   most every `BMO_GPU_RETRY` (2 min).

A run moves once at most. The run log, the dashboard and `bmo_run_report`
say what happened, e.g. `moved to mi50: CPU maxed (1.9/2 cores)` or
`moved to codebox/mi50: fps 12 < 30`, with Workshop's reason. A move may
land on another machine; that works the same way.

## MI50 #2: how it renders

The run's screen is Xvfb, which has no DRI3, so a GPU can't show frames on
it directly. On an AMD card B.M.O sets `MESA_VK_WSI_DEBUG=sw`: Godot renders
with Vulkan on the MI50 (`Using Device #0: AMD - AMD Radeon Graphics (RADV
VEGA20)` in the log), and Mesa copies each frame to the screen on the CPU.

- Heavy scenes run much faster than on the CPU.
- The copy costs a little CPU per frame and caps very light scenes at about
  70 fps at 1280x720. A tiny demo can show *more* fps on the CPU.
- **Only Vulkan games use the GPU so far.** Games on Godot's Compatibility
  renderer (OpenGL, like the demo game) still draw with llvmpipe on a GPU
  run, because OpenGL on Xvfb is software only. B.M.O says so, and doesn't
  move such a game for a low frame rate (only for maxed cores).

The runner image has `libvulkan1` and `mesa-vulkan-drivers` (RADV). Nothing
else is needed in the image. Workshop passes the card's device files in
(and the group that may open them).

When Workshop picks the card under `auto`, B.M.O only learns which one once
the workspace is up. So the setting goes in the go-ahead file
(`/work/.bmo-go`), which the runner reads before it starts Godot. Only
`MESA_VK_WSI_DEBUG` and `BMO_GPU_KIND` are taken from it.

## P4: untested

On an NVIDIA card B.M.O sets `NVIDIA_DRIVER_CAPABILITIES=graphics,compute,utility`
(the default is compute only, so no Vulkan) and `NVIDIA_VISIBLE_DEVICES=all`
when the P4 is asked for by name. With `auto` it sets only the
capabilities, since the card isn't known yet. The NVIDIA Vulkan driver comes
from the host through the NVIDIA runtime; it is not in the image.

Nobody has run Godot on the P4 in B.M.O yet. The report shows the renderer
Godot names in its log, so trust that line, not the GPU name.

## What you see

| What you see | Why |
| --- | --- |
| Renderer `... on llvmpipe` on a GPU run | The card isn't reaching the run (Workshop's device setup), or the NVIDIA Vulkan driver is missing |
| `OpenGL Compatibility on llvmpipe` | The game uses the Compatibility renderer; see above |
| "vulkan: No DRI3 support detected" | Expected on Xvfb; ignore it when the next line names RADV |
| "no free GPU: ..." | Every GPU in the order is busy; the run stays on the CPU and B.M.O asks again later |
| "GPU runs are off" | `BMO_GPU_ORDER` is `none` |

## Standalone

Without Workshop there is no picking and no moving. `BMO_GPU=nvidia` allows
`gpu: "gpu"` runs on B.M.O's own Docker (NVIDIA device request), which needs
the NVIDIA Container Toolkit set up for rootless Docker.
