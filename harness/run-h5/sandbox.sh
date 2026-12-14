#!/bin/sh
# H4's cage (cage.sh), one sandbox at a time, for team.py. The sandboxes, their network rules and the checks that
# they hold are H4's, unchanged: this file only gives cage.sh the names it reads.
#
#   sandbox.sh preflight DIR                       the checks on this host before a run; writes DIR/global-secrets.txt
#   sandbox.sh prepare DIR LABEL NAME WORKSPACE…   one Docker sandbox, named NAME, its logs in DIR as LABEL-…
#   sandbox.sh remove DIR NAME…                    each one's network log kept in DIR, then removed
#
# Settings that describe the operator's network are read from HEATCTL_ENV, default ~/.config/heatctl/build.env, as
# H4's build.sh reads them. HEATCTL_RUN_H4 names H4's directory, default ../run-h4 from here.
set -eu
die() { echo "sandbox.sh: $*" >&2; exit 1; }
env_file=${HEATCTL_ENV:-$HOME/.config/heatctl/build.env}
[ ! -f "$env_file" ] || . "$env_file"
here=${HEATCTL_RUN_H4:-$(cd "$(dirname "$0")/../run-h4" && pwd)}
model_url=${HEATCTL_MODEL_URL:?set HEATCTL_MODEL_URL to the model proxy, http://host:port}
must_not_reach=${HEATCTL_MUST_NOT_REACH:-}
export SBX_NO_TELEMETRY=1
model_host=$(python3 -c 'import sys,urllib.parse as u; print(u.urlsplit(sys.argv[1]).hostname or "")' "$model_url")
model_port=$(python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(p.port or {"http":80,"https":443}[p.scheme])' "$model_url")
[ -n "$model_host" ] || die "HEATCTL_MODEL_URL has no host: $model_url"
. "$here/cage.sh"

action=${1:?preflight, prepare or remove}
dir=${2:?the directory of the run}
shift 2
case $action in
  preflight)
    preflight
    echo "$global" | sed '/^$/d' >"$dir/global-secrets.txt" ;;
  prepare)
    label=${1:?a label}; sb=${2:?a name}; shift 2
    preflight
    prepare "$label" "$sb" "$@" ;;
  remove)  # removing what is already gone, or never made, is not an error
    for sb; do
      sbx policy log "$sb" --json >"$dir/network-after-$sb.json" 2>/dev/null || true
      sbx rm -f "$sb" >/dev/null 2>&1 || true
      sbx secret rm --placeholder "heatctl-build-$sb" -f >/dev/null 2>&1 || true
    done ;;
  *) die "unknown action: $action" ;;
esac
