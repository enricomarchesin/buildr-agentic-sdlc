"""The Kata candidate: a workspace of the same shape as H4's, in a pod on a Kubernetes cluster.

A trial, not a harness version: no counted build has run on it (`README.md`, ADR 006). It builds on
`cli_backend.CliBackend` of `harness/run-h4/`, and differs from the sbx backend in how a command is run
and in how a pod that is gone looks. It makes and removes nothing: `kube_cage.sh` does.

A command runs as the user `agent`, as it did under `sbx`, from the same absolute directory as on the host.
`kubectl exec` has no flag for a directory, a user or the environment, so `runuser` and `env` set them.

Settings, from the environment: HEATCTL_KUBECONFIG (default ~/.kube/homelab.yaml), HEATCTL_KUBE_CONTEXT (homelab),
HEATCTL_KUBE_NAMESPACE (sandboxes). The kubeconfig and the context are always passed: the default kubeconfig on the
author's machine points at other clusters. With HEATCTL_KUBE_IN_CLUSTER set, the loop is itself in a pod of the
cluster (`build-in-cluster.sh`): `kubectl` then uses the pod's own account, and there is no other cluster to mistake.
"""

from __future__ import annotations

import os
import re
from collections.abc import Mapping, Sequence

from cli_backend import CliBackend
from pydantic_ai.workspaces import CommandResult

__all__ = ('KubeBackend', 'kubectl')

CONTAINER = 'box'
USER = 'agent'
HOME = f'/home/{USER}'
_TOOL_ERRORS = ('Error from server', 'error: ', 'Unable to connect to the server', 'Error: ', 'E1', 'E0')
_COMMAND_EXITED = 'command terminated with exit code'
_TRAILER = re.compile(r'command terminated with exit code \d+\n?\Z')


def kubectl() -> list[str]:
    """`kubectl` with the cluster named in full, so that no command falls back on the default context."""
    if os.environ.get('HEATCTL_KUBE_IN_CLUSTER'):
        return ['kubectl', '--namespace', os.environ.get('HEATCTL_KUBE_NAMESPACE') or 'sandboxes']
    return [
        'kubectl',
        '--kubeconfig', os.environ.get('HEATCTL_KUBECONFIG') or os.path.expanduser('~/.kube/homelab.yaml'),
        '--context', os.environ.get('HEATCTL_KUBE_CONTEXT') or 'homelab',
        '--namespace', os.environ.get('HEATCTL_KUBE_NAMESPACE') or 'sandboxes',
    ]  # fmt: skip


class KubeBackend(CliBackend):
    """Run commands in an existing pod, as `agent`, from the directory the repository was copied to."""

    provider = 'kube'
    tool = 'kubectl'
    client_env = {name: value for name, value in os.environ.items() if name.startswith('KUBERNETES_')}
    """Where the cluster's API is, for `kubectl` in a pod: the framework starts the tool without this process's
    environment, and `kubectl` then asks localhost:8080 (the first run in the cluster, 2 December 2026). Empty on
    the host, where the kubeconfig is named on the command line."""
    stop_timeout = 20.0
    """A command in a pod goes through the cluster's API, the node and the guest's agent: slower than `sbx exec`."""

    def command_line(self, workdir: str, env: Mapping[str, str], inner: Sequence[str]) -> list[str]:
        base = kubectl()
        base[0] = self._tool
        settings = [f'{name}={value}' for name, value in {'HOME': HOME, 'USER': USER, 'LOGNAME': USER, **env}.items()]
        # Without `-i`, the command's standard input in the pod is left open and a `read` waits for ever; the
        # framework's contract is a standard input at its end.
        return [*base, 'exec', self._name, '-c', CONTAINER, '--',
                'runuser', '-u', USER, '--', 'env', '-C', workdir, *settings,
                'sh', '-c', 'exec "$@" < /dev/null', 'sh', *inner]  # fmt: skip

    async def _exec(self, argv: Sequence[str], *, env: Mapping[str, str], timeout: float | None, workdir: str) -> CommandResult:
        result = await super()._exec(argv, env=env, timeout=timeout, workdir=workdir)
        # kubectl adds its own line to standard error when the command exits non-zero; it is not the command's.
        stderr = _TRAILER.sub('', result.stderr)
        return result if stderr == result.stderr else CommandResult(exit_code=result.exit_code, stdout=result.stdout, stderr=stderr)

    def tool_failed(self, result: CommandResult) -> bool:
        # kubectl exits with the command's own status, and says so; without that line a failure is kubectl's:
        # the pod is not there, or the cluster did not answer.
        if result.exit_code == 0 or _COMMAND_EXITED in result.stderr:
            return False
        return result.stderr.lstrip().startswith(_TOOL_ERRORS)

    def maybe_destroyed(self, result: CommandResult) -> bool:
        # A pod deleted during a command ends the stream, and kubectl exits non-zero with no word of the command.
        return super().maybe_destroyed(result) or (result.exit_code != 0 and _COMMAND_EXITED not in result.stderr)
