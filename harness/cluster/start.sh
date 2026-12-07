#!/bin/sh
# Start one trial run (build.sh) detached, as run-h4's start.sh does: in a session of its own, with no terminal and
# its output in a log, so that it outlives the shell or tool that started it. `caffeinate` keeps this machine awake
# while it runs, since the loop is here.
#
#   harness/cluster/start.sh [SPEC]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
builds=${HEATCTL_BUILDS:-$HOME/heatctl-builds-kata}
log=${HEATCTL_START_LOG:-$builds/start-$(date -u +%Y%m%dT%H%M%SZ).log}
mkdir -p "$(dirname "$log")"
nohup python3 -c 'import os, sys; os.setsid(); os.execvp(sys.argv[1], sys.argv[1:])' \
  caffeinate -is sh "$here/build.sh" "$@" >"$log" 2>&1 </dev/null &
echo "started: process $!, log $log"
