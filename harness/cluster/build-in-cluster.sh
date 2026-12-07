#!/bin/sh
# A trial run of H4's loop with everything in the cluster: an orchestrator pod runs build.sh here as it is, the
# build and review sandboxes are Kata pods that mount the repository from the orchestrator's own claim, and nothing
# is copied per session. The record sits on the claim and is copied out at the end; the claim goes with the pods.
#
#   build-in-cluster.sh [SPEC]              start, wait, collect, remove
#   build-in-cluster.sh --collect POD       collect and remove a run left in the cluster (HEATCTL_DETACH, or a
#                                           launcher that was stopped); refuses while the run is still going
#
#   HEATCTL_MODEL, HEATCTL_TIMEOUT, HEATCTL_REVIEW_TIMEOUT, HEATCTL_THINKING_BUDGET, HEATCTL_CONTEXT_WINDOW,
#   HEATCTL_INSTRUCTIONS_FILE (not supported here), HEATCTL_CHECK_ONLY, HEATCTL_POD_CPUS, HEATCTL_POD_MEMORY,
#   HEATCTL_POD_DOCKER_DATA, HEATCTL_MUST_NOT_REACH      passed on as set (see build.sh and run-h4's build.sh)
#   HEATCTL_TIMEOUT, HEATCTL_REVIEW_TIMEOUT   default here, for a local model (one in run-h4's LOCAL_MODELS): 28800
#                           (8 hours a run) and 10800 (3 hours a review); for a cloud model run-h4's own, 21600 and 9000
#   HEATCTL_MODEL_URL_IN_CLUSTER  the model proxy as pods reach it, default http://10.255.10.30:4000
#   HEATCTL_KEY_COMMAND     host command printing the build key; default the Keychain item heatctl-build.
#                           Not read for a check-only run
#   HEATCTL_BUILDS          where the record is copied to, default ~/heatctl-builds-kata
#   HEATCTL_RUN_H4          run-h4's directory, default ../run-h4 from here. Its uv.lock must
#                           be the one the orchestrator image was built with
#   HEATCTL_POD_IMAGE, HEATCTL_ORCHESTRATOR_IMAGE   default the last sandbox and orchestrator images in
#                           images/images.txt
#   HEATCTL_DETACH          1 returns once the run has started; collect it later with --collect
#   HEATCTL_ORCHESTRATOR_CPUS  the orchestrator pod's CPUs, default 1: the loop waits on the model and on kubectl
#   HEATCTL_ORCHESTRATOR_MEMORY  its memory, default 2Gi (4Gi until 2 December 2026)
#   HEATCTL_NODE            the node the run is put on (the orchestrator, and with its claim the sandbox pods);
#                           unset, the scheduler chooses
#   HEATCTL_KEEP            1 leaves the pods and the claim in place after collecting
set -eu
die() { echo "build-in-cluster.sh: $*" >&2; exit 1; }
env_file=${HEATCTL_ENV:-$HOME/.config/heatctl/build.env}
[ ! -f "$env_file" ] || . "$env_file"
here=$(cd "$(dirname "$0")" && pwd)
h4=${HEATCTL_RUN_H4:-$here/../run-h4}
builds=${HEATCTL_BUILDS:-$HOME/heatctl-builds-kata}
kubeconfig=${HEATCTL_KUBECONFIG:-$HOME/.kube/homelab.yaml}
context=${HEATCTL_KUBE_CONTEXT:-homelab}
namespace=${HEATCTL_KUBE_NAMESPACE:-sandboxes}
# Never the default context: it is not this cluster.
k() { kubectl --kubeconfig "$kubeconfig" --context "$context" -n "$namespace" "$@"; }
in_pod() { k exec "$pod" -c orchestrator -- "$@"; }
image() { grep "/heatctl/$1:" "$here/images/images.txt" 2>/dev/null | tail -1 | cut -d' ' -f1; }

collect() {  # pod: the record out, then everything of this run removed
  pod=$1
  in_pod test -f /work/build.exit || die "the run in $pod has not ended; follow it with: kubectl ... exec $pod -- tail /work/build.log"
  run=$(in_pod sh -c 'ls /work/runs' | head -1)
  [ -n "$run" ] || die "no run in $pod"
  out=$builds/$run
  mkdir -p "$out"
  # What a session left that the orchestrator's user cannot read is named in the log and left behind.
  in_pod tar -C "/work/runs/$run" --ignore-failed-read -cf - . 2>"$out.tar-errors" | tar -C "$out" -xf - || die "could not copy the record out of $pod"
  [ -s "$out.tar-errors" ] && mv "$out.tar-errors" "$out/copy-out-errors.txt" || rm -f "$out.tar-errors"
  in_pod cat /work/build.log >"$out/cluster-build.log" 2>/dev/null || true
  in_pod cat /image-facts >"$out/orchestrator-image-facts.txt" 2>/dev/null || true
  k get pod "$pod" -o json >"$out/orchestrator-pod.json" 2>/dev/null || true
  echo "record: $out"
  [ "${HEATCTL_KEEP:-0}" = 1 ] && return
  k delete pod -l "heatctl/orchestrator=$pod" --grace-period=1 --wait=false >/dev/null 2>&1 || true
  k delete pod "$pod" --grace-period=1 --wait=false >/dev/null
  echo "removed: $pod, its sandbox pods and its claim"
}
if [ "${1:-}" = --collect ]; then collect "${2:?usage: build-in-cluster.sh --collect POD}"; exit 0; fi

[ -f "$h4/loop.py" ] || die "run-h4 is not at $h4"
spec=${1:-$h4/../../spec/SPEC.md}
[ -f "$spec" ] || die "no spec at $spec"
[ -z "${HEATCTL_INSTRUCTIONS_FILE:-}" ] || die "HEATCTL_INSTRUCTIONS_FILE is not carried into the cluster yet"
[ -z "${HEATCTL_FROM_REPO:-}" ] || die "HEATCTL_FROM_REPO is not carried into the cluster yet"
sandbox_image=${HEATCTL_POD_IMAGE:-$(image sandbox)}
orchestrator_image=${HEATCTL_ORCHESTRATOR_IMAGE:-$(image orchestrator)}
[ -n "$sandbox_image" ] && [ -n "$orchestrator_image" ] || die "no sandbox or orchestrator image in images/images.txt: run images/build.sh"
k get runtimeclass kata-qemu >/dev/null 2>&1 || die "the cluster has no runtime class kata-qemu, or does not answer"
k get networkpolicy locked-down internet orchestrator >/dev/null 2>&1 || die "the namespace lacks its network policies"
key_command=${HEATCTL_KEY_COMMAND:-/usr/bin/security find-generic-password -a $USER -s heatctl-build -w}
version=$(kubectl version --client -o json | python3 -c 'import json,sys; print(json.load(sys.stdin)["clientVersion"]["gitVersion"])')
cache=$HOME/.cache/heatctl; kubectl_linux=$cache/kubectl-$version-linux-amd64
if [ ! -s "$kubectl_linux" ]; then
  mkdir -p "$cache"
  curl -fsSL -o "$kubectl_linux.tmp" "https://dl.k8s.io/release/$version/bin/linux/amd64/kubectl" || die "could not fetch kubectl $version"
  mv "$kubectl_linux.tmp" "$kubectl_linux"
fi

node_line=""; [ -z "${HEATCTL_NODE:-}" ] || node_line="  nodeSelector: {kubernetes.io/hostname: $HEATCTL_NODE}"
pod=build-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
k create -f - >/dev/null <<POD
apiVersion: v1
kind: Pod
metadata:
  name: $pod
  namespace: $namespace
  labels: {homelab/role: orchestrator, heatctl/role: build-orchestrator}
spec:
  runtimeClassName: kata-qemu
  restartPolicy: Never
$node_line
  serviceAccountName: harness
  terminationGracePeriodSeconds: 5
  securityContext: {runAsUser: 1000, runAsGroup: 1000}
  containers:
    - name: orchestrator
      image: $orchestrator_image
      imagePullPolicy: IfNotPresent
      env: [{name: HOME, value: /work/home}]
      resources: {requests: {cpu: 250m, memory: 512Mi}, limits: {cpu: "${HEATCTL_ORCHESTRATOR_CPUS:-1}", memory: "${HEATCTL_ORCHESTRATOR_MEMORY:-2Gi}"}}
      volumeMounts: [{name: work, mountPath: /work}]
  volumes:
    - name: work
      ephemeral:
        volumeClaimTemplate:
          spec:
            accessModes: [ReadWriteOnce]
            storageClassName: local-path
            resources: {requests: {storage: 20Gi}}
POD
echo "orchestrator: $pod ($orchestrator_image)"
echo "sandbox image: $sandbox_image"
k wait --for=condition=Ready "pod/$pod" --timeout=300s >/dev/null || die "$pod was not ready"
# The image's dependencies are those of this H4, or the run would be another harness than its record says.
in_pod sha256sum /opt/h4/uv.lock | cut -d' ' -f1 >"${TMPDIR:-/tmp}/$pod.lock"
[ "$(cat "${TMPDIR:-/tmp}/$pod.lock")" = "$(shasum -a 256 "$h4/uv.lock" | cut -d' ' -f1)" ] \
  || { rm -f "${TMPDIR:-/tmp}/$pod.lock"; k delete pod "$pod" --grace-period=1 --wait=false >/dev/null; die "$h4/uv.lock is not the one $orchestrator_image was built with: build a new tag"; }
rm -f "${TMPDIR:-/tmp}/$pod.lock"

# In: kubectl, H4's code, this directory's, the spec. H4's commit is read here: the copy has no history.
stage=$(mktemp -d); trap 'rm -rf "$stage"' EXIT
mkdir -p "$stage/bin" "$stage/home" "$stage/tmp" "$stage/runs" "$stage/h4" "$stage/kata" "$stage/spec"
cp "$kubectl_linux" "$stage/bin/kubectl"; chmod +x "$stage/bin/kubectl"
# meta.py asks sbx for its version and template; there is none here, and build.sh drops both from the record.
printf '#!/bin/sh\nexit 0\n' >"$stage/bin/sbx"; chmod +x "$stage/bin/sbx"
(cd "$h4" && cp ./*.py ./*.txt pyproject.toml uv.lock "$stage/h4/")
cp "$here/build.sh" "$here/kube_cage.sh" "$here/kata_loop.py" "$here/kube_backend.py" "$here/kube_sync.py" "$here/pod.py" "$here/pod-start.sh" "$stage/kata/"
cp "$spec" "$stage/spec/SPEC.md"
python3 - "$h4" >"$stage/harness-facts.json" <<'PY'
import json, subprocess, sys
def sh(*argv): return subprocess.run(argv, capture_output=True, text=True).stdout.strip()
print(json.dumps({'harness_commit': sh('git', '-C', sys.argv[1], 'rev-parse', 'HEAD') or None,
                  'harness_modified': bool(sh('git', '-C', sys.argv[1], 'status', '--porcelain', '--', '.'))}))
PY
export COPYFILE_DISABLE=1
tar --no-xattrs -C "$stage" -cf - bin home tmp runs h4 kata spec harness-facts.json | k exec -i "$pod" -c orchestrator -- tar -C /work -xf - || die "could not copy the code in"
# The key goes to memory in the orchestrator, never to the claim and never to a sandbox pod.
if [ -z "${HEATCTL_CHECK_ONLY:-}" ]; then
  $key_command | k exec -i "$pod" -c orchestrator -- sh -c 'umask 077; cat >/dev/shm/build-key; [ -s /dev/shm/build-key ]' || die "could not hand over the key"
fi

# Longer limits than run-h4's own (6 hours a run, 150 minutes a review) for a local model: they write and review far
# more per build (the author, 2 December 2026). A cloud model keeps run-h4's own, as Claude does (the author, 3 December
# 2026). Local means named in run-h4's LOCAL_MODELS, read from models.py without importing it.
if python3 -I -c '
import ast, sys
tree = ast.parse(open(sys.argv[1]).read())
local = next(ast.literal_eval(n.value) for n in tree.body if isinstance(n, ast.Assign) and n.targets[0].id == "LOCAL_MODELS")
sys.exit(0 if sys.argv[2] in local else 1)' "$h4/models.py" "${HEATCTL_MODEL:-claude-sonnet-5-5}"; then
  HEATCTL_TIMEOUT=${HEATCTL_TIMEOUT:-28800}; HEATCTL_REVIEW_TIMEOUT=${HEATCTL_REVIEW_TIMEOUT:-10800}
fi
pass=""
for v in HEATCTL_MODEL HEATCTL_TIMEOUT HEATCTL_REVIEW_TIMEOUT HEATCTL_THINKING_BUDGET HEATCTL_CONTEXT_WINDOW HEATCTL_CHECK_ONLY \
         HEATCTL_POD_CPUS HEATCTL_POD_MEMORY HEATCTL_POD_DOCKER_DATA HEATCTL_MUST_NOT_REACH HEATCTL_KUBE_NAMESPACE HEATCTL_KEEP_PODS; do
  eval "val=\${$v:-}"; [ -z "$val" ] || pass="$pass $v='$val'"
done
in_pod sh -c "cd /work && setsid nohup sh -c \"env PATH=/work/bin:\\\$PATH TMPDIR=/work/tmp HEATCTL_ENV=/work/none \
HEATCTL_KUBE_IN_CLUSTER=1 HEATCTL_CLAIM=$pod-work HEATCTL_WORK=/work HEATCTL_PYTHON=/opt/h4-venv/bin/python \
HEATCTL_RUN_H4=/work/h4 HEATCTL_BUILDS=/work/runs HEATCTL_HARNESS_FACTS=/work/harness-facts.json \
HEATCTL_MODEL_URL=${HEATCTL_MODEL_URL_IN_CLUSTER:-http://10.255.10.30:4000} HEATCTL_KEY_COMMAND='cat /dev/shm/build-key' \
HEATCTL_POD_IMAGE=$sandbox_image $pass \
sh /work/kata/build.sh /work/spec/SPEC.md >/work/build.log 2>&1; echo \\\$? >/work/build.exit\" >/dev/null 2>&1 &"
echo "run started in $pod; follow: kubectl ... exec $pod -- tail /work/build.log"
[ "${HEATCTL_DETACH:-0}" = 1 ] && { echo "collect it with: build-in-cluster.sh --collect $pod"; exit 0; }

while ! in_pod test -f /work/build.exit 2>/dev/null; do
  k get pod "$pod" >/dev/null 2>&1 || die "$pod is gone"
  sleep 20
done
echo "build.sh exit: $(in_pod cat /work/build.exit)"
in_pod tail -30 /work/build.log || true
collect "$pod"
