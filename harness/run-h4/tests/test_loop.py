"""H4's rules: triage by status, the stop after the first review that leaves nothing open, the ledger's rounds,
and the review's guard on the repository, with sessions and sandboxes replaced."""

from __future__ import annotations

import json
import time
import subprocess
from pathlib import Path

import pytest

import loop
from loop import FIX_ROUNDS, Run, Sandboxes

HERE = Path(__file__).resolve().parent.parent
HIGH = json.dumps({'issues': [{'severity': 'high', 'status': 'broken', 'clause': 'B1'}]})
MEDIUM = json.dumps({'issues': [{'severity': 'medium', 'status': 'broken', 'clause': 'F1.AC2'}]})
CLEAN = json.dumps({'issues': []})
EMPTY = {'build': '', 'clauses': {}}


@pytest.fixture
def run(tmp_path) -> Run:
    repo, archive = tmp_path / 'repo', tmp_path / 'archive'
    repo.mkdir(), archive.mkdir()
    for args in (['init', '-q'], ['add', 'SPEC.md']):
        (repo / 'SPEC.md').write_text('spec\n')
        subprocess.run(['git', '-C', str(repo), *args], check=True)
    subprocess.run(['git', '-C', str(repo), '-c', 'user.name=t', '-c', 'user.email=t@t', 'commit', '-qm', 'spec'], check=True)
    return Run(archive, repo, HERE, 'build-sb', 'review-sb')


class Script:
    """Stands in for the sessions and the review sandbox: reviews are read from a list, in order."""

    def __init__(self, reviews: list[str | None], on_review=None, timeout_after: str | None = None,
                 ledgers: list[dict | None] | None = None, exits: dict[str, int | None] | None = None,
                 on_fix: dict | None = None, on_check: dict | None = None):
        self.reviews, self.calls, self.on_review, self.timeout_after = list(reviews), [], on_review, timeout_after
        self.ledgers = None if ledgers is None else list(ledgers)
        self.exits, self.commands, self.on_fix, self.on_check = dict(exits or {}), [], on_fix or {}, on_check or {}
        self.run: Run | None = None

    async def session(self, name: str, prompt: str, sandbox: str, limit: float | None = None) -> None:
        self.calls.append((name, sandbox, prompt))
        if name.startswith('review-') and self.on_review:
            self.on_review(self.run)
        if name.startswith('review-'):
            kept = EMPTY if self.ledgers is None else self.ledgers.pop(0) if self.ledgers else None
            if kept is not None:
                self.run.review_dir.mkdir(parents=True, exist_ok=True)
                (self.run.review_dir / 'ledger.json').write_text(json.dumps(kept))
        if name.startswith('fix-'):
            self.exits.update(self.on_fix)
        if '-check-' in name:
            self.exits.update(self.on_check)
        if name == self.timeout_after:
            self.run.timed_out.write_text('timeout\n')

    async def read_review(self, sandbox: str) -> str | None:
        return self.reviews.pop(0)

    async def clear_review(self, sandbox: str) -> None:
        pass

    async def run_command(self, sandbox: str, command: str, timeout: float):
        self.commands.append(command)
        return self.exits.get(command, 0), 'out', 1.0

    @property
    def names(self) -> list[str]:
        return [name for name, _, _ in self.calls]

    def sandboxes(self) -> Sandboxes:
        return Sandboxes(read_review=self.read_review, clear_review=self.clear_review, run_command=self.run_command)


async def go(run: Run, script: Script) -> str:
    script.run = run
    return await loop.rounds(run, script.session, script.sandboxes())


STOP = 'nothing broken or not tested'


async def test_it_stops_at_the_first_review_that_leaves_nothing_open(run):
    script = Script([CLEAN])
    assert await go(run, script) == STOP
    assert script.names == ['review-1']


async def test_a_broken_issue_goes_to_a_fix_whatever_its_severity(run):
    script = Script([MEDIUM, CLEAN])
    assert await go(run, script) == STOP
    assert script.names == ['review-1', 'fix-1', 'review-2']
    assert 'whatever its severity' in script.calls[1][2]


async def test_a_low_issue_with_no_status_is_not_open(run):
    script = Script([json.dumps({'issues': [{'severity': 'low', 'clause': 'R1'}]})])
    assert await go(run, script) == STOP


async def test_a_high_issue_goes_to_a_fix_session_in_the_build_sandbox_and_is_reviewed_again(run):
    script = Script([HIGH, CLEAN])
    assert await go(run, script) == STOP
    assert script.names == ['review-1', 'fix-1', 'review-2']
    assert [sandbox for _, sandbox, _ in script.calls] == ['review-sb', 'build-sb', 'review-sb']
    assert HIGH in script.calls[1][2], 'the fix session is given the review'
    assert HIGH not in script.calls[2][2], 'a later review starts from the ledger, not from the last result'


async def test_it_gives_up_after_the_fix_rounds(run):
    script = Script([HIGH] * (FIX_ROUNDS + 1))
    assert await go(run, script) == f'{FIX_ROUNDS} fix rounds done'
    assert script.names.count('fix-1') == 1 and sum(n.startswith('fix-') for n in script.names) == FIX_ROUNDS
    assert sum(n.startswith('review-') for n in script.names) == FIX_ROUNDS + 1


@pytest.mark.parametrize('result', [None, 'not json', '{"no": "issues"}'])
async def test_an_unreadable_review_stops_the_loop(run, result):
    script = Script([result])
    assert await go(run, script) == 'review 1 wrote no readable result'
    assert script.names == ['review-1']


async def test_the_time_being_up_stops_the_loop_before_a_fix(run):
    script = Script([HIGH], timeout_after='review-1')
    assert await go(run, script) == 'time is up'
    assert script.names == ['review-1']


async def test_a_reviewer_that_changes_the_repository_is_recorded_and_undone(run):
    def tamper(run: Run) -> None:
        (run.repo / 'SPEC.md').write_text('changed by the reviewer\n')
        (run.repo / 'new.go').write_text('package x\n')

    script = Script([CLEAN], on_review=tamper)
    await go(run, script)
    assert (run.repo / 'SPEC.md').read_text() == 'spec\n'
    assert not (run.repo / 'new.go').exists()
    assert (run.archive / 'review-changed-repo.txt').read_text() == 'review-1\n'
    patch = (run.archive / 'review-1-changes.patch').read_text()
    assert 'changed by the reviewer' in patch and 'new.go' in patch


LEDGER = {'build': 'make', 'clauses': {
    'L3': {'status': 'confirmed', 'shown_by': 'test', 'test': 't-l3', 'files': ['log.go']},
    'F1.AC2': {'status': 'broken', 'shown_by': 'test', 'test': 't-f1', 'files': ['config.go']},
    'C4': {'status': 'confirmed', 'shown_by': 'reading', 'files': ['control.go']}}}


async def test_an_open_clause_in_the_ledger_keeps_the_loop_going(run):
    closed = {'build': 'make', 'clauses': {c: {**e, 'status': 'confirmed'} for c, e in LEDGER['clauses'].items()}}
    script = Script([CLEAN, CLEAN], ledgers=[LEDGER, closed], exits={'t-f1': 1}, on_fix={'t-f1': 0})
    assert await go(run, script) == STOP
    assert script.names == ['review-1', 'fix-1', 'review-2']
    assert 'F1.AC2' in script.calls[1][2], 'the fix session gets the open clause from the ledger'


async def test_the_first_reviews_tests_are_checked_on_the_same_code(run):
    closed = {'build': 'make', 'clauses': {c: {**e, 'status': 'confirmed'} for c, e in LEDGER['clauses'].items()}}
    script = Script([MEDIUM, MEDIUM, CLEAN], ledgers=[LEDGER, LEDGER, closed], exits={'t-f1': 1, 't-l3': 1},
                    on_check={'t-l3': 0}, on_fix={'t-f1': 0})
    assert await go(run, script) == STOP
    assert script.names == ['review-1', 'review-1-check-1', 'fix-1', 'review-2'], 'L3 is confirmed but its test fails: back to a check'
    assert 'L3' in script.calls[1][2] and 'F1.AC2' not in script.calls[1][2]
    assert (run.archive / 'rerun-check-1-2.json').exists(), 'the check session is followed by another run of the tests'
    record = json.loads((run.archive / 'rerun-check-1-1.json').read_text())
    assert record['tests']['L3']['matches'] is False and record['tests']['F1.AC2']['matches'] is True


async def test_tests_that_match_the_ledger_need_no_check(run):
    script = Script([CLEAN], ledgers=[{'build': 'make', 'clauses': {'L3': LEDGER['clauses']['L3']}}])
    assert await go(run, script) == STOP
    assert script.names == ['review-1']
    assert script.commands == ['make', 't-l3']


async def test_a_later_review_starts_from_the_ledger_with_the_rerun_the_changed_files_and_the_challenges(run):
    closed = {'build': 'make', 'clauses': {c: {**e, 'status': 'confirmed'} for c, e in LEDGER['clauses'].items()}}
    script = Script([MEDIUM, CLEAN], ledgers=[LEDGER, closed], exits={'t-f1': 1})

    async def fix_session(name, prompt, sandbox, limit=None):
        script.calls.append((name, sandbox, prompt))
        script.exits['t-f1'] = 0
        (run.repo / 'config.go').write_text('package main\n')
        loop.commit_session(run, name)

    original = script.session

    async def session(name, prompt, sandbox, limit=None):
        if name.startswith('fix-'):
            return await fix_session(name, prompt, sandbox)
        return await original(name, prompt, sandbox, limit)

    script.run = run
    assert await loop.rounds(run, session, script.sandboxes()) == STOP
    second = script.calls[2][2]
    assert 'ledger.json' in second and 'rerun-2.json' in second
    assert 'whose files changed: F1.AC2' in second
    later = json.loads((run.archive / 'later-2.json').read_text())
    assert later['touched'] == ['F1.AC2'] and sorted(later['challenges']) == ['C4', 'L3']
    assert 'Give each issue a severity' in second, 'the definitions and the result format stay'
    assert (run.archive / 'rerun-2.json').exists() and (run.review_dir / 'rerun-2.json').exists()


async def test_tests_that_never_reproduce_stop_the_run_after_three_checks(run):
    script = Script([MEDIUM] * 4, ledgers=[LEDGER] * 4, exits={'t-f1': 1, 't-l3': 1})
    assert await go(run, script) == f"review 1's tests do not reproduce after {loop.CHECKS} checks"
    assert script.names == ['review-1'] + [f'review-1-check-{k}' for k in range(1, loop.CHECKS + 1)]
    assert (run.archive / 'check-1-failed.txt').read_text() == 'L3\n'


async def test_a_later_check_runs_only_what_that_review_added_or_changed(run):
    later = {'build': 'make', 'clauses': {**{c: {**e, 'status': 'confirmed'} for c, e in LEDGER['clauses'].items()},
                                         'X1': {'status': 'confirmed', 'shown_by': 'test', 'test': 't-x1'}}}
    script = Script([MEDIUM, CLEAN], ledgers=[LEDGER, later], exits={'t-f1': 1}, on_fix={'t-f1': 0})
    assert await go(run, script) == STOP
    assert set(json.loads((run.archive / 'rerun-check-2-1.json').read_text())['tests']) == {'F1.AC2', 'X1'}


async def test_a_review_that_writes_no_ledger_goes_to_a_check(run):
    script = Script([CLEAN, CLEAN], ledgers=[None, EMPTY])
    assert await go(run, script) == STOP
    assert script.names == ['review-1', 'review-1-check-1']
    assert 'no readable' in script.calls[1][2]


async def test_clauses_a_review_left_unreviewed_get_another_review_with_no_fix(run):
    (run.repo / 'SPEC.md').write_text('- C1: one.\n- C2: two.\n')
    first = {'build': '', 'clauses': {'C1': {'status': 'confirmed', 'shown_by': 'reading'}}}
    second = {'build': '', 'clauses': {**first['clauses'], 'C2': {'status': 'confirmed', 'shown_by': 'reading'}}}
    script = Script([CLEAN, CLEAN], ledgers=[first, second])
    assert await go(run, script) == STOP
    assert script.names == ['review-1', 'review-2'], 'nothing to fix, so no fix session'
    assert json.loads((run.archive / 'later-2.json').read_text())['unreviewed'] == ['C2']
    assert 'no entry for yet: C2' in script.calls[1][2].replace('\n', ' ')


async def test_a_check_session_is_told_the_clauses_that_share_a_failing_command(run):
    shared = {'build': 'make', 'clauses': {
        'L3': {'status': 'confirmed', 'shown_by': 'test', 'test': 't-all'},
        'F1.AC2': {'status': 'broken', 'shown_by': 'test', 'test': 't-all'},
        'C4': {'status': 'confirmed', 'shown_by': 'test', 'test': 't-c4'}}}
    script = Script([MEDIUM] * 4, ledgers=[shared] * 4, exits={'t-all': 1})
    await go(run, script)
    check = script.calls[1][2].replace('\n', ' ')
    assert 'run: L3.' in check and 'give each its own: F1.AC2.' in check


async def test_a_review_is_given_its_own_time_limit(run):
    script = Script([CLEAN])
    limits = []
    original = script.session

    async def session(name, prompt, sandbox, limit=None):
        limits.append((name, limit))
        return await original(name, prompt, sandbox, limit)

    script.run = run
    await loop.rounds(run, session, script.sandboxes())
    assert limits == [('review-1', loop.REVIEW_SECONDS)]
    assert str(loop.REVIEW_SECONDS // 60) + ' minutes' in script.calls[0][2]


def sessions_that_time_out(run, monkeypatch):
    async def timeout(*, archive, run_id, name, prompt, backend, deadline):
        return {'status': 'timeout'}

    monkeypatch.setattr(loop, 'run_session', timeout)
    monkeypatch.setattr(loop, 'SbxBackend', lambda *a, **k: None)


async def test_a_review_stopped_at_its_own_limit_is_marked_and_the_run_goes_on(run, monkeypatch):
    sessions_that_time_out(run, monkeypatch)
    session = loop.live_session(run, 'r', deadline=time.time() + 3600)
    await session('review-1', 'p', run.review_sandbox, limit=60)
    assert (run.archive / 'review-1.capped').exists() and not run.timed_out.exists()


async def test_a_session_stopped_at_the_runs_deadline_ends_the_run(run, monkeypatch):
    sessions_that_time_out(run, monkeypatch)
    session = loop.live_session(run, 'r', deadline=time.time() - 1)
    await session('review-1', 'p', run.review_sandbox, limit=60)
    assert run.timed_out.exists() and not (run.archive / 'review-1.capped').exists()


async def test_a_reviewer_that_changes_nothing_leaves_no_trace(run):
    await go(run, Script([CLEAN]))
    assert not (run.archive / 'review-changed-repo.txt').exists()


def log(run: Run, fmt: str) -> list[str]:
    done = subprocess.run(['git', '-C', str(run.repo), 'log', f'--format={fmt}'], capture_output=True, text=True, check=True)
    return done.stdout.splitlines()


def status(run: Run) -> str:
    return subprocess.run(['git', '-C', str(run.repo), 'status', '--porcelain'], capture_output=True, text=True, check=True).stdout


def sessions_that_write(run, monkeypatch):
    """`live_session` with the session itself replaced by one that edits the repository."""

    async def write(*, archive, run_id, name, prompt, backend, deadline):
        (run.repo / 'SPEC.md').write_text(f'changed by {name}\n')
        (run.repo / f'{name}.go').write_text('package main\n')
        return {'status': 'success'}

    monkeypatch.setattr(loop, 'run_session', write)
    monkeypatch.setattr(loop, 'SbxBackend', lambda *a, **k: None)
    return loop.live_session(run, 'r', deadline=0.0)


async def test_a_build_or_fix_session_leaves_its_work_committed_by_the_harness(run, monkeypatch):
    session = sessions_that_write(run, monkeypatch)
    await session('build', 'p', run.build_sandbox)
    await session('fix-1', 'p', run.build_sandbox)
    assert log(run, '%s') == ['fix-1: the working tree as the session left it', 'build: the working tree as the session left it', 'spec']
    assert log(run, '%an')[:2] == ['heatctl-harness', 'heatctl-harness']
    assert status(run) == '', 'nothing left uncommitted'


async def test_a_review_session_is_not_committed(run, monkeypatch):
    session = sessions_that_write(run, monkeypatch)
    await session('review-1', 'p', run.review_sandbox)
    assert log(run, '%s') == ['spec']


def test_nothing_to_commit_makes_no_commit(run):
    loop.commit_session(run, 'fix-1')
    assert log(run, '%s') == ['spec']


def test_ignored_files_stay_out_and_the_repositorys_hooks_do_not_run(run):
    (run.repo / '.gitignore').write_text('bin/\n')
    (run.repo / 'bin').mkdir()
    (run.repo / 'bin' / 'heatctl').write_text('binary\n')
    hook = run.repo / '.git' / 'hooks' / 'pre-commit'
    hook.write_text('#!/bin/sh\nexit 1\n')
    hook.chmod(0o755)
    loop.commit_session(run, 'build')
    files = subprocess.run(['git', '-C', str(run.repo), 'show', '--name-only', '--format=', 'HEAD'], capture_output=True, text=True).stdout.split()
    assert files == ['.gitignore'], 'the build output stays out; the failing hook did not stop the commit'


def test_the_tool_state_the_shell_leaves_in_the_repository_is_named_for_removal(run):
    """The directory is the framework's; if it renames it, this fails and the deliverable would carry the new one."""
    from pydantic_ai_harness._workspace import METADATA_DIR

    assert loop.TOOL_STATE == METADATA_DIR
