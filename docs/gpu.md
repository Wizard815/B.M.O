# GPU runs (NVIDIA P4)

Status: **not tested yet on real hardware.** The lab accepts `gpu: "nvidia"`
when `BMO_GPU=nvidia` is set and asks Docker for one NVIDIA GPU, but the
runner image still renders through Xvfb, which has no GPU. Expect these steps
before GPU frame rates are real.

## The plan

- **Card:** the NVIDIA P4. The MI50s stay on Argos and your models.
- **Sharing:** the P4 also serves Forgejo's `gpu` runner (forgebot-2), Plex,
  Immich and Unmanic. B.M.O enforces two rules:
  - Only **one GPU run** is live at a time.
  - With `BMO_GPU_STATUS_URL` set (the homelab's gpu-status service,
    `http://192.168.20.5:8071/gpu.json`), a GPU run only starts while the
    service reports the NVIDIA card as not busy. Busy means more than 10% load
    (video encoding and decoding count, so a Plex transcode does) or more than
    1024 MiB of memory in use. If the service can't be read, GPU runs are
    refused; CPU runs always start.
  - Forgejo's `gpu` jobs run the same check (`gpu-check`), so they wait while a
    B.M.O GPU run holds the card.
- **Driver in the sidecar:** `bmo-docker` is rootless Docker. It needs the
  NVIDIA Container Toolkit set up for rootless use (`no-cgroups = true`), or
  GPU runs can go to a separate rootful Docker on the Unraid host with the
  Unraid NVIDIA plugin.
- **Display:** the P4 has no monitor port. Godot needs an X server that
  renders on the card: Xorg with the NVIDIA driver and a virtual screen
  (`AllowEmptyInitialConfiguration`), or VirtualGL in front of Xvfb. The
  runner picks one when `NVIDIA_VISIBLE_DEVICES` is set.

## What goes wrong

| What you see | Why |
| --- | --- |
| "GPU runs are off" | `BMO_GPU` is not `nvidia` |
| "the Tesla P4 is busy right now" | Plex, Immich, a CI job or another app is using it | Try later, or start the run on the CPU |
| "a GPU run is already live" | One GPU run at a time | Stop it first |
| "can't read GPU usage from BMO_GPU_STATUS_URL" | The gpu-status container is down | Start it, or clear `BMO_GPU_STATUS_URL` to skip the check |
| Run fails with "could not select device driver nvidia" | The NVIDIA toolkit is not set up for `bmo-docker` |
| GPU run shows `llvmpipe` in the log | The display still renders on the CPU (the step above is missing) |
