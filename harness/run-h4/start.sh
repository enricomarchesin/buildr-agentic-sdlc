#!/bin/sh
# Start one build (build.sh) detached: in a session of its own, with no terminal and its output in a log,
# so that it outlives the shell, terminal or tool that started it. A run takes up to the build's whole
# limit, hours; a shell that is closed, or a tool that stops its background commands, would otherwise
# stop the run with it, half done.
#
#   harness/run-h4/start.sh [SPEC]     the same arguments and settings as build.sh
#
#   HEATCTL_START_LOG   where build.sh's output goes; default start-<UTC time>.log in the archive root
#
# Prints the process id and the log, and returns at once. The run's own record is in the archive as
# build.sh writes it; follow it there (sessions.txt, stop.txt) or in the log.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
builds=${HEATCTL_BUILDS:-$HOME/heatctl-builds}
log=${HEATCTL_START_LOG:-$builds/start-$(date -u +%Y%m%dT%H%M%SZ).log}
mkdir -p "$(dirname "$log")"
# os.setsid: a session and process group of its own, which macOS has no command for.
nohup python3 -c 'import os, sys; os.setsid(); os.execvp(sys.argv[1], sys.argv[1:])' \
  sh "$here/build.sh" "$@" >"$log" 2>&1 </dev/null &
echo "started: process $!, log $log"
