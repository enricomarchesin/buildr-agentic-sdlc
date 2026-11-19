"""The review ledger: what a review found, per clause, and how to show it again.

The first review writes `ledger.json` in its working directory, which the harness keeps for the whole run
(`review-prompt.txt`):

    {"build": "go build -o /review/bin/heatctl .",
     "clauses": {"L3": {"status": "confirmed", "shown_by": "test", "test": "python3 /review/tests/l.py L3",
                        "saw": "...", "files": ["main.go"]}}}

`status` is `confirmed`, `broken` or `not tested`; `shown_by` is `test` or `reading`; `test` is one command,
of this clause alone, that runs as written from any directory, starts what it needs, ends within
`TEST_SECONDS`, and exits 0 if the requirement holds; `white_box` is true for a test that runs inside the
program's own code. After every review the harness runs the tests that review added or changed on the code
it reviewed, and sends back what does not reproduce (`loop.check_ledger`). Every later review starts from the
ledger: the harness re-runs all its tests on the changed code first, lists the clauses whose files the fix
changed, and picks the confirmed clauses the review challenges.
"""

from __future__ import annotations

import json
import random
from collections.abc import Awaitable, Callable, Iterable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

FILE = 'ledger.json'
TEST_SECONDS = 300
"""Each test's limit. The reviews of H2 and H3 set their own commands a median of 120 s and over 300 s in
under 1 % of them."""
RERUN_SECONDS = 1800
"""The whole re-run's limit; a test it does not reach is not re-run, and the review decides."""
CHALLENGES = 5
"""Confirmed clauses a later review challenges, picked at random among those not challenged before."""
OPEN = ('broken', 'not tested')
TAIL = 2000
"""Characters of a test's output kept in the re-run's record."""

Run = Callable[[str, float], Awaitable[tuple[int | None, str, float]]]
"""command, timeout -> exit status (None if it did not finish), output, seconds"""


def load(path: Path) -> dict[str, Any] | None:
    try:
        ledger = json.loads(path.read_text())
        if not isinstance(ledger.get('clauses'), dict):
            return None
        return ledger
    except (OSError, ValueError, AttributeError):
        return None


def status(entry: dict[str, Any]) -> str:
    return str(entry.get('status', '')).strip().lower()


def open_clauses(ledger: dict[str, Any]) -> set[str]:
    return {c for c, e in ledger['clauses'].items() if status(e) in OPEN}


def confirmed(ledger: dict[str, Any]) -> set[str]:
    return {c for c, e in ledger['clauses'].items() if status(e) == 'confirmed'}


def tests(ledger: dict[str, Any]) -> dict[str, str]:
    """clause -> its test command, for the clauses shown by a test that recorded one."""
    return {c: str(e['test']).strip() for c, e in ledger['clauses'].items()
            if isinstance(e, dict) and e.get('test') and str(e['test']).strip()}


def expected(entry: dict[str, Any]) -> int | None:
    """The exit status the ledger's own status implies: 0 confirmed, non-zero broken, none for not tested."""
    s = status(entry)
    return 0 if s == 'confirmed' else 1 if s == 'broken' else None


def matches(entry: dict[str, Any], exit_status: int | None) -> bool:
    want = expected(entry)
    if want is None:
        return True
    if exit_status is None:
        return False
    return (exit_status == 0) == (want == 0)


def sharing(ledger: dict[str, Any], clauses: Iterable[str]) -> set[str]:
    """The clauses whose test command is the same as one of these clauses', the clauses themselves excluded: one
    command that answers for several clauses fails for all of them, so they are fixed together."""
    clauses = set(clauses)
    commands = {cmd for c, cmd in tests(ledger).items() if c in clauses}
    return {c for c, cmd in tests(ledger).items() if cmd in commands} - clauses


def missing(ledger: dict[str, Any] | None, spec_ids: Iterable[str]) -> list[str]:
    """The spec's clauses and criteria the ledger has no entry for: not reviewed yet."""
    have = set(ledger['clauses']) if ledger else set()
    return sorted(set(spec_ids) - have)


def changed(before: dict[str, Any] | None, after: dict[str, Any]) -> set[str]:
    """The clauses whose test or status a review added or changed; every clause when there was no ledger before."""
    if before is None:
        return set(after['clauses'])
    old = before['clauses']
    return {c for c, e in after['clauses'].items()
            if not isinstance(old.get(c), dict) or (old[c].get('test'), status(old[c])) != (e.get('test'), status(e))}


async def rerun(ledger: dict[str, Any], run: Run, budget: float = RERUN_SECONDS,
                only: set[str] | None = None) -> dict[str, Any]:
    """Build, then run every test once, one at a time, within the budget; with `only`, those clauses' tests.
    Returns the record of it."""
    record: dict[str, Any] = {'build': None, 'tests': {}}
    spent = 0.0
    build = str(ledger.get('build') or '').strip()
    if build:
        code, out, secs = await run(build, TEST_SECONDS)
        spent += secs
        record['build'] = {'command': build, 'exit': code, 'seconds': round(secs, 1), 'output': out[-TAIL:]}
        if code != 0:
            return record
    for clause, command in sorted(tests(ledger).items()):
        if only is not None and clause not in only:
            continue
        if spent >= budget:
            record['tests'][clause] = {'command': command, 'exit': None, 'not_rerun': True}
            continue
        code, out, secs = await run(command, min(TEST_SECONDS, budget - spent))
        spent += secs
        entry = ledger['clauses'][clause]
        record['tests'][clause] = {'command': command, 'exit': code, 'seconds': round(secs, 1),
                                   'ledger_status': status(entry), 'matches': matches(entry, code),
                                   'white_box': bool(entry.get('white_box')), 'output': out[-TAIL:]}
    record['seconds'] = round(spent, 1)
    return record


def mismatches(record: dict[str, Any]) -> list[str]:
    """Clauses whose test did not give what the ledger records, or did not run."""
    return sorted(c for c, t in record['tests'].items() if not t.get('matches'))


def build_failed(record: dict[str, Any]) -> bool:
    return bool(record.get('build')) and record['build'].get('exit') != 0


def touched(ledger: dict[str, Any], changed: Iterable[str]) -> list[str]:
    """Clauses whose evidence rests on a file the fix changed."""
    changed = {c.strip().lstrip('./') for c in changed if c.strip()}
    hits = set()
    for clause, entry in ledger['clauses'].items():
        files = entry.get('files') or [] if isinstance(entry, dict) else []
        if any(str(f).strip().lstrip('./') in changed for f in files):
            hits.add(clause)
    return sorted(hits)


def pick_challenges(ledger: dict[str, Any], already: Iterable[str], seed: str, k: int = CHALLENGES) -> list[str]:
    """k confirmed clauses not challenged before, at random; the seed makes the pick repeatable."""
    pool = sorted(confirmed(ledger) - set(already))
    return sorted(random.Random(seed).sample(pool, min(k, len(pool))))


@dataclass(frozen=True)
class Later:
    """What a later review is told, besides the ledger and the re-run."""

    touched: list[str]
    challenges: list[str]
    failing: list[str]


def later(ledger: dict[str, Any], record: dict[str, Any], changed: Iterable[str], already: Iterable[str], seed: str) -> Later:
    return Later(touched=touched(ledger, changed), challenges=pick_challenges(ledger, already, seed),
                 failing=mismatches(record))
