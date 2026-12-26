#!/bin/sh
# B.M.O in one container. With BMO_WORKSHOP_URL set (the normal setup), runs
# go to Workshop and only the lab starts. Standalone, it is its own rootless
# Docker (where test runs live) and the lab, both as the unprivileged user
# rootless (uid 1000). If either stops,
# the other is stopped and the container exits, so Docker restarts both.
set -u
# Connected to Workshop, runs live there: no Docker of our own.
if [ -n "${BMO_WORKSHOP_URL:-}" ]; then
  exec /usr/local/bin/bmo "$@"
fi
# "dockerd" first: otherwise the dind script also adds tcp://0.0.0.0:2375 (no TLS),
# which code in a test run could use to drive B.M.O's Docker.
dockerd-entrypoint.sh dockerd --host="unix://$XDG_RUNTIME_DIR/docker.sock" &
docker_pid=$!
trap 'kill -TERM "$docker_pid" ${lab_pid:+"$lab_pid"} 2>/dev/null' TERM INT

# Wait for the inner Docker before the lab starts runs on it.
i=0
until docker info >/dev/null 2>&1; do
  kill -0 "$docker_pid" 2>/dev/null || { wait "$docker_pid"; exit $?; }
  i=$((i + 1)); [ "$i" -gt 120 ] && { echo "bmo: the inner Docker didn't start in 2 minutes" >&2; exit 1; }
  sleep 1
done

/usr/local/bin/bmo "$@" &
lab_pid=$!
# Whichever stops first ends the container.
while kill -0 "$docker_pid" 2>/dev/null && kill -0 "$lab_pid" 2>/dev/null; do sleep 2; done
kill -TERM "$docker_pid" "$lab_pid" 2>/dev/null
wait
exit 1
