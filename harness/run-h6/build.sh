#!/bin/sh
# H6: H5's run, the lead going over its plan three times: run.py, in H4's Python environment. The settings are H5's, at the top of ../run-h5/team.py.
#
#   harness/run-h6/build.sh [SPEC]        default: spec/SPEC.md in this repository
#
# Start it detached: a run outlives what started it only in a session of its own.
set -eu
mine=$(cd "$(dirname "$0")" && pwd)
h4=${HEATCTL_RUN_H4:-$mine/../run-h4}
export SBX_NO_TELEMETRY=1 PYDANTIC_AI_NO_BANNER=1 PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
exec uv run --frozen --project "$h4" python "$mine/run.py" "$@"
