#!/bin/sh
# A trial run of H4's loop with its two sandboxes as Kata pods: harness/run-h4's build.sh, with the cage replaced
# (kube_cage.sh) and the loop wrapped (kata_loop.py). The loop, the prompts and the record are run-h4's own files.
# Not a counted build: see kube_cage.sh for what this cage does not enforce.
#
#   harness/cluster/build.sh [SPEC]
#
#   HEATCTL_MODEL_URL       the model proxy, http://host:port (required; from build.env, as for run-h4)
#   HEATCTL_MODEL           default claude-sonnet-5-5
#   HEATCTL_TIMEOUT         seconds for the whole run, default 21600
#   HEATCTL_BUILDS          the archive root, default ~/heatctl-builds-kata (apart from the counted record)
#   HEATCTL_RUN_H4          run-h4's directory, default ../run-h4 from here
#   HEATCTL_FROM_REPO       continue an existing build's repository, as in run-h4
#   HEATCTL_CHECK_ONLY      prepare both pods, check them, run no session, remove them
#   HEATCTL_KEEP_PODS       leave the pods at the end, for a look inside
#
# build-in-cluster.sh runs this file in an orchestrator pod, with the loop there and the pods on its claim. It sets:
#   HEATCTL_KUBE_IN_CLUSTER kubectl with the pod's own account
#   HEATCTL_CLAIM           the claim the sandbox pods mount the run's directories from, instead of copies
#   HEATCTL_PYTHON          the Python with H4's dependencies, where there is no uv run
#   HEATCTL_HARNESS_FACTS   a file with H4's commit, which the copy of its code in the pod cannot tell
set -eu
die() { echo "build.sh: $*" >&2; exit 1; }
env_file=${HEATCTL_ENV:-$HOME/.config/heatctl/build.env}
[ ! -f "$env_file" ] || . "$env_file"
here=$(cd "$(dirname "$0")" && pwd)
h4=${HEATCTL_RUN_H4:-$here/../run-h4}
[ -f "$h4/loop.py" ] || die "run-h4 is not at $h4"
spec=${1:-$h4/../../spec/SPEC.md}
model_url=${HEATCTL_MODEL_URL:?set HEATCTL_MODEL_URL to the model proxy, http://host:port}
model=${HEATCTL_MODEL:-claude-sonnet-5-5}
timeout=${HEATCTL_TIMEOUT:-21600}
must_not_reach=${HEATCTL_MUST_NOT_REACH:-}
from=${HEATCTL_FROM_REPO:-}
export HEATCTL_MODEL HEATCTL_MODEL_URL HEATCTL_RUN_H4="$h4" PYDANTIC_AI_NO_BANNER=1 PYTHONDONTWRITEBYTECODE=1
model_host=$(python3 -c 'import sys,urllib.parse as u; print(u.urlsplit(sys.argv[1]).hostname or "")' "$model_url")
model_port=$(python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(p.port or {"http":80,"https":443}[p.scheme])' "$model_url")
[ -n "$model_host" ] || die "HEATCTL_MODEL_URL has no host: $model_url"

# A pod's name is a DNS label: lower case, no capitals as in run-h4's ids.
run=kata-$(date -u +%Y%m%dt%H%M%Sz)-$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
dir=${HEATCTL_BUILDS:-$HOME/heatctl-builds-kata}/$run
repo=$dir/repo
review_sb=$run-review
mark() { python3 -c 'import sys, time; print(sys.argv[1], f"{time.time():.3f}")' "$1" >>"$dir/times.txt"; }
py() { if [ -n "${HEATCTL_PYTHON:-}" ]; then "$HEATCTL_PYTHON" "$@"; else uv run --frozen --project "$h4" python "$@"; fi; }
loop() {  # stage
  py "$here/kata_loop.py" "$1" --archive "$dir" --repo "$repo" --run "$run" \
    --build-sandbox "$run" --review-sandbox "$review_sb" --deadline "$deadline"
}

. "$here/kube_cage.sh"

preflight
if [ -n "$from" ]; then
  mkdir -p "$dir"
  git clone -q "$from" "$repo" && git -C "$repo" remote remove origin
  cmp -s "$spec" "$repo/SPEC.md" || die "SPEC.md in $from differs from $spec"
  echo "$from" >"$dir/from.txt"
else
  mkdir -p "$repo"
  cp "$spec" "$repo/SPEC.md"
  git -C "$repo" init -q
  git -C "$repo" -c user.name=harness -c user.email=harness@localhost add SPEC.md
  git -C "$repo" -c user.name=harness -c user.email=harness@localhost commit -qm "spec"
fi
[ -n "${HEATCTL_KEEP_PODS:-}" ] || trap cleanup EXIT
echo "kata trial: $run" >"$dir/cage.txt"

mark start
prepare build "$run"
mkdir -p "$dir/review-scratch"
if [ -n "${HEATCTL_CHECK_ONLY:-}" ]; then
  prepare review "$review_sb"
  echo "both pods prepared and checked; no session run: $dir"
  exit 0
fi
mark build-ready

deadline=$(python3 -c 'import sys, time; print(time.time() + float(sys.argv[1]))' "$timeout")
status=0
[ -n "$from" ] || loop build || status=$?
# A pod that is gone ends the run: no review of a repository whose last session never came back.
mark review-prep
[ -f "$dir/timeout" ] || [ -f "$dir/pod-lost.txt" ] || prepare review "$review_sb"
mark review-ready
[ -f "$dir/pod-lost.txt" ] || loop rounds || true
[ ! -f "$dir/pod-lost.txt" ] || echo "build.sh: $(cat "$dir/pod-lost.txt"): the run ends here" >&2
mark loop-done

network_logs
[ -n "${HEATCTL_KEEP_PODS:-}" ] || cleanup
trap - EXIT
mark end

py "$h4/meta.py" "$dir" "$run" "$spec" "$model" "$status"
# meta.py is run-h4's and records the sbx version and template whatever the cage was: say what this run ran in.
python3 - "$dir" <<'PY'
import json, os, pathlib, sys
d = pathlib.Path(sys.argv[1])
meta = json.loads((d / 'meta.json').read_text())
for key in ('sbx', 'template'):
    meta.pop(key, None)
facts = (d / 'build-pod-facts.txt').read_text().splitlines() if (d / 'build-pod-facts.txt').exists() else []
shared = bool(os.environ.get('HEATCTL_CLAIM'))
if os.environ.get('HEATCTL_HARNESS_FACTS'):  # the loop ran from a copy of H4's code with no history
    meta.update(json.loads(pathlib.Path(os.environ['HEATCTL_HARNESS_FACTS']).read_text()))
meta['cage'] = {'kind': 'kata pods, a trial', 'loop': 'an orchestrator pod in the cluster' if os.environ.get('HEATCTL_KUBE_IN_CLUSTER') else 'the host',
                'repository': "mounted from the orchestrator's claim" if shared else 'copied into the pod before a session and out after it', 'guest_kernel': facts[0] if facts else None,
                'image': json.loads((d / 'build-pod.json').read_text())['spec']['containers'][0]['image'],
                'known_gaps': (d / 'build-known-gaps.txt').read_text().splitlines(), 'pod_lost': (d / 'pod-lost.txt').exists()}
(d / 'meta.json').write_text(json.dumps(meta, indent=1))
PY
