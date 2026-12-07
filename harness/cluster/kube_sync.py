"""Copies between the host and a pod, since the two share no file system.

Under `sbx` the repository is a directory of the host mounted in the sandbox, and the loop works on it between
sessions with git. A pod is on another machine, so the directory is copied in before a session and out after it, as
an exact mirror each way: what is not in the source is gone from the target. The host's copy is the one that counts.
"""

from __future__ import annotations

import os
import shutil
import stat
import subprocess
from pathlib import Path

from kube_backend import CONTAINER, USER, kubectl

__all__ = ('push', 'pull', 'in_pod', 'alive')

_TAR_ENV = {**os.environ, 'COPYFILE_DISABLE': '1'}  # no AppleDouble files from the Mac's tar


def in_pod(pod: str, script: str, *args: str, stdin: int | None = None) -> subprocess.CompletedProcess[bytes]:
    """Run `sh -c script args...` in the pod as root."""
    flags = ['-i'] if stdin is not None else []
    return subprocess.run(
        [*kubectl(), 'exec', *flags, pod, '-c', CONTAINER, '--', 'sh', '-c', script, 'sh', *args],
        stdin=stdin, capture_output=True,
    )  # fmt: skip


def alive(pod: str) -> bool:
    """Whether a command can still be started in the pod."""
    return in_pod(pod, 'true').returncode == 0


def _checked(done: subprocess.CompletedProcess[bytes], what: str) -> None:
    if done.returncode != 0:
        raise RuntimeError(f'{what}: exit {done.returncode}: {done.stderr.decode(errors="replace").strip()[-400:]}')


def push(pod: str, directory: Path, *, read_only: bool = False) -> None:
    """Make `directory` in the pod a mirror of the host's, owned by the agent. `read_only` then binds it read-only,
    which is what the review sandbox's read-only mount was; root in the pod can undo it, which under sbx it could not."""
    path = str(directory)
    _checked(
        in_pod(pod, 'umount "$1" 2>/dev/null; rm -rf "$1" && mkdir -p "$1" && chown "$2:$2" "$(dirname "$1")"', path, USER),
        f'clearing {path} in {pod}',
    )
    tar = subprocess.Popen(
        ['tar', '--no-xattrs', '-C', path, '-cf', '-', '.'], stdout=subprocess.PIPE, stderr=subprocess.PIPE, env=_TAR_ENV
    )
    done = in_pod(pod, 'tar -C "$1" -xf - && chown -R "$2:$2" "$1"', path, USER, stdin=tar.stdout)
    tar.stdout.close()  # type: ignore[union-attr]
    if tar.wait() != 0:
        raise RuntimeError(f'reading {path}: {tar.stderr.read().decode(errors="replace").strip()[-400:]}')  # type: ignore[union-attr]
    _checked(done, f'copying {path} into {pod}')
    if read_only:
        _checked(in_pod(pod, 'mount --bind "$1" "$1" && mount -o remount,bind,ro "$1"', path), f'making {path} read-only in {pod}')


def _writable(root: Path) -> None:
    """A build's tests can leave directories it cannot write to; the host must still be able to remove them."""
    for current, dirs, _files in os.walk(root):
        for name in dirs:
            entry = Path(current, name)
            if not entry.is_symlink():
                entry.chmod(entry.stat().st_mode | stat.S_IRWXU)


def pull(pod: str, directory: Path, *, into: Path | None = None) -> None:
    """Make the host's `directory` a mirror of the pod's. The copy is unpacked beside it and swapped in whole, so a
    copy that fails leaves the host's as it was. With `into`, the pod's `directory` is mirrored there instead, and
    the host's own copy is left alone: a checkpoint."""
    path = str(directory)
    directory = into or directory
    fresh, old = directory.with_name(directory.name + '.incoming'), directory.with_name(directory.name + '.outgoing')
    for leftover in (fresh, old):
        if leftover.exists():
            _writable(leftover)
            shutil.rmtree(leftover)
    fresh.mkdir(parents=True)
    try:
        _unpack(pod, path, fresh)
    except BaseException:
        _writable(fresh)
        shutil.rmtree(fresh, ignore_errors=True)
        raise
    if directory.exists():
        directory.rename(old)
    fresh.rename(directory)
    if old.exists():
        _writable(old)
        shutil.rmtree(old)


def _unpack(pod: str, path: str, fresh: Path) -> None:
    read = subprocess.Popen(
        [*kubectl(), 'exec', pod, '-c', CONTAINER, '--', 'tar', '-C', path, '-cf', '-', '.'],
        stdout=subprocess.PIPE, stderr=subprocess.PIPE,
    )  # fmt: skip
    unpack = subprocess.run(['tar', '-C', str(fresh), '-xf', '-'], stdin=read.stdout, capture_output=True, env=_TAR_ENV)
    read.stdout.close()  # type: ignore[union-attr]
    if read.wait() != 0:
        raise RuntimeError(f'reading {path} in {pod}: {read.stderr.read().decode(errors="replace").strip()[-400:]}')  # type: ignore[union-attr]
    _checked(unpack, f'unpacking {path} from {pod}')
