"""The framework's conformance suite, and the copies in and out, against real Kata pods on the homelab cluster.

Slow: a pod takes a minute or two to set itself up. Skipped unless HEATCTL_KUBE_TESTS=1, since it makes pods on a
real cluster. Run from run-h4's environment:

    HEATCTL_KUBE_TESTS=1 uv run --frozen --project harness/run-h4 \
        python -m pytest harness/cluster/tests -c /dev/null -p no:cacheprovider
"""

from __future__ import annotations

import json
import os
import secrets
import subprocess
import sys
import time
from pathlib import Path

import pytest

HERE = Path(__file__).resolve().parent.parent
RUN_H4 = Path(os.environ.get('HEATCTL_RUN_H4') or Path(__file__).resolve().parent.parent.parent / 'run-h4')
sys.path[:0] = [str(RUN_H4), str(HERE)]

pytestmark = pytest.mark.skipif(os.environ.get('HEATCTL_KUBE_TESTS') != '1', reason='set HEATCTL_KUBE_TESTS=1 to make pods')

from pydantic_ai.workspaces.conformance import WorkspaceBackendSuite  # noqa: E402

import pod as pod_spec  # noqa: E402
from kube_backend import KubeBackend, kubectl  # noqa: E402
from kube_sync import in_pod, pull, push  # noqa: E402

WORK = '/work/conformance'


def make_pod() -> str:
    name = f'kata-conformance-{secrets.token_hex(3)}'
    made = subprocess.run([*kubectl(), 'apply', '-f', '-'], input=json.dumps(pod_spec.pod(name, WORK)), capture_output=True, text=True)
    assert made.returncode == 0, made.stderr
    for _ in range(90):
        if in_pod(name, 'test -f /ready').returncode == 0:
            break
        time.sleep(4)
    else:
        raise AssertionError(f'{name} was not ready')
    assert in_pod(name, '! test -e /setup-failed').returncode == 0
    return name


def remove_pod(name: str) -> None:
    subprocess.run([*kubectl(), 'delete', 'pod', name, '--grace-period=0', '--force', '--ignore-not-found'], capture_output=True)


@pytest.fixture(scope='module')
def sandbox():
    name = make_pod()
    try:
        yield name
    finally:
        remove_pod(name)


@pytest.fixture
def made():
    names: list[str] = []
    yield names
    for name in names:
        remove_pod(name)


class TestKubeBackend(WorkspaceBackendSuite):
    @pytest.fixture
    def backend(self, sandbox):
        return KubeBackend(sandbox, working_dir=WORK)

    @pytest.fixture
    def attach_backend(self):
        return lambda ref: KubeBackend(ref.id, working_dir=WORK)

    @pytest.fixture
    def destructive_backend(self, made):
        def build() -> KubeBackend:
            name = make_pod()
            made.append(name)
            return KubeBackend(name, working_dir=WORK)

        return build

    @pytest.fixture
    def destroy_environment(self):
        async def destroy(backend: KubeBackend) -> None:
            remove_pod(backend.name)

        return destroy


async def test_a_command_runs_as_the_agent_with_sudo(sandbox):
    done = await KubeBackend(sandbox, working_dir=WORK).run(['sh', '-c', 'id -un; echo $HOME; pwd; sudo -n id -u; go version'])
    assert done.exit_code == 0, done.stderr
    user, home, cwd, root, go = done.stdout.splitlines()
    assert (user, home, cwd, root) == ('agent', '/home/agent', WORK, '0') and go.startswith('go version')


async def test_a_failing_command_that_prints_an_error_is_a_result(sandbox):
    done = await KubeBackend(sandbox, working_dir=WORK).run(['sh', '-c', 'echo "error: not kubectl\'s" >&2; exit 1'])
    assert done.exit_code == 1 and "not kubectl's" in done.stderr


def test_a_directory_goes_in_and_comes_out_as_a_mirror(sandbox, tmp_path):
    local = tmp_path / 'archive' / 'repo'
    (local / 'sub').mkdir(parents=True)
    (local / 'kept.txt').write_text('kept\n')
    (local / 'sub' / 'gone.txt').write_text('gone\n')
    (local / 'link').symlink_to('kept.txt')
    push(sandbox, local)
    changed = in_pod(
        sandbox,
        'cd "$1" && test "$(stat -c %U kept.txt)" = agent && rm sub/gone.txt && echo new > sub/new.txt && '
        'mkdir locked && echo x > locked/x && chmod 500 locked && chmod 755 sub/new.txt',
        str(local),
    )
    assert changed.returncode == 0, changed.stderr
    pull(sandbox, local)
    assert (local / 'kept.txt').read_text() == 'kept\n' and (local / 'link').is_symlink()
    assert not (local / 'sub' / 'gone.txt').exists() and (local / 'sub' / 'new.txt').read_text() == 'new\n'
    assert os.access(local / 'sub' / 'new.txt', os.X_OK) and (local / 'locked' / 'x').read_text() == 'x\n'
    pull(sandbox, local)  # a second copy must be able to replace a directory the first left read-only


def test_a_read_only_copy_refuses_the_agent(sandbox, tmp_path):
    local = tmp_path / 'archive2' / 'repo'
    local.mkdir(parents=True)
    (local / 'a.txt').write_text('a\n')
    push(sandbox, local, read_only=True)
    refused = subprocess.run(
        [*kubectl(), 'exec', sandbox, '-c', 'box', '--', 'runuser', '-u', 'agent', '--', 'sh', '-c', f'echo b > {local}/a.txt'],
        capture_output=True, text=True,
    )  # fmt: skip
    assert refused.returncode != 0 and 'Read-only' in refused.stderr
    (local / 'a.txt').write_text('a2\n')
    push(sandbox, local, read_only=True)  # the next copy replaces a read-only one
    assert in_pod(sandbox, 'cat "$1/a.txt"', str(local)).stdout == b'a2\n'


async def test_how_long_a_command_takes(sandbox):
    """Not a pass or fail on speed: prints it, for the notes."""
    backend = KubeBackend(sandbox, working_dir=WORK)
    await backend.run(['true'])
    start = time.monotonic()
    for _ in range(5):
        await backend.run(['true'])
    print(f'\nkubectl exec round trip: {(time.monotonic() - start) / 5:.2f} s')


def test_a_checkpoint_leaves_the_hosts_copy_alone(sandbox, tmp_path):
    local = tmp_path / 'archive3' / 'repo'
    local.mkdir(parents=True)
    (local / 'a.txt').write_text('host\n')
    push(sandbox, local)
    assert in_pod(sandbox, 'echo pod > "$1/a.txt" && echo more > "$1/b.txt"', str(local)).returncode == 0
    checkpoint = tmp_path / 'archive3' / 'repo-checkpoint'
    pull(sandbox, local, into=checkpoint)
    assert (local / 'a.txt').read_text() == 'host\n' and not (local / 'b.txt').exists()
    assert (checkpoint / 'a.txt').read_text() == 'pod\n' and (checkpoint / 'b.txt').read_text() == 'more\n'
    pull(sandbox, local, into=checkpoint)  # the next checkpoint replaces the last


def test_a_pod_that_is_gone_is_not_alive_and_a_copy_from_it_fails_whole(tmp_path):
    from kube_sync import alive

    gone = 'kata-conformance-no-such-pod'
    assert not alive(gone)
    local = tmp_path / 'archive4' / 'repo'
    local.mkdir(parents=True)
    (local / 'a.txt').write_text('host\n')
    with pytest.raises(RuntimeError):
        pull(gone, local)
    assert (local / 'a.txt').read_text() == 'host\n' and not local.with_name('repo.incoming').exists()


async def test_a_session_whose_pod_is_lost_ends_the_run_and_keeps_the_hosts_copy(tmp_path, monkeypatch):
    import kata_loop

    name = make_pod()
    try:
        archive = tmp_path / 'archive5'
        (archive / 'repo').mkdir(parents=True)
        (archive / 'repo' / 'SPEC.md').write_text('spec\n')

        async def session_that_loses_its_pod(*, archive, backend, **rest):
            assert in_pod(backend.name, 'echo work > "$1/work.txt"', str(archive / 'repo')).returncode == 0
            remove_pod(backend.name)
            for _ in range(30):
                if not kata_loop.alive(backend.name):
                    break
                time.sleep(1)
            return {'status': 'error'}

        monkeypatch.setattr(kata_loop, '_run_session', session_that_loses_its_pod)
        with pytest.raises(BaseException) as raised:
            await kata_loop.run_session(archive=archive, backend=KubeBackend(name, working_dir=str(archive / 'repo')), name='build')
        errors = getattr(raised.value, 'exceptions', (raised.value,))
        assert any(isinstance(e, kata_loop.PodLost) for e in errors)
        assert (archive / 'pod-lost.txt').read_text() == f'{name} during build\n'
        assert (archive / 'stop.txt').read_text().startswith('pod lost: ')
        assert sorted(p.name for p in (archive / 'repo').iterdir()) == ['SPEC.md']
    finally:
        remove_pod(name)
