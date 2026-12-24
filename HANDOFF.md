# Handoff: B.M.O

For any model or person picking this repo up without the earlier chats. Written 2026-12-24. Code and docs in this repo win over this page when they differ.

The shared Godot test lab.

## Read first
- `AGENTS.md`: layout and rules.
- `docs/workshop.md`, `docs/plans.md`, `docs/builds.md`.
- Handoff share: `memory/games-labs-images.md`, `memory/games.md`.

## Where things stand
- On `main`. PR 1 (game runner and GPU busy check) is old and open; check whether Workshop replaced it.

## Next steps
- Decide PR 1: close or port what is still useful.
- Try an exported game from another engine.

## Build and check
- `gofmt -w . && go test ./...`.

## Don't
- Don't run tests that slow the server's other work.
- Don't use the MI50s for runs.
- Don't put addresses, hostnames, logins, people's names or keys in this repo. Secrets live in environment files on the servers; docs name the variable only.
- Don't deploy, restart or change live settings without Wizard's OK. Tag the running image first so there is a way back.

## The rest of the notes
The full handoff (all systems, live paths, per-topic notes, project memory) is on the homelab NAS share: `HomeLab/handoff/START-HERE.md`. It isn't in this repo because it holds private details.
