#!/usr/bin/env bash
# Build the runner image inside B.M.O's own Docker (bmo-docker), where runs
# start. Run from the repo root after `docker compose up -d`.
# Another Godot version: BMO_GODOT=4.6.3 ./scripts/build-runner.sh
# (then set BMO_GODOT and BMO_RUNNER_IMAGE in .env to match).
set -euo pipefail
cd "$(dirname "$0")/.."
docker compose --profile build run --rm runner-build
echo "Built bmo-runner:${BMO_GODOT:-4.7.2} inside bmo-docker."
