#!/bin/sh
# bmo-docker entrypoint. Runs as root for two things, then becomes `rootless`:
#  1. cgroup v2 nesting: move this container's processes into /init and turn
#     on the cpu, memory and pids controllers for /bmo (the same trick the
#     official docker:dind image uses).
#  2. start bmo-governor, which puts each container in /bmo/<id> with limits.
# Docker itself then runs rootless, exactly as with the stock image.
set -eu
CG=/sys/fs/cgroup
if [ -f "$CG/cgroup.controllers" ] && [ -w "$CG/cgroup.subtree_control" ]; then
  mkdir -p "$CG/init"
  xargs -rn1 < "$CG/cgroup.procs" > "$CG/init/cgroup.procs" 2>/dev/null || :
  for c in cpu memory pids; do echo "+$c" > "$CG/cgroup.subtree_control" 2>/dev/null || echo "bmo-docker: can't turn on the $c controller" >&2; done
  mkdir -p "$CG/bmo"
  for c in cpu memory pids; do echo "+$c" > "$CG/bmo/cgroup.subtree_control" 2>/dev/null || :; done
  # Restart the governor if it ever stops; it is what keeps runs inside their limits.
  ( while :; do bmo-governor -cgroup "$CG/bmo" -socket /run/bmo-docker/governor.sock -uid 1000 || :; sleep 2; done ) &
else
  echo "bmo-docker: no writable cgroup v2 here, so runs and jobs have NO CPU or memory limits" >&2
fi
export HOME=/home/rootless USER=rootless
exec su-exec rootless dockerd-entrypoint.sh "$@"
