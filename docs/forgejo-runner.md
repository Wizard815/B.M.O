# Forgejo runner for games (forgeplay-1)

B.M.O can also be a Forgejo Actions runner. Jobs with `runs-on: godot` run
inside `bmo-docker`, B.M.O's own rootless Docker, in the `bmo-runner` image:
Godot, a virtual screen and Node (so `actions/checkout` works). They never
touch Unraid's Docker, like B.M.O's runs.

Use it for anything a game repo needs on every push:
- run the game headless and fail on script errors
- run unit tests (GUT, gdUnit4) with `godot --headless`
- export builds, once export templates are added to the image

For an interactive test (screenshots, clicking buttons, frame rates), call the
lab from a job instead: see "Smoke test" below.

## Set it up

After B.M.O itself is running and `./scripts/build-runner.sh` has built the image:

```bash
./scripts/setup-forgeplay.sh             # registers forgeplay-1 with Forgejo, writes BMO_DIR/forgeplay/runner-config.yml
docker compose --profile runner up -d   # starts the forgeplay-1 container
```

`setup-forgeplay.sh` registers the runner through the Forgejo container's CLI
(`docker exec Forgejo forgejo forgejo-cli actions register`), so run it on the
Unraid host. The settings it reads from `.env`:

| Variable | Default | What it does |
| --- | --- | --- |
| `BMO_FORGEPLAY_NAME` | `forgeplay-1` | Runner and container name |
| `BMO_FORGEPLAY_LABEL` | `godot` | The `runs-on:` label it accepts |
| `BMO_FORGEJO_URL` | `http://192.168.20.5:3030/` | Forgejo address the runner connects to |
| `BMO_FORGEJO_CONTAINER` | `Forgejo` | Container to run the registration in |
| `BMO_RUNNER_IMAGE` | as for runs | Job image (limits come from bmo-governor) |

Run it again with `--force` to register again, for example after changing
the label. The old entry then shows as offline in Forgejo's runner list and
can be deleted there.

## A workflow

```yaml
# .forgejo/workflows/godot.yml
on: [push, workflow_dispatch]
jobs:
  headless:
    runs-on: godot
    steps:
      - uses: actions/checkout@v4
      - name: Run the game headless for 180 frames
        run: |
          godot --headless --path . --import >/dev/null 2>&1 || true
          timeout 120 godot --headless --path . --quit-after 180 2>&1 | tee godot.log
          if grep -E 'SCRIPT ERROR|^ERROR:' godot.log; then exit 1; fi
```

## Smoke test in the lab

`scripts/ci-smoke.sh` starts a lab run of the commit, launches the game, takes
a screenshot, prints the report and fails on errors. It runs on any runner,
because it only talks to the lab over HTTP:

```yaml
  bmo-smoke:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4      # copy scripts/ci-smoke.sh into the game repo
      - env:
          BMO_URL: http://192.168.20.5:8070
          BMO_TOKEN: ${{ secrets.BMO_TOKEN }}
        run: ./scripts/ci-smoke.sh "${{ github.server_url }}/${{ github.repository }}" "${{ github.sha }}"
```

For a private repo, the lab needs `BMO_GIT_TOKEN` (a read-only Forgejo token),
and the repo's host must be in `BMO_REPO_HOSTS` and `BMO_GIT_TOKEN_HOSTS`.

## How it's locked down

- Jobs run in `bmo-docker` (rootless) with `no-new-privileges`. Root inside a
  job is uid 1000 on Unraid. bmo-governor gives each job the same CPU and
  memory as a run: a typical player's PC to start, growing to the cap (10
  cores, 32 GB) while it is pegged ([resources.md](resources.md)).
- Jobs get no Docker socket (`docker_host: "-"`) and no host folders.
- The runner's cache server is off, because jobs in `bmo-docker` can't reach it.
- Capacity is 1: one job at a time, next to B.M.O's own runs.
- Jobs stay on the CPU (a job can't move mid-way like a run can). For a game
  job that needs the GPU, use Forgejo's `gpu` runner (forgebot-2) and start the
  job with its `gpu-check` step, or call the lab with `scripts/ci-smoke.sh`.

## What goes wrong

| What you see | Why | Fix |
| --- | --- | --- |
| Job waits forever for a runner | `forgeplay-1` isn't running, or the label doesn't match | `docker compose --profile runner up -d`; check `runs-on:` matches `BMO_FORGEPLAY_LABEL` |
| "No such image: bmo-runner:..." | The image was never built inside `bmo-docker` | `./scripts/build-runner.sh` |
| Checkout can't resolve the Forgejo name | Jobs use `BMO_RUN_DNS` | Set it to your LAN DNS server |
| `unregistered runner` in the forgeplay-1 log | The runner was deleted in Forgejo | `./scripts/setup-forgeplay.sh --force` |
