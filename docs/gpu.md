# GPU runs (AMD MI50 #2)

Runs render on the CPU (Mesa llvmpipe) until they need more, then on the
GPU: see [resources.md](resources.md) for when a run moves. This page is
about the GPU itself.

## The card

The homelab's **MI50 #2** (PCI `b1:00.0`, `/dev/dri/card3` and
`/dev/dri/renderD130`). MI50 #1 stays with the language models, and the
Tesla P4 with Plex, Immich and Unmanic.

AMD is the easy card for B.M.O: rootless Docker only has to pass the device
files in, and the runner image already has Mesa's Vulkan driver (RADV), which
knows the MI50 as `VEGA20`. The P4 would need the NVIDIA toolkit set up for
rootless Docker and a GPU-backed X server first (see the end of this page).

## Turn it on

In `.env`:

```bash
COMPOSE_FILE=docker-compose.yml:docker-compose.amd-gpu.yml   # gives bmo-docker the card
BMO_GPU=amd
BMO_GPU_NAME="AMD MI50 #2"
BMO_GPU_DEVICES=/dev/kfd,/dev/dri/card3,/dev/dri/renderD130
BMO_GPU_STATUS_ID=amd1                                       # the card's id in gpu-status
```

Then `docker compose up -d --build` (and `--profile runner` if you use forgeplay).

## How it renders

The run's virtual screen is Xvfb, which has no DRI3, so a GPU can't present
to it directly. GPU runs set `MESA_VK_WSI_DEBUG=sw`: Godot renders with
Vulkan on the MI50 (`Using Device #0: AMD - AMD Radeon Graphics (RADV
VEGA20)` in the log), and Mesa copies each frame to the screen on the CPU.

- Heavy scenes run much faster than on the CPU.
- The copy costs a little CPU per frame and caps very light scenes at
  roughly 70 fps at 1280x720, so a tiny demo can show *more* fps on the CPU.
  Read GPU numbers as "what the scene costs", not "the monitor's refresh".
- Exact numbers for light scenes need a GPU-backed screen instead of Xvfb
  (a headless Wayland compositor such as `sway` with `wayvnc`); that is a later step.
- **Only Vulkan games use the GPU so far.** Games on Godot's Compatibility
  renderer (OpenGL, like the demo game) still draw with llvmpipe on a GPU run,
  because OpenGL on Xvfb is software only. `bmo_run_report` says so when it
  happens. The fix is VirtualGL (it renders OpenGL on the card's EGL device and
  copies frames to Xvfb); a first try with VirtualGL 3.1.5 and
  `-d /dev/dri/renderD130` failed with "Invalid EGL device", so the right
  device name still has to be found.

## Sharing the card

MI50 #2 is also in every job of Forgejo's `gpu` runner (forgebot-2). So:

- Only **one GPU run** is live at a time.
- A run only moves to (or starts on) the GPU while the gpu-status service
  (`BMO_GPU_STATUS_URL`, `http://192.168.20.5:8071/gpu.json`) reports the card
  as not busy: at most 10% load and 1024 MiB of memory in use. If the service
  can't be read, GPU runs are refused; CPU runs always start.
- forgebot-2 jobs run the same check (`gpu-check amd1`). A light game may use
  less than 1 GB, so a CI job could still share the card with it; the card
  time-slices between them.

## What goes wrong

| What you see | Why |
| --- | --- |
| "GPU runs are off" | `BMO_GPU` is empty |
| `BMO_GPU=amd needs BMO_GPU_DEVICES` at start | Set the device list |
| GPU run shows `llvmpipe` in the log | `bmo-docker` has no card: add `docker-compose.amd-gpu.yml` to `COMPOSE_FILE` |
| "vulkan: No DRI3 support detected" | Expected on Xvfb; ignore it when the next line names RADV |
| A GPU run logs `OpenGL ... llvmpipe` | The game uses the Compatibility renderer; see "Only Vulkan games use the GPU so far" |
| The GPU's name ends at `#` | Quote it in `.env`: `BMO_GPU_NAME="AMD MI50 #2"` |
| "the MI50 #2 is busy right now" | A CI job or another app is using it; the run stays on the CPU |
| "a GPU run is already live" | One GPU run at a time |
| "can't read GPU usage from BMO_GPU_STATUS_URL" | The gpu-status container is down |

## The P4 (not set up)

`BMO_GPU=nvidia` still works in the code (Docker's NVIDIA device request),
but `bmo-docker` would need the NVIDIA Container Toolkit for rootless Docker
(`no-cgroups = true`), and Godot would need an X server that renders on the
card (Xorg with the NVIDIA driver and a virtual screen, or VirtualGL).
