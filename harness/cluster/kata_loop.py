"""H4's loop, unchanged, with its sandboxes in Kata pods.

Imports `harness/run-h4/loop.py` and replaces three things in it: the backend (`kubectl exec` for `sbx exec`), the
session (the repository is copied into the pod before it and out after it) and the command the harness runs with no
model (the same copies around it). Everything else, the prompts, the rounds, the ledger, the record, is H4's code.

The host's copy of the repository is the one that counts. A build or fix session's pod is copied back; a review's
is not, only its scratch directory, so nothing a review does to the repository survives it.

Two things a mount did not need. While a build or fix session runs, its pod's repository is copied every few minutes
to `repo-checkpoint` in the archive, so a pod that is lost does not take the whole session's work with it. And a pod
that is lost ends the run: `pod-lost.txt` and `stop.txt` say so, the process exits with status 75, and `build.sh`
goes to the run's record without starting another session.

With HEATCTL_CLAIM set, the loop is in an orchestrator pod and the pods mount the repository and the review's
scratch directory from its claim (`pod.py`): then nothing is copied and no checkpoint is made, and what is left of
this file is the backend and the pod that is lost.

    uv run --frozen --project <run-h4> python kata_loop.py build|rounds ...   (the arguments of loop.py)
"""

from __future__ import annotations

import os
import sys
from pathlib import Path
from typing import Any

import anyio

HERE = Path(__file__).resolve().parent
RUN_H4 = Path(os.environ.get('HEATCTL_RUN_H4') or Path(__file__).resolve().parent.parent / 'run-h4')
sys.path[:0] = [str(RUN_H4), str(HERE)]

import loop  # noqa: E402
from kube_backend import KubeBackend  # noqa: E402
from kube_sync import alive, pull, push  # noqa: E402

_run_session = loop.run_session
_live_sandboxes = loop.live_sandboxes
_rerun = loop.rerun
_review_pods: set[str] = set()
_in_batch: set[str] = set()
"""Pods whose directories were copied in for a whole batch of the harness's commands: no copy per command."""
CHECKPOINT_SECONDS = float(os.environ.get('HEATCTL_CHECKPOINT_SECONDS') or 300)
SHARED = bool(os.environ.get('HEATCTL_CLAIM'))
"""The pods mount the run's directories from the orchestrator's claim: no copies."""
POD_LOST = 75
"""The exit status of a stage that stopped because its pod was gone (EX_TEMPFAIL)."""


class PodLost(Exception):
    pass


def _lost(pod: str, archive: Path, during: str) -> PodLost:
    (archive / 'pod-lost.txt').write_text(f'{pod} during {during}\n')
    (archive / 'stop.txt').write_text(f'pod lost: {pod} during {during}\n')
    return PodLost(f'{pod} was lost during {during}')


def _repo_of(archive: Path) -> Path:
    return archive / 'repo'


def _scratch_of(archive: Path) -> Path:
    return archive / 'review-scratch'


def _copy_in(pod: str, archive: Path) -> None:
    if SHARED:
        return
    review = pod in _review_pods
    push(pod, _repo_of(archive), read_only=review)
    if review:
        _scratch_of(archive).mkdir(exist_ok=True)
        push(pod, _scratch_of(archive))


def _copy_out(pod: str, archive: Path) -> None:
    if SHARED:
        return
    if pod in _review_pods:
        pull(pod, _scratch_of(archive))
    else:
        pull(pod, _repo_of(archive))


async def _checkpoints(pod: str, archive: Path) -> None:
    """Every few minutes, the pod's repository as it stands, beside the host's own copy. A copy that fails (a file
    changed while it was read, or the pod went) is skipped: the next one, or the end of the session, says more."""
    while True:
        await anyio.sleep(CHECKPOINT_SECONDS)
        try:
            await anyio.to_thread.run_sync(lambda: pull(pod, _repo_of(archive), into=archive / 'repo-checkpoint'))
        except Exception:  # noqa: BLE001
            pass


async def run_session(*, archive: Path, backend: KubeBackend, **rest: Any) -> Any:
    pod, name = backend.name, str(rest.get('name'))
    if not alive(pod):
        raise _lost(pod, archive, f'the start of {name}')
    _copy_in(pod, archive)
    try:
        async with anyio.create_task_group() as tasks:
            if pod not in _review_pods and not SHARED:
                tasks.start_soon(_checkpoints, pod, archive)
            record = await _run_session(archive=archive, backend=backend, **rest)
            tasks.cancel_scope.cancel()
    finally:
        if not alive(pod):
            raise _lost(pod, archive, name)
    _copy_out(pod, archive)
    return record


def live_sandboxes(run: loop.Run) -> loop.Sandboxes:
    sandboxes = _live_sandboxes(run)
    inner = sandboxes.run_command
    assert inner is not None

    async def run_command(sandbox: str, command: str, timeout: float) -> tuple[int | None, str, float]:
        if sandbox in _in_batch:
            try:
                return await inner(sandbox, command, timeout)
            finally:
                if not alive(sandbox):
                    raise _lost(sandbox, run.archive, 'a command of the harness')
        if not alive(sandbox):
            raise _lost(sandbox, run.archive, 'a command of the harness')
        _copy_in(sandbox, run.archive)
        try:
            return await inner(sandbox, command, timeout)
        finally:
            if not alive(sandbox):
                raise _lost(sandbox, run.archive, 'a command of the harness')
            _copy_out(sandbox, run.archive)

    sandboxes.run_command = run_command
    return sandboxes


async def rerun(run: loop.Run, *args: Any, **kwargs: Any) -> dict:
    """The harness's re-run of the kept tests, one command each, with one copy in before them and one out after.
    A copy around every command cost three to five minutes a re-run on 1 December 2026 (63 tests, a scratch
    directory of 72 MB)."""
    pod = run.review_sandbox
    if not alive(pod):
        raise _lost(pod, run.archive, 'the re-run of the kept tests')
    _copy_in(pod, run.archive)
    _in_batch.add(pod)
    try:
        return await _rerun(run, *args, **kwargs)
    finally:
        _in_batch.discard(pod)
        if alive(pod):
            # The loop writes the re-run's record into the scratch directory on the host, after the last command;
            # the copy out is a mirror of the pod's, so the record is kept across it.
            written = {f.name: f.read_bytes() for f in _scratch_of(run.archive).glob('rerun-*.json')}
            _copy_out(pod, run.archive)
            for name, content in written.items():
                (_scratch_of(run.archive) / name).write_bytes(content)


def main() -> None:
    # The review pod's name, to tell the two apart: loop.py's own argument.
    names = [sys.argv[i + 1] for i, a in enumerate(sys.argv[:-1]) if a == '--review-sandbox']
    _review_pods.update(names)
    loop.SbxBackend = KubeBackend  # type: ignore[misc,assignment]
    loop.run_session = run_session  # type: ignore[assignment]
    loop.live_sandboxes = live_sandboxes
    loop.rerun = rerun
    try:
        loop.main()
    except PodLost as lost:
        print(f'kata_loop: {lost}', file=sys.stderr)
        sys.exit(POD_LOST)
    except BaseException as error:  # a task group wraps what was raised inside it
        lost = next((e for e in getattr(error, 'exceptions', ()) if isinstance(e, PodLost)), None)
        if lost is None:
            raise
        print(f'kata_loop: {lost}', file=sys.stderr)
        sys.exit(POD_LOST)


if __name__ == '__main__':
    main()
