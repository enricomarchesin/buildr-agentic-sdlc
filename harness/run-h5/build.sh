#!/bin/sh
# H5: a plan, the areas and the whole, in one run: team.py, in H4's Python environment. See team.py for the settings.
#
#   harness/run-h5/build.sh [SPEC]        default: spec/SPEC.md in this repository
#
# Start it detached: a run outlives what started it only in a session of its own.
set -eu
mine=$(cd "$(dirname "$0")" && pwd)
h4=${HEATCTL_RUN_H4:-$mine/../run-h4}
export SBX_NO_TELEMETRY=1 PYDANTIC_AI_NO_BANNER=1 PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
exec uv run --frozen --project "$h4" python "$mine/team.py" "$@"
