# GPU runs (NVIDIA P4)

**On hold (2026-11-28).** Runs render on the CPU, which is fine for checking
behaviour. GPU runs come back only if CPU rendering turns out to cost too much
power. The plan below is kept for then.

Status: **not tested yet on real hardware.** The lab accepts `gpu: "nvidia"`
when `BMO_GPU=nvidia` is set and asks Docker for one NVIDIA GPU, but the
runner image still renders through Xvfb, which has no GPU. Expect these steps
before GPU frame rates are real.

## The plan

- **Card:** the NVIDIA P4. The MI50s stay on Argos and your models.
- **Sharing:** the P4 also serves Forgejo's `gpu` runner (forgebot-2). Run
  one GPU test at a time and avoid starting one while a `gpu` job runs.
- **Driver in B.M.O's Docker:** the inner Docker in `bmo` is rootless. It needs the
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
| Run fails with "could not select device driver nvidia" | The NVIDIA toolkit is not set up for `bmo` |
| GPU run shows `llvmpipe` in the log | The display still renders on the CPU (the step above is missing) |
