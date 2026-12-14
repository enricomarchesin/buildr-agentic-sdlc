#!/bin/sh
# The cage on the cluster, one pod at a time, for team_kube.py: a Kata pod where sandbox.sh makes an sbx sandbox.
# The pod, the checks and what the cluster does not hold are harness/cluster's (kube_cage.sh, pod.py; ADR 006).
#
#   kube-sandbox.sh preflight DIR             the cluster answers and has its runtime class and policies
#   kube-sandbox.sh prepare DIR LABEL NAME    one Kata pod named NAME, its logs in DIR as LABEL-…
#   kube-sandbox.sh remove DIR NAME…          each pod's own log kept in DIR, then deleted
#
# HEATCTL_POD_ARCH=arm64 sends the pods to the Raspberry Pi nodes. The pods reach any public address, and the
# cluster keeps no network log (known-gaps.txt beside each pod's record; ADR 007 says how the counted builds stand).
set -eu
die() { echo "kube-sandbox.sh: $*" >&2; exit 1; }
env_file=${HEATCTL_ENV:-$HOME/.config/heatctl/build.env}
[ ! -f "$env_file" ] || . "$env_file"
here=$(cd "$(dirname "$0")/../cluster" && pwd)
model_url=${HEATCTL_MODEL_URL:?set HEATCTL_MODEL_URL to the model proxy, http://host:port}
must_not_reach=${HEATCTL_MUST_NOT_REACH:-}
model_host=$(python3 -c 'import sys,urllib.parse as u; print(u.urlsplit(sys.argv[1]).hostname or "")' "$model_url")
model_port=$(python3 -c 'import sys,urllib.parse as u; p=u.urlsplit(sys.argv[1]); print(p.port or {"http":80,"https":443}[p.scheme])' "$model_url")
run=none; review_sb=none
. "$here/kube_cage.sh"

action=${1:?preflight, prepare or remove}
dir=${2:?the directory of the run}
shift 2
case $action in
  preflight) preflight ;;
  prepare)
    label=${1:?a label}; sb=${2:?a name}
    python3 "$here/pod.py" "$sb" "$dir" build | kube create -f - >"$dir/$label-pod-create.log" 2>&1 \
      || die "could not create the $label pod: $dir/$label-pod-create.log"
    n=0
    until kube exec "$sb" -c box -- test -f /ready >/dev/null 2>&1; do
      n=$((n + 1)); [ "$n" -le 150 ] || die "the $label pod was not ready after 10 minutes"
      sleep 4
    done
    failed=$(kube exec "$sb" -c box -- cat /setup-failed 2>/dev/null || true)
    [ -z "$failed" ] || die "the $label pod's setup failed at: $failed (see /var/log/pod-setup.log in the pod)"
    kube get pod "$sb" -o json >"$dir/$label-pod.json"
    kube exec "$sb" -c box -- sh -c 'uname -rm; go version; git --version; id agent' >"$dir/$label-pod-facts.txt" 2>&1
    # Fail closed on what the cluster does promise: nothing private answers, and the controls do.
    : >"$dir/$label-reach-check.txt"
    # The addresses of one's own house go in HEATCTL_MUST_NOT_REACH, not here.
    for target in 192.168.1.1:80 192.168.1.10:1883 10.0.0.1:80 172.16.0.1:80 \
      169.254.169.254:80 10.255.10.80:6443 10.43.0.1:443 "$model_host:22" $must_not_reach; do
      host=${target%:*}; port=${target##*:}; [ "$port" != "$target" ] || port=443
      if open_port "$sb" "$host" "$port"; then
        echo "OPEN $host:$port" >>"$dir/$label-reach-check.txt"
        die "$host:$port is reachable from the $label pod"
      fi
      echo "refused $host:$port" >>"$dir/$label-reach-check.txt"
    done
    open_port "$sb" proxy.golang.org 443 || die "proxy.golang.org does not answer from the $label pod"
    echo "open proxy.golang.org:443 (control)" >>"$dir/$label-reach-check.txt"
    {
      echo "no allowlist: any public host answers"
      for open in example.com buildr.zone github.com; do
        open_port "$sb" "$open" 443 && echo "open $open:443 (H4's cage refuses it)"
      done
      open_port "$sb" "$model_host" "$model_port" && echo "open $model_host:$model_port, the model proxy (H4's cage refuses it; the pod has no key)"
      echo "no network log"
    } >"$dir/$label-known-gaps.txt" 2>&1 || true ;;
  remove)  # removing what is already gone, or never made, is not an error
    for sb; do
      kube logs "$sb" -c box --tail=200 >"$dir/pod-log-$sb.txt" 2>/dev/null || true
      kube delete pod "$sb" --wait=false --ignore-not-found >/dev/null 2>&1 || true
    done ;;
  *) die "unknown action: $action" ;;
esac
