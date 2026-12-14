"""The team's run with its sandboxes as Kata pods on the cluster at home, in place of sbx sandboxes on this machine.

    HEATCTL_CAGE=kube HEATCTL_POD_ARCH=arm64 sh build.sh [SPEC]

The program, the lead and the agents' conversations stay on this machine; only the sandboxes move. A pod shares no
file with this machine, so a working copy is mirrored into its pod before a session works on it and mirrored back
whenever the program reads it: at every hand-in, and for the check. `harness/cluster` has the pod (`pod.py`),
the way a command runs in it (`kube_backend.py`) and the mirror (`kube_sync.py`); `kube-sandbox.sh` makes and checks
a pod as `sandbox.sh` does an sbx sandbox.

What the cluster's cage does not do is written beside every pod (`<label>-known-gaps.txt`): any public address
answers from a pod, and no network log is kept. HEATCTL_POD_ARCH=arm64 sends the pods to the Raspberry Pi nodes.
"""

from __future__ import annotations

import asyncio
import sys
from pathlib import Path
from typing import Any

from base import CLUSTER, Sandboxes

sys.path.insert(0, str(CLUSTER))

import kube_sync  # noqa: E402
from kube_backend import KubeBackend  # noqa: E402

from team import Team  # noqa: E402


class KubeSandboxes(Sandboxes):
    script = 'kube-sandbox.sh'


class KubeTeam(Team):
    def name(self, sandbox: str) -> str:
        return super().name(sandbox).lower()

    def _backend(self, sandbox: str, directory: Path) -> Any:
        return KubeBackend(self.name(sandbox), working_dir=str(directory))

    async def into(self, sandbox: str, directory: Path) -> None:
        await asyncio.to_thread(kube_sync.push, self.name(sandbox), directory)

    async def out_of(self, sandbox: str, directory: Path) -> None:
        await asyncio.to_thread(kube_sync.pull, self.name(sandbox), directory)
