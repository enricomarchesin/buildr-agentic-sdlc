#!/bin/sh
# Builds one of our images inside the cluster and pushes it to the cluster's registry.
#   build.sh NAME TAG [FILE...]    e.g. build.sh sandbox 2026-12-02.1; a tag is never pushed twice
# NAME is a directory here with a Dockerfile (sandbox, orchestrator); the image is heatctl/NAME.
# FILEs are put beside the Dockerfile for its COPY lines (the orchestrator's: H4's
# pyproject.toml and uv.lock).
# The build runs as a pod in the registry namespace (kaniko: no Docker daemon, not
# privileged), on a node with room for it; the files reach it as a config map (1 MiB in all).
set -eu
die() { echo "build.sh: $*" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)
name=${1:?usage: build.sh NAME TAG [FILE...]}; tag=${2:?usage: build.sh NAME TAG [FILE...]}; shift 2
[ -f "$here/$name/Dockerfile" ] || die "no $name/Dockerfile here"
repo=heatctl/$name
files="--from-file=Dockerfile=$here/$name/Dockerfile"
for f in "$@"; do [ -f "$f" ] || die "no file $f"; files="$files --from-file=$f"; done
k() { kubectl --kubeconfig "${HEATCTL_KUBECONFIG:-$HOME/.kube/homelab.yaml}" --context "${HEATCTL_KUBE_CONTEXT:-homelab}" -n registry "$@"; }
# Never the same tag twice: nodes keep the image they pulled under a tag.
if k run "tagcheck-$$" --rm -i --restart=Never --quiet --image=curlimages/curl:8.11.1 --command -- \
     curl -fsS "http://registry.registry.svc:5000/v2/$repo/tags/list" 2>/dev/null | grep -q "\"$tag\""; then
  die "the tag $tag exists already"
fi
job=build-$name-$(echo "$tag" | tr -c 'a-z0-9\n' '-')
k delete pod "$job" --ignore-not-found --wait=true >/dev/null
k create configmap "$job" $files --dry-run=client -o yaml | k apply -f - >/dev/null
k create -f - >/dev/null <<POD
apiVersion: v1
kind: Pod
metadata: {name: $job, namespace: registry}
spec:
  restartPolicy: Never
  nodeSelector: {kubernetes.io/hostname: ${HEATCTL_BUILD_NODE:-k3s-pve}}
  # A config map's files are symbolic links where it is mounted, and a COPY would copy the links: real copies first.
  initContainers:
    - name: context
      image: ${HEATCTL_KANIKO_IMAGE:-gcr.io/kaniko-project/executor:v1.23.2}-debug
      command: [/busybox/sh, -c, "/busybox/cp -L /in/* /context/"]
      volumeMounts: [{name: files, mountPath: /in}, {name: context, mountPath: /context}]
  containers:
    - name: kaniko
      image: ${HEATCTL_KANIKO_IMAGE:-gcr.io/kaniko-project/executor:v1.23.2}
      args:
        - --dockerfile=/context/Dockerfile
        - --context=dir:///context
        - --destination=registry.registry.svc:5000/$repo:$tag
        - --insecure
        - --custom-platform=linux/amd64
        - --digest-file=/dev/termination-log
      resources: {requests: {cpu: "1", memory: 2Gi}, limits: {memory: 8Gi}}
      volumeMounts: [{name: context, mountPath: /context}]
  volumes:
    - name: files
      configMap: {name: $job}
    - name: context
      emptyDir: {}
POD
echo "building $repo:$tag in pod $job"
while :; do
  phase=$(k get pod "$job" -o jsonpath='{.status.phase}')
  case $phase in Succeeded|Failed) break;; esac
  sleep 10
done
k logs "$job" | tail -15
[ "$phase" = Succeeded ] || die "the build failed"
digest=$(k get pod "$job" -o jsonpath='{.status.containerStatuses[0].state.terminated.message}')
k delete pod "$job" --wait=false >/dev/null; k delete configmap "$job" >/dev/null
echo "image: localhost:30500/$repo:$tag"
echo "digest: $digest"
printf '%s %s\n' "localhost:30500/$repo:$tag" "$digest" >>"$here/images.txt"
