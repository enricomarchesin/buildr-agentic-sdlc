#!/bin/sh
# Put this cluster's one per-node Kata setting on a node, or check it: sandbox_cgroup_only = true, as a drop-in
# file in Kata's configuration (CLUSTER.md says why). The node must be Ready and have Kata installed
# (label katacontainers.io/kata-runtime=true): the file is written through a short-lived Kata pod on that node,
# with the configuration directory mounted from the host, since there is no other way in from here.
#
#   node-kata-settings.sh NODE            write the file if it is not there, then show it
#   node-kata-settings.sh NODE --check    show it, change nothing
#
# A sandbox reads its configuration when it starts, so pods already running keep what they started with.
set -eu
node=${1:?usage: node-kata-settings.sh NODE [--check]}
mode=${2:-write}
kube() {
  kubectl --kubeconfig "${HEATCTL_KUBECONFIG:-$HOME/.kube/homelab.yaml}" --context "${HEATCTL_KUBE_CONTEXT:-homelab}" \
    --namespace "${HEATCTL_KUBE_NAMESPACE:-sandboxes}" --request-timeout=20s "$@"
}
dir=/opt/kata/share/defaults/kata-containers/runtimes/qemu
file=config.d/10-sandbox-cgroup-only.toml
pod=kata-settings-$(od -An -N2 -tx1 /dev/urandom | tr -d ' \n')
ro=true; [ "$mode" = --check ] || ro=false
cat <<JSON | kube apply -f - >/dev/null
{"apiVersion":"v1","kind":"Pod","metadata":{"name":"$pod"},
 "spec":{"runtimeClassName":"kata-qemu","restartPolicy":"Never","automountServiceAccountToken":false,"terminationGracePeriodSeconds":2,
  "nodeSelector":{"kubernetes.io/hostname":"$node"},
  "containers":[{"name":"box","image":"debian:13","command":["sleep","300"],"resources":{"limits":{"cpu":"1","memory":"512Mi"}},
     "volumeMounts":[{"name":"kata","mountPath":"/kata","readOnly":$ro}]}],
  "volumes":[{"name":"kata","hostPath":{"path":"$dir","type":"Directory"}}]}}
JSON
trap 'kube delete pod "$pod" --wait=false --ignore-not-found >/dev/null 2>&1' EXIT
n=0
until [ "$(kube get pod "$pod" -o jsonpath='{.status.phase}' 2>/dev/null)" = Running ]; do
  n=$((n + 1)); [ "$n" -le 40 ] || { echo "node-kata-settings.sh: the pod did not start on $node (is Kata installed there?)" >&2; exit 1; }
  sleep 3
done
if [ "$mode" != --check ]; then
  kube exec "$pod" -- sh -c "mkdir -p /kata/config.d && [ -f /kata/$file ] || printf '%s\n' \
    '# Keeps the VM and its helper processes inside the pod own control group, so the kubelet never finds that' \
    '# group empty. Without it every Kata pod on the node is killed when an ordinary pod stops there.' \
    '# Remove this file to go back. See harness/cluster/CLUSTER.md in the series repository.' \
    '[runtime]' 'sandbox_cgroup_only = true' > /kata/$file"
fi
echo "$node: $dir/$file"
kube exec "$pod" -- sh -c "cat /kata/$file 2>/dev/null || echo '(not there)'; echo; echo 'in the main file:'; grep -n '^sandbox_cgroup_only' /kata/configuration-qemu.toml"
