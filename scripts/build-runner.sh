#!/usr/bin/env bash
# Build the runner image inside B.M.O's own Docker, where runs start. Run from
# the repo root after `docker compose up -d`.
# Another Godot version: BMO_GODOT=4.6.3 ./scripts/build-runner.sh
# (then set BMO_GODOT and BMO_RUNNER_IMAGE in .env to match).
set -euo pipefail
cd "$(dirname "$0")/.."
v="${BMO_GODOT:-4.7.2}"
# The repo goes in as the build context on stdin; nothing is mounted.
git ls-files -z | tar --null -T - -cf - | docker exec -i bmo \
  docker build -f runner/Dockerfile --build-arg "GODOT_VERSION=$v" -t "bmo-runner:$v" -
echo "Built bmo-runner:$v inside B.M.O's Docker."
