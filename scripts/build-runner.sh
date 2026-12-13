#!/usr/bin/env bash
# Build the runner image inside the Docker where runs start: Workshop's own
# Docker (the normal setup, container "workshop"), or B.M.O's own when it
# runs standalone (BMO_TARGET=bmo). Run from the repo root.
# Another Godot version: BMO_GODOT=4.6.3 ./scripts/build-runner.sh
# (then set BMO_GODOT and BMO_RUNNER_IMAGE in .env to match).
set -euo pipefail
cd "$(dirname "$0")/.."
v="${BMO_GODOT:-4.7.2}"
# The repo goes in as the build context on stdin; nothing is mounted.
git ls-files -z | tar --null -T - -cf - | docker exec -i "${BMO_TARGET:-workshop}" \
  docker build -f runner/Dockerfile --build-arg "GODOT_VERSION=$v" -t "bmo-runner:$v" -
echo "Built bmo-runner:$v inside ${BMO_TARGET:-workshop}'s Docker."
