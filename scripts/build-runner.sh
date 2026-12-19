#!/usr/bin/env bash
# Build the runner image inside the Docker where runs start: Workshop's own
# Docker (the normal setup, container "workshop"), or B.M.O's own when it
# runs standalone (BMO_TARGET=bmo). Run from the repo root.
# Another Godot version: BMO_GODOT=4.6.3 ./scripts/build-runner.sh
# (then set BMO_GODOT and BMO_RUNNER_IMAGE in .env to match).
# The .NET runner for C# games: BMO_DOTNET=1 ./scripts/build-runner.sh
# builds bmo-runner:<version>-dotnet (docs/dotnet.md).
set -euo pipefail
cd "$(dirname "$0")/.."
v="${BMO_GODOT:-4.7.2}"
tag="bmo-runner:$v"
args=(--build-arg "GODOT_VERSION=$v")
if [ "${BMO_DOTNET:-0}" = "1" ]; then
  tag="$tag-dotnet"
  args+=(--build-arg GODOT_DOTNET=1)
fi
# The repo goes in as the build context on stdin; nothing is mounted.
git ls-files -z | tar --null -T - -cf - | docker exec -i "${BMO_TARGET:-workshop}" \
  docker build -f runner/Dockerfile "${args[@]}" -t "$tag" -
echo "Built $tag inside ${BMO_TARGET:-workshop}'s Docker."
