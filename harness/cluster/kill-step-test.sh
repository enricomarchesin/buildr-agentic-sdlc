#!/bin/bash
# The test that found what kills Kata pods (CLUSTER.md): two idle Kata pods on one node, watched for 150 seconds
# through each of five steps in which an ordinary pod, or a Kata pod, comes and goes on that node.
# About 14 minutes. It makes pods k1 and k2 in `sandboxes` and r1 and r2 in `default`, labelled exp=kill, and
# removes them at the end. Do not run it on a node with a run in progress: before the fix it kills Kata pods.
#
#   bash kill-step-test.sh > records/kill-step-test-<when>.log        NODE=k3s-pve by default
#
# One node at a time: the pods' names are fixed, so two copies running together watch the same pods.
NODE=${NODE:-k3s-pve}
export KUBECONFIG=${HEATCTL_KUBECONFIG:-$HOME/.kube/homelab.yaml}
hk() { kubectl --context homelab --request-timeout=12s "$@"; }
log() { echo "$(date -u +%T) $*"; }
kata() {  # name
  cat <<J | hk apply -f - >/dev/null
{"apiVersion":"v1","kind":"Pod","metadata":{"name":"$1","namespace":"sandboxes","labels":{"exp":"kill"}},
 "spec":{"runtimeClassName":"kata-qemu","restartPolicy":"Never","automountServiceAccountToken":false,"terminationGracePeriodSeconds":5,
  "nodeSelector":{"kubernetes.io/hostname":"$NODE"},
  "containers":[{"name":"box","image":"debian:13","command":["sleep","7200"],"resources":{"limits":{"cpu":"1","memory":"1Gi"}}}]}}
J
}
runc() {  # name command...
  n=$1; shift; cmd=$(printf '"%s",' "$@"); cmd="[${cmd%,}]"
  cat <<J | hk apply -f - >/dev/null
{"apiVersion":"v1","kind":"Pod","metadata":{"name":"$n","namespace":"default","labels":{"exp":"kill"}},
 "spec":{"restartPolicy":"Never","automountServiceAccountToken":false,"terminationGracePeriodSeconds":2,"nodeSelector":{"kubernetes.io/hostname":"$NODE"},
  "containers":[{"name":"c","image":"debian:13","imagePullPolicy":"IfNotPresent","command":$cmd}]}}
J
}
state() { hk -n sandboxes get pod "$1" -o jsonpath='{.status.phase}/{.status.podIP}/{range .status.conditions[*]}{.type}={.status} {end}' 2>/dev/null || echo gone; }
ensure() {  # make sure both kata pods are running
  for p in k1 k2; do
    ph=$(hk -n sandboxes get pod $p -o jsonpath='{.status.phase}' 2>/dev/null)
    if [ "$ph" != Running ]; then hk -n sandboxes delete pod $p --wait=true --ignore-not-found >/dev/null 2>&1; kata $p; fi
  done
  for i in $(seq 1 30); do
    a=$(hk -n sandboxes get pod k1 -o jsonpath='{.status.phase}' 2>/dev/null); b=$(hk -n sandboxes get pod k2 -o jsonpath='{.status.phase}' 2>/dev/null)
    [ "$a" = Running ] && [ "$b" = Running ] && break; sleep 2
  done
  log "kata pods ready: k1=$a k2=$b on $(hk -n sandboxes get pod k1 -o jsonpath='{.spec.nodeName}' 2>/dev/null) and $(hk -n sandboxes get pod k2 -o jsonpath='{.spec.nodeName}' 2>/dev/null)"
}
watch() {  # seconds label
  end=$(( $(date +%s) + $1 )); last=""
  while [ "$(date +%s)" -lt "$end" ]; do
    s="k1 $(state k1) | k2 $(state k2)"
    if [ "$s" != "$last" ]; then log "  [$2] $s"; last=$s; fi
    sleep 3
  done
  log "  [$2] end of watch: k1=$(hk -n sandboxes get pod k1 -o jsonpath='{.status.phase}' 2>/dev/null) k2=$(hk -n sandboxes get pod k2 -o jsonpath='{.status.phase}' 2>/dev/null)"
}
log "START"
ensure; log "settle 100 s with nothing else happening (control)"; watch 100 control
ensure; log "STEP 1: an ordinary pod is created on the node and exits by itself (left in place)"; runc r1 true; watch 150 step1-created-and-exited
ensure; log "STEP 2: that finished pod is deleted"; hk -n default delete pod r1 --wait=false >/dev/null 2>&1; watch 150 step2-deleted
ensure; log "STEP 3: an ordinary pod is created and keeps running"; runc r2 sleep 3600; watch 150 step3-running
ensure; log "STEP 4: that running pod is deleted"; hk -n default delete pod r2 --wait=false >/dev/null 2>&1; watch 150 step4-deleted
ensure; log "STEP 5: one Kata pod (k2) is deleted, the other watched"; hk -n sandboxes delete pod k2 --wait=false >/dev/null 2>&1; watch 150 step5-kata-deleted
log "CLEANUP"; hk -n sandboxes delete pod k1 k2 --wait=false --ignore-not-found >/dev/null 2>&1; hk -n default delete pod r1 r2 --wait=false --ignore-not-found >/dev/null 2>&1
log "DONE"
