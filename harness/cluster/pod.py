"""Print the pod a session works in, as JSON for `kubectl apply -f -`.

    python3 pod.py NAME WORK_ROOT [build|review]

One Kata pod, privileged inside its guest (the node hands the guest none of its devices:
`privileged_without_host_devices` in the node's containerd configuration, read by the author on 30 November 2026),
labelled for the cluster's `internet` policy, with Docker's data on a memory-backed volume because overlay does not
mount on the pod's own file system.

With HEATCTL_CLAIM set (the loop in an orchestrator pod, `build-in-cluster.sh`), the pod mounts the run's
directories from that claim at the same absolute paths as the orchestrator has them, so nothing is copied: the
repository under WORK_ROOT, read-only for a review, and for a review its scratch directory too. HEATCTL_WORK is
where the claim is mounted in the orchestrator, default /work. The pod is then labelled with its orchestrator's
name, so that all of a run's pods can be removed together.
"""

from __future__ import annotations

import json
import os
import sys
from pathlib import Path

IMAGE = os.environ.get('HEATCTL_POD_IMAGE') or 'golang:1.27'
# Two pods a run, build and review, on a node of 12 CPUs: 8 each did not fit (30 November 2026). sbx gave 10 and 16 GiB.
# 2 since 2 December 2026, at the author's word ("we hardly used more than one core"); 4 before. With the orchestrator
# at 1, a run asks 5.75 CPUs with Kata's overhead, so three runs fit a node of 18.
CPUS = os.environ.get('HEATCTL_POD_CPUS') or '2'
# 4Gi since 2 December 2026 (8Gi before): the scheduler counts a Kata pod's 2,560 Mi overhead twice, so 8Gi cost 13 GiB
# of a node's 55 and a build could not share a node with a grading. Docker's data, below, is memory too.
MEMORY = os.environ.get('HEATCTL_POD_MEMORY') or '4Gi'
REQUESTS = {'cpu': os.environ.get('HEATCTL_POD_CPU_REQUEST') or '250m', 'memory': os.environ.get('HEATCTL_POD_MEMORY_REQUEST') or '512Mi'}
SLOT = 'homelab/sandbox'
DOCKER_DATA = os.environ.get('HEATCTL_POD_DOCKER_DATA') or '2Gi'
NAMESPACE = os.environ.get('HEATCTL_KUBE_NAMESPACE') or 'sandboxes'
CLAIM = os.environ.get('HEATCTL_CLAIM')
WORK = os.environ.get('HEATCTL_WORK') or '/work'
ARCH = os.environ.get('HEATCTL_POD_ARCH')
"""Set to `arm64`, the pod goes to the cluster's Raspberry Pi nodes: they are tainted `homelab/arch=arm64`, so that
nothing built for the other nodes lands there, and a pod must both ask for them and tolerate the taint. Unset, the pod
goes where the scheduler puts it."""
HOSTS = [host for host in os.environ.get('HEATCTL_POD_HOSTS', '').split(',') if host]
"""Set to node names with commas between, the pod goes to one of those nodes only: for runs that must keep to the same
nodes, so that their times compare. Unset, any node the rest of the pod allows."""
OURS = IMAGE.startswith('localhost:')
"""An image from the cluster's own registry: a node pulls it once and uses its own copy after."""


def claim_mounts(work_root: str, role: str) -> list[dict]:
    paths = [(f'{work_root}/repo', role == 'review')] + ([(f'{work_root}/review-scratch', False)] if role == 'review' else [])
    return [{'name': 'work', 'mountPath': path, 'subPath': os.path.relpath(path, WORK), 'readOnly': read_only} for path, read_only in paths]


def pod(name: str, work_root: str, role: str = 'build') -> dict:
    start = (Path(__file__).with_name('pod-start.sh')).read_text()
    return {
        'apiVersion': 'v1',
        'kind': 'Pod',
        # The namespace is named here too, so that an `apply` without one cannot put a privileged pod elsewhere.
        'metadata': {'name': name, 'namespace': NAMESPACE, 'labels': {'homelab/egress': 'internet', 'heatctl/role': 'sandbox',
                                                                **({'heatctl/orchestrator': os.environ['HOSTNAME']} if CLAIM else {})}},
        'spec': {
            'runtimeClassName': 'kata-qemu',
            'restartPolicy': 'Never',
            'automountServiceAccountToken': False,
            'terminationGracePeriodSeconds': 5,
            **({'nodeSelector': {'kubernetes.io/arch': ARCH},
                'tolerations': [{'key': 'homelab/arch', 'operator': 'Equal', 'value': ARCH, 'effect': 'NoSchedule'}]} if ARCH else {}),
            **({'affinity': {'nodeAffinity': {'requiredDuringSchedulingIgnoredDuringExecution': {'nodeSelectorTerms': [
                {'matchExpressions': [{'key': 'kubernetes.io/hostname', 'operator': 'In', 'values': HOSTS}]}]}}}} if HOSTS else {}),
            'containers': [{
                'name': 'box',
                'image': IMAGE,
                **({'imagePullPolicy': 'IfNotPresent'} if OURS else {}),
                'command': ['sh', '-c', start],
                'env': [
                    {'name': 'WORK_ROOT', 'value': work_root},
                    {'name': 'GOPATH', 'value': '/home/agent/go'},
                    {'name': 'PATH', 'value': '/home/agent/go/bin:/usr/local/go/bin:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin'},
                ],
                'securityContext': {'privileged': True},
                # Small requests under the limits (the author, 2 December 2026): the scheduler reserves requests, and a
                # session uses a fraction of its limits. Until then limits only, so requests equalled them: with
                # smaller requests the container was killed (exit 137) in the second it started, on 30 November
                # 2026, never explained; tried again on 2 December, after the node's Kata settings changed, it ran.
                # One sandbox slot (since 9 December 2026, the author's choice): each node says how many it holds, as
                # the extended resource homelab/sandbox (the home lab's k3s/sandbox-slots.sh), so a 4 GB node takes
                # one at a time while the large ones stay limited by CPU and memory. A node without it takes none.
                'resources': {'requests': {**REQUESTS, SLOT: '1'}, 'limits': {'cpu': CPUS, 'memory': MEMORY, SLOT: '1'}},
                'volumeMounts': [{'name': 'docker', 'mountPath': '/var/lib/docker'}, *(claim_mounts(work_root, role) if CLAIM else [])],
            }],
            'volumes': [{'name': 'docker', 'emptyDir': {'medium': 'Memory', 'sizeLimit': DOCKER_DATA}},
                        *([{'name': 'work', 'persistentVolumeClaim': {'claimName': CLAIM}}] if CLAIM else [])],
        },
    }  # fmt: skip


if __name__ == '__main__':
    if len(sys.argv) not in (3, 4) or sys.argv[3:] not in ([], ['build'], ['review']):
        sys.exit(__doc__)
    print(json.dumps(pod(*sys.argv[1:])))
