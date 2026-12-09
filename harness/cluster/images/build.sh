#!/bin/sh
# Builds one of our images inside the cluster, for amd64 and arm64, and pushes it to the cluster's
# registry as one multi-platform image: each node pulls the variant for its own processor.
#   build.sh NAME TAG [FILE...]    e.g. build.sh sandbox 2026-12-09.1; a tag is never pushed twice
# NAME is a directory here with a Dockerfile (sandbox, orchestrator); the image is heatctl/NAME.
# FILEs are put beside the Dockerfile for its COPY lines (the orchestrator's: H4's
# pyproject.toml and uv.lock).
# Each platform is built natively, as a pod (kaniko: no Docker daemon, not privileged) on a node of
# that processor, the two at once: kaniko cannot run another processor's RUN lines. Each is pushed
# as TAG-amd64 and TAG-arm64, then an image index under TAG names both (crane index append). The
# files reach the pods as a config map (1 MiB in all).
#   HEATCTL_PLATFORMS          the processors to build, default "amd64 arm64"
#   HEATCTL_BUILD_NODE         the amd64 node, default k3s-pve
#   HEATCTL_BUILD_NODE_ARM64   the arm64 node, default casetta (NVMe, so image layers come and go fast);
#                              the Pis are tainted homelab/arch=arm64, which the build pod tolerates
#   HEATCTL_BUILD_TIMEOUT      seconds to wait for the builds, default 3600
set -eu
die() { echo "build.sh: $*" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
name=${1:?usage: build.sh NAME TAG [FILE...]}; tag=${2:?usage: build.sh NAME TAG [FILE...]}; shift 2
[ -f "$here/$name/Dockerfile" ] || die "no $name/Dockerfile here"
platforms=${HEATCTL_PLATFORMS:-amd64 arm64}
for a in $platforms; do case $a in amd64|arm64) ;; *) die "unknown platform $a (amd64, arm64)";; esac; done
repo=heatctl/$name
reg=registry.registry.svc:5000
kaniko=${HEATCTL_KANIKO_IMAGE:-gcr.io/kaniko-project/executor:v1.23.2}
crane=${HEATCTL_CRANE_IMAGE:-gcr.io/go-containerregistry/crane:v0.22.1}
files="--from-file=Dockerfile=$here/$name/Dockerfile"
for f in "$@"; do [ -f "$f" ] || die "no file $f"; files="$files --from-file=$f"; done
k() { kubectl --kubeconfig "${HEATCTL_KUBECONFIG:-$HOME/.kube/homelab.yaml}" --context "${HEATCTL_KUBE_CONTEXT:-homelab}" -n registry "$@"; }
# Never the same tag twice: nodes keep the image they pulled under a tag. The per-platform tags too.
tags=$(k run "tagcheck-$$" --rm -i --restart=Never --quiet --image=curlimages/curl:8.11.1 --command -- \
         curl -fsS "http://$reg/v2/$repo/tags/list" 2>/dev/null || true)
for t in "$tag" $(for a in $platforms; do echo "$tag-$a"; done); do
  ! echo "$tags" | grep -q "\"$t\"" || die "the tag $t exists already"
done
job=build-$name-$(echo "$tag" | tr -c 'a-z0-9\n' '-')
k delete pod -l "heatctl/build=$job" --ignore-not-found --wait=true >/dev/null
k create configmap "$job" $files --dry-run=client -o yaml | k apply -f - >/dev/null
for a in $platforms; do
  if [ "$a" = amd64 ]; then node=${HEATCTL_BUILD_NODE:-k3s-pve}; else node=${HEATCTL_BUILD_NODE_ARM64:-casetta}; fi
  k create -f - >/dev/null <<POD
apiVersion: v1
kind: Pod
metadata: {name: $job-$a, namespace: registry, labels: {heatctl/build: $job}}
spec:
  restartPolicy: Never
  nodeSelector: {kubernetes.io/hostname: $node, kubernetes.io/arch: $a}
  tolerations: [{key: homelab/arch, operator: Equal, value: arm64, effect: NoSchedule}]
  # A config map's files are symbolic links where it is mounted, and a COPY would copy the links: real copies first.
  initContainers:
    - name: context
      image: $kaniko-debug
      command: [/busybox/sh, -c, "/busybox/cp -L /in/* /context/"]
      volumeMounts: [{name: files, mountPath: /in}, {name: context, mountPath: /context}]
  containers:
    - name: kaniko
      image: $kaniko
      args:
        - --dockerfile=/context/Dockerfile
        - --context=dir:///context
        - --destination=$reg/$repo:$tag-$a
        - --insecure
        - --custom-platform=linux/$a
        - --digest-file=/dev/termination-log
      # Measured 9 December 2026: at most about 1.4 GB the build cannot give back (sandbox image,
      # both platforms); the rest of what the cgroup shows grows to the limit as file cache. On
      # casetta the sandbox image took 183 s at 6 Gi, 189 s at 4 Gi, 205 s at 3 Gi: 4 Gi it is.
      resources: {requests: {cpu: "1", memory: 1Gi}, limits: {memory: 4Gi}}
      volumeMounts: [{name: context, mountPath: /context}]
  volumes:
    - name: files
      configMap: {name: $job}
    - name: context
      emptyDir: {}
POD
  echo "building $repo:$tag-$a in pod $job-$a on $node"
done
deadline=$(( $(date +%s) + ${HEATCTL_BUILD_TIMEOUT:-3600} ))
while :; do
  left=0
  for a in $platforms; do
    case $(k get pod "$job-$a" -o jsonpath='{.status.phase}') in Succeeded|Failed) ;; *) left=$((left + 1));; esac
  done
  [ "$left" -eq 0 ] && break
  [ "$(date +%s)" -lt "$deadline" ] || { k delete pod -l "heatctl/build=$job" --wait=false >/dev/null; die "the builds did not finish in time"; }
  sleep 10
done
failed=; digests=; refs=
for a in $platforms; do
  echo "--- $a"; k logs "$job-$a" | tail -8
  if [ "$(k get pod "$job-$a" -o jsonpath='{.status.phase}')" = Succeeded ]; then
    d=$(k get pod "$job-$a" -o jsonpath='{.status.containerStatuses[0].state.terminated.message}')
    digests="$digests $a=$d"; refs="$refs -m $reg/$repo:$tag-$a"
  else failed="$failed $a"; fi
done
k delete pod -l "heatctl/build=$job" --wait=false >/dev/null; k delete configmap "$job" >/dev/null
[ -z "$failed" ] || die "the build failed for:$failed (no index pushed)"
# The index: crane reads each image's platform from its config. It prints the index's reference.
index=$(k run "index-$$" --rm -i --restart=Never --quiet --image="$crane" -- \
          index append --insecure $refs -t "$reg/$repo:$tag") || die "could not push the index"
digest=${index##*@}
case $digest in sha256:*) ;; *) die "crane gave no digest: $index";; esac
echo "image: localhost:30500/$repo:$tag"
echo "digest: $digest (index;$digests)"
printf '%s %s\n' "localhost:30500/$repo:$tag" "$digest" >>"$here/images.txt"
