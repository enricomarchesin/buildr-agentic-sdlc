# The cage on Kubernetes, sourced by build.sh in place of run-h4's cage.sh. A trial: it checks what the cluster's
# own policies give and records where they fall short of H4's cage, instead of refusing to run.
#
# What holds: a kernel per pod (Kata), nothing on a private network reachable, no key in a pod.
# What does not yet, written to known-gaps.txt in every run:
#   - the public internet is open by address, so the allowlist of hosts and the denylist (this project's repository
#     and site) are not enforced. Runs made this way are trials, never counted builds.
#   - a pod reaches the model proxy's port (the cluster's `locked-down` policy allows it for every pod). It has no
#     key, so the proxy does not serve it.
#   - no network log per pod.
# Uses here, dir, run, review_sb, model_host, model_port and must_not_reach from build.sh.

kube() {
  if [ -n "${HEATCTL_KUBE_IN_CLUSTER:-}" ]; then  # the loop in a pod of the cluster: the pod's own account
    # No --request-timeout here: with it kubectl leaves the pod's account aside and asks localhost:8080 (2 December 2026).
    kubectl --namespace "${HEATCTL_KUBE_NAMESPACE:-sandboxes}" "$@"; return
  fi
  kubectl --kubeconfig "${HEATCTL_KUBECONFIG:-$HOME/.kube/homelab.yaml}" --context "${HEATCTL_KUBE_CONTEXT:-homelab}" \
    --namespace "${HEATCTL_KUBE_NAMESPACE:-sandboxes}" --request-timeout=20s "$@"
}

preflight() {
  # The orchestrator's account may read pods only: from inside the cluster the launcher made these two checks.
  if [ -n "${HEATCTL_KUBE_IN_CLUSTER:-}" ]; then
    kube get pods >/dev/null 2>&1 || die "the cluster does not answer the orchestrator"
    return
  fi
  kube get runtimeclass kata-qemu >/dev/null 2>&1 || die "the cluster has no runtime class kata-qemu, or does not answer"
  kube get networkpolicy locked-down internet >/dev/null 2>&1 || die "the namespace lacks its network policies"
}

cleanup() {  # removing what is already gone, or never made, is not an error
  for sb in "$run" "$review_sb"; do
    kube delete pod "$sb" --wait=false --ignore-not-found >/dev/null 2>&1 || true
  done
}

open_port() {  # pod host port: can the pod open a TCP connection there
  kube exec "$1" -c box -- timeout 4 bash -c "exec 3<>/dev/tcp/$2/$3" >/dev/null 2>&1
}

prepare() {  # label pod
  label=$1; sb=$2
  python3 "$here/pod.py" "$sb" "$dir" "$label" | kube create -f - >"$dir/$label-pod-create.log" 2>&1 \
    || die "could not create the $label pod: $dir/$label-pod-create.log"
  n=0
  until kube exec "$sb" -c box -- test -f /ready >/dev/null 2>&1; do
    n=$((n + 1)); [ "$n" -le 90 ] || die "the $label pod was not ready after 6 minutes"
    sleep 4
  done
  failed=$(kube exec "$sb" -c box -- cat /setup-failed 2>/dev/null || true)
  [ -z "$failed" ] || die "the $label pod's setup failed at: $failed (see /var/log/pod-setup.log in the pod)"
  kube get pod "$sb" -o json >"$dir/$label-pod.json"
  kube exec "$sb" -c box -- sh -c 'uname -r; go version; docker --version; id agent; cat /sys/fs/cgroup/cgroup.subtree_control' \
    >"$dir/$label-pod-facts.txt" 2>&1

  # Fail closed on what the cluster does promise: nothing private answers, and the controls do.
  : >"$dir/$label-reach-check.txt"
  # The addresses of one's own house go in must_not_reach (build.sh), not here.
  for target in 192.168.1.1:80 192.168.1.10:1883 10.0.0.1:80 172.16.0.1:80 \
    169.254.169.254:80 10.255.10.80:6443 10.43.0.1:443 "$model_host:22" $must_not_reach; do
    host=${target%:*}; port=${target##*:}; [ "$port" != "$target" ] || port=443
    if open_port "$sb" "$host" "$port"; then
      echo "OPEN $host:$port" >>"$dir/$label-reach-check.txt"
      die "$host:$port is reachable from the $label pod"
    fi
    echo "refused $host:$port" >>"$dir/$label-reach-check.txt"
  done
  for control in proxy.golang.org github.com; do
    open_port "$sb" "$control" 443 || die "$control does not answer from the $label pod"
    echo "open $control:443 (control)" >>"$dir/$label-reach-check.txt"
  done

  # Where the cluster falls short of H4's cage: recorded, not enforced.
  {
    echo "no allowlist: any public host answers"
    for open in example.com buildr.zone; do
      open_port "$sb" "$open" 443 && echo "open $open:443 (H4's cage refuses it)"
    done
    open_port "$sb" "$model_host" "$model_port" && echo "open $model_host:$model_port, the model proxy (H4's cage refuses it; the pod has no key)"
    echo "no network log"
  } >"$dir/$label-known-gaps.txt" 2>&1 || true
}

network_logs() { :; }  # the cluster keeps none per pod; an egress proxy of ours would
