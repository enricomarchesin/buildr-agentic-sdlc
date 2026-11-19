"""H4's loop: a build session, then review and fix rounds until the review leaves nothing open.

    loop.py build  ...    the build session, in the build sandbox
    loop.py rounds ...    review, and fix what is broken or not tested, until nothing is or the cap

`build.sh` runs the two with the review sandbox made in between. Both share the run's time
budget, a `deadline` kept in the archive, and no session starts once it has passed.

What H4 changes from H2, the review made better in one version:

- Triage: a fix session deals with every issue the review marks `broken` or `not tested`, whatever
  its severity, and the loop stops after the first review that leaves none, in its result or its
  ledger. Severities are still recorded.
- The ledger (`ledger.py`): the first review writes, besides its result, a ledger of every clause in
  its working directory, which the harness keeps for the run. After every review the harness runs the
  tests that review added or changed on the code it reviewed; what does not reproduce what the ledger
  records goes back to a short session that fixes the test or the status, and is run again, at most
  `CHECKS` times before the run stops. Every later review starts from the ledger: the harness first
  runs all its tests on the changed code, lists the clauses whose files the fix changed, and picks
  five confirmed clauses for the review to challenge.
- Each review session has a limit of its own, `REVIEW_SECONDS`, inside the run's, and writes its ledger and
  result as it goes; a clause with no ledger entry is not reviewed yet, and a review that leaves some and
  nothing to fix is followed by another review rather than a fix.

After each build and fix session the harness commits what the session left uncommitted, so the
repository's history holds every round's code.
"""

from __future__ import annotations

import argparse
import math
import os
import json
import time
import shutil
import subprocess
import sys
from collections.abc import Awaitable, Callable
from dataclasses import dataclass
from pathlib import Path

import anyio

import ledger
import reviews
from models import load_env
from sbx_backend import SbxBackend
from session import run_session

FIX_ROUNDS = 5
REVIEW_SECONDS = int(os.environ.get('HEATCTL_REVIEW_TIMEOUT', 9000))
"""A review session's own limit, inside the run's: a review that does not converge ends here, and what it has written so
far is what counts. 150 minutes: the longest first reviews that finished took 99 (a cloud model) and 143 (a local one);
one that did not converge took the whole six hours and left nothing."""
CHECKS = 3
"""Check sessions after a review before the run stops: its tests must reproduce on the code it reviewed."""
TOOL_STATE = '.pydantic-ai-harness'
"""Where the framework's shell tool keeps its job logs: in the working directory, which is the repository.
It ignores itself in git, and is of no use once a session is over, so it does not stay in the deliverable."""
REVIEW_FILE = '/tmp/heatctl-review.json'
"""Where the reviewer writes its result, inside the review sandbox (`review-prompt.txt`)."""

EXIT_CODES = {'success': 0, 'timeout': 124}
"""The build session's exit status in the record, as H0's was the vendor harness's."""

Session = Callable[..., Awaitable[None]]
"""name, prompt, sandbox, and `limit`, seconds a session may run, inside the run's deadline"""


@dataclass(frozen=True)
class Run:
    archive: Path
    repo: Path
    here: Path
    build_sandbox: str
    review_sandbox: str
    run_id: str = 'run'
    deadline: float = math.inf

    def prompt(self, file: str, **fields: str) -> str:
        # What `$(cat file)` gave H0: the file without its trailing newlines, with its {fields} filled in.
        text = (self.here / file).read_text().rstrip('\n')
        for name, value in {'review_dir': str(self.review_dir), 'review_minutes': str(REVIEW_SECONDS // 60), **fields}.items():
            text = text.replace('{' + name + '}', value)
        return text

    @property
    def review_dir(self) -> Path:
        """The review's working directory: in the archive, writable in the review sandbox, kept for the run."""
        return self.archive / 'review-scratch'

    @property
    def timed_out(self) -> Path:
        return self.archive / 'timeout'


@dataclass
class Sandboxes:
    """What a review needs from its sandbox, which a test replaces."""

    read_review: Callable[[str], Awaitable[str | None]]
    clear_review: Callable[[str], Awaitable[None]]
    run_command: Callable[[str, str, float], Awaitable[tuple[int | None, str, float]]] | None = None
    """sandbox, command, timeout -> exit status (None if it did not finish), output, seconds"""


def git(repo: Path, *args: str, index: Path | None = None) -> str:
    env = {**os.environ, **({'GIT_INDEX_FILE': str(index)} if index else {})}
    done = subprocess.run(['git', '-C', str(repo), *args], capture_output=True, text=True, env=env)
    return done.stdout.strip()


def snapshot(run: Run) -> str:
    """The working tree as a git tree, untracked files included, ignored ones not."""
    index = run.archive / '.snapshot-index'
    git(run.repo, 'add', '-A', '.', index=index)
    tree = git(run.repo, 'write-tree', index=index)
    index.unlink(missing_ok=True)
    return tree


HARNESS_IDENTITY = ('-c', 'user.name=heatctl-harness', '-c', 'user.email=harness@heatctl.invalid', '-c', 'commit.gpgsign=false')


def commit_session(run: Run, name: str) -> None:
    """Commit what a build or fix session left in the working tree, if anything, as the harness.

    A build may leave its last changes uncommitted; then the repository's history lacks the code of a
    round, and a clone of it is not the code that was graded. The build's own commits stay as they are.
    Ignored files stay out, and the repository's hooks do not run."""
    git(run.repo, 'add', '-A', '.')
    if git(run.repo, 'diff', '--cached', '--name-only'):
        git(run.repo, *HARNESS_IDENTITY, 'commit', '-q', '--no-verify', '-m', f'{name}: the working tree as the session left it')


def undo(run: Run, head: str, before: str, after: str) -> None:
    """Put the repository back as it was before a review that changed it."""
    git(run.repo, 'reset', '-q', head)
    for added in git(run.repo, 'diff', '--name-only', '--diff-filter=A', before, after).splitlines():
        (run.repo / added).unlink(missing_ok=True)
    git(run.repo, 'checkout', '-q', before, '--', '.')
    git(run.repo, 'reset', '-q')


async def review(run: Run, session: Session, sandboxes: Sandboxes, n: int, prompt: str, name: str | None = None,
                 clear: bool = True) -> None:
    """One review session. The repository is read-only to the reviewer; should it change anyway, that
    is recorded, the change kept as a patch, and undone."""
    name = name or f'review-{n}'
    head, before = git(run.repo, 'rev-parse', 'HEAD'), snapshot(run)
    if clear:
        await sandboxes.clear_review(run.review_sandbox)
    await session(name, prompt, run.review_sandbox, limit=REVIEW_SECONDS)
    result = await sandboxes.read_review(run.review_sandbox)
    if result is not None:
        (run.archive / f'{name}.json').write_text(result)
    kept = ledger.load(run.review_dir / ledger.FILE)
    if kept is not None:
        (run.archive / f'{name}.ledger.json').write_text(json.dumps(kept, indent=1))
    after = snapshot(run)
    if git(run.repo, 'rev-parse', 'HEAD') != head or after != before:
        with (run.archive / 'review-changed-repo.txt').open('a') as changed:
            changed.write(f'{name}\n')
        patch = git(run.repo, 'log', '--format=commit %h %s', f'{head}..HEAD') + '\n' + git(run.repo, 'diff', before, after)
        (run.archive / f'{name}-changes.patch').write_text(patch)
        undo(run, head, before, after)


async def rerun(run: Run, sandboxes: Sandboxes, kept: dict, n: int | str, only: set[str] | None = None) -> dict:
    """Run the ledger's build and tests (or `only` those clauses') in the review sandbox, and keep the record
    where the review and the archive see it, as `rerun-<n>.json`."""
    budget = min(ledger.RERUN_SECONDS, max(0.0, run.deadline - time.time()))

    async def command(cmd: str, timeout: float) -> tuple[int | None, str, float]:
        assert sandboxes.run_command is not None
        return await sandboxes.run_command(run.review_sandbox, cmd, timeout)

    record = await ledger.rerun(kept, command, budget, only) if sandboxes.run_command else {'build': None, 'tests': {}}
    text = json.dumps(record, indent=1)
    run.review_dir.mkdir(parents=True, exist_ok=True)
    (run.review_dir / f'rerun-{n}.json').write_text(text)
    (run.archive / f'rerun-{n}.json').write_text(text)
    return record


def again_prompt(run: Run, n: int, later: ledger.Later, unreviewed: list[str]) -> str:
    """A later review: the opening that starts it from the ledger, then the first review's prompt after its opening."""
    opening = run.prompt('review-again-prompt.txt', n=str(n), touched=', '.join(later.touched) or 'none',
                         challenges=', '.join(later.challenges) or 'none', unreviewed=', '.join(unreviewed) or 'none')
    rest = run.prompt('review-prompt.txt').split('\n\n', 1)[1]
    return opening + '\n\n' + rest


def open_entries(kept: dict | None) -> str:
    """The ledger's open clauses, as the fix session is given them: what the review ran and saw."""
    if not kept:
        return ''
    entries = {c: e for c, e in kept['clauses'].items() if c in ledger.open_clauses(kept)}
    return json.dumps(entries, indent=1) if entries else ''


def spec_ids(run: Run) -> set[str]:
    spec = run.repo / 'SPEC.md'
    return reviews.spec_clauses(spec.read_text()) if spec.exists() else set()


async def rounds(run: Run, session: Session, sandboxes: Sandboxes) -> str:
    """Review, and fix what is broken or not tested, until nothing is and every clause has been reviewed. Returns
    why it stopped. A review that leaves clauses unreviewed (its session limit came first) and nothing to fix is
    followed by another review, with no fix between."""
    n, challenged, reviewed_at = 0, [], ''
    while True:
        n += 1
        if n == 1:
            prompt = run.prompt('review-prompt.txt')
        else:
            kept = ledger.load(run.review_dir / ledger.FILE) or {'clauses': {}}
            record = await rerun(run, sandboxes, kept, n)
            changed = git(run.repo, 'diff', '--name-only', reviewed_at, 'HEAD').splitlines() if reviewed_at else []
            later = ledger.later(kept, record, changed, challenged, seed=f'{run.run_id}-{n}')
            challenged += later.challenges
            unreviewed = ledger.missing(kept, spec_ids(run))
            (run.archive / f'later-{n}.json').write_text(json.dumps({**later.__dict__, 'unreviewed': unreviewed}, indent=1))
            prompt = again_prompt(run, n, later, unreviewed)
        reviewed_at = git(run.repo, 'rev-parse', 'HEAD')
        before = ledger.load(run.review_dir / ledger.FILE) if n > 1 else None
        await review(run, session, sandboxes, n, prompt)
        if not run.timed_out.exists() and (stop := await check_ledger(run, session, sandboxes, n, before)):
            return stop
        result = run.archive / f'review-{n}.json'
        if run.timed_out.exists():
            return 'time is up'
        issues = reviews.open_count(result)
        if issues < 0:
            return f'review {n} wrote no readable result'
        kept = ledger.load(run.review_dir / ledger.FILE)
        to_fix = issues > 0 or bool(kept and ledger.open_clauses(kept))
        unreviewed = ledger.missing(kept, spec_ids(run))
        if not to_fix and not unreviewed:
            return 'nothing broken or not tested'
        if n > FIX_ROUNDS:
            return f'{FIX_ROUNDS} fix rounds done'
        if not to_fix:
            continue  # nothing to fix, but clauses not reviewed yet: the next review takes them up
        prompt = run.prompt('fix-prompt.txt') + '\n\n' + result.read_text().rstrip('\n')
        if (entries := open_entries(kept)):
            prompt += '\n\nThe reviewer\'s record of these, from its ledger (its tests are in its own sandbox, not yours):\n\n' + entries
        await session(f'fix-{n}', prompt, run.build_sandbox)


async def check_ledger(run: Run, session: Session, sandboxes: Sandboxes, n: int, before: dict | None) -> str | None:
    """Run the tests review n added or changed (all of them after the first review) on the code it reviewed. What
    does not reproduce what the ledger records goes back to a short session, which fixes the test or the status,
    and is run again; after `CHECKS` sessions that leave it so, the run stops. Returns why it stopped, or None."""
    for k in range(CHECKS + 1):
        if run.timed_out.exists():
            return None
        kept = ledger.load(run.review_dir / ledger.FILE)
        if kept is None:
            wrong, record_name = ['the ledger: there is no readable ' + str(run.review_dir / ledger.FILE)], ''
        else:
            record_name = f'check-{n}-{k + 1}'
            record = await rerun(run, sandboxes, kept, record_name, ledger.changed(before, kept))
            wrong = ledger.mismatches(record) + (['the build command'] if ledger.build_failed(record) else [])
        if not wrong:
            return None
        shared = sorted(ledger.sharing(kept, wrong)) if kept else []
        if k == CHECKS:
            (run.archive / f'check-{n}-failed.txt').write_text('\n'.join(wrong) + '\n')
            return f"review {n}'s tests do not reproduce after {CHECKS} checks"
        if k == 0 and (run.archive / f'review-{n}.json').exists():
            (run.archive / f'review-{n}.before-check.json').write_text((run.archive / f'review-{n}.json').read_text())
        name = f'review-{n}-check-{k + 1}'
        record_file = str(run.review_dir / f'rerun-{record_name}.json') if record_name else 'none: there is no ledger to run'
        await review(run, session, sandboxes, n, run.prompt('ledger-check-prompt.txt', mismatches=', '.join(wrong), record=record_file,
                                                            shared=', '.join(shared) or 'none'),
                     name=name, clear=False)
        checked = run.archive / f'{name}.json'
        if checked.exists():
            (run.archive / f'review-{n}.json').write_text(checked.read_text())
    return None


def live_session(run: Run, run_id: str, deadline: float) -> Session:
    """Sessions that call the model and work in the real sandboxes."""

    async def session(name: str, prompt: str, sandbox: str, limit: float | None = None) -> None:
        if run.timed_out.exists():
            return
        own = min(deadline, time.time() + limit) if limit else deadline
        with (run.archive / 'sessions.txt').open('a') as names:
            names.write(name + '\n')
        record = await run_session(
            archive=run.archive,
            run_id=run_id,
            name=name,
            prompt=prompt,
            backend=SbxBackend(sandbox, working_dir=str(run.repo)),
            deadline=own,
        )
        shutil.rmtree(run.repo / TOOL_STATE, ignore_errors=True)
        if sandbox == run.build_sandbox:  # build and fix sessions; a review leaves the repository as it found it
            commit_session(run, name)
        if record['status'] == 'timeout' and own < deadline and time.time() < deadline:
            (run.archive / f'{name}.capped').write_text(f'stopped at its own limit, {limit:.0f} s; the run goes on\n')
        elif record['status'] == 'timeout':
            run.timed_out.write_text('timeout\n')

    return session


def live_sandboxes(run: Run) -> Sandboxes:
    def backend(sandbox: str) -> SbxBackend:
        return SbxBackend(sandbox, working_dir='/')

    async def read_review(sandbox: str) -> str | None:
        done = await backend(sandbox).run(['cat', REVIEW_FILE])
        return done.stdout if done.exit_code == 0 else None

    async def clear_review(sandbox: str) -> None:
        await backend(sandbox).run(['rm', '-f', REVIEW_FILE])

    async def run_command(sandbox: str, command: str, timeout: float) -> tuple[int | None, str, float]:
        start = time.monotonic()
        try:
            done = await SbxBackend(sandbox, working_dir=str(run.repo)).run(['sh', '-c', command], timeout=max(timeout, 1.0))
        except Exception as error:  # a timeout, or a command the sandbox could not run
            return None, f'{type(error).__name__}: {error}', time.monotonic() - start
        return done.exit_code, done.stdout + done.stderr, time.monotonic() - start

    return Sandboxes(read_review=read_review, clear_review=clear_review, run_command=run_command)


def main() -> None:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('stage', choices=['build', 'rounds'])
    parser.add_argument('--archive', type=Path, required=True)
    parser.add_argument('--repo', type=Path, required=True)
    parser.add_argument('--run', required=True)
    parser.add_argument('--build-sandbox', required=True)
    parser.add_argument('--review-sandbox', required=True)
    parser.add_argument('--deadline', type=float, required=True, help='time.time() value after which no session runs')
    args = parser.parse_args()

    load_env()
    here = Path(__file__).resolve().parent
    run = Run(args.archive, args.repo, here, args.build_sandbox, args.review_sandbox, args.run, args.deadline)
    session = live_session(run, args.run, args.deadline)

    async def go() -> int:
        if args.stage == 'rounds':
            stop = await rounds(run, session, live_sandboxes(run))
            (run.archive / 'stop.txt').write_text(stop + '\n')
            return 0
        await session('build', run.prompt('prompt.txt'), run.build_sandbox)
        status = json.loads((run.archive / 'build.session.json').read_text())['status']
        return EXIT_CODES.get(status, 1)

    sys.exit(anyio.run(go))


if __name__ == '__main__':
    main()
