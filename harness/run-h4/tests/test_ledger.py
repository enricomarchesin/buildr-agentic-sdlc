"""The ledger's reading, its re-run and its picks."""

from __future__ import annotations

import pytest

import ledger

KEPT = {'build': 'make', 'clauses': {
    'L3': {'status': 'confirmed', 'shown_by': 'test', 'test': 't-l3', 'files': ['./log.go']},
    'F1.AC2': {'status': 'broken', 'shown_by': 'test', 'test': 't-f1', 'files': ['config.go']},
    'B8': {'status': 'not tested', 'shown_by': 'test', 'test': 't-b8'},
    'C4': {'status': 'Confirmed', 'shown_by': 'reading', 'files': ['control.go']}}}


def test_open_and_confirmed():
    assert ledger.open_clauses(KEPT) == {'F1.AC2', 'B8'}
    assert ledger.confirmed(KEPT) == {'L3', 'C4'}


@pytest.mark.parametrize('status, code, ok', [('confirmed', 0, True), ('confirmed', 1, False), ('broken', 2, True),
                                              ('broken', 0, False), ('not tested', 1, True), ('confirmed', None, False)])
def test_a_test_matches_the_status_it_was_recorded_with(status, code, ok):
    assert ledger.matches({'status': status}, code) is ok


async def run_all(exits, seconds=1.0):
    calls = []

    async def run(cmd, timeout):
        calls.append((cmd, timeout))
        return exits.get(cmd, 0), 'x' * 5000, seconds

    return calls, run


async def test_the_rerun_builds_first_and_records_each_test():
    calls, run = await run_all({'t-l3': 1})
    record = await ledger.rerun(KEPT, run)
    assert [c for c, _ in calls] == ['make', 't-b8', 't-f1', 't-l3']
    assert ledger.mismatches(record) == ['F1.AC2', 'L3'], 'F1.AC2 is recorded broken but its test passes; L3 the reverse'
    assert record['tests']['L3']['matches'] is False and len(record['tests']['L3']['output']) == ledger.TAIL


async def test_a_failed_build_stops_the_rerun():
    calls, run = await run_all({'make': 2})
    record = await ledger.rerun(KEPT, run)
    assert ledger.build_failed(record) and record['tests'] == {}


async def test_tests_past_the_budget_are_not_rerun():
    calls, run = await run_all({}, seconds=200.0)
    record = await ledger.rerun(KEPT, run, budget=300.0)
    assert record['tests']['L3'].get('not_rerun') is True
    assert 'L3' in ledger.mismatches(record), 'a test not re-run goes to the review'


def test_changed_is_what_a_review_added_or_changed():
    after = {'clauses': {**KEPT['clauses'], 'L3': {**KEPT['clauses']['L3'], 'test': 't-l3 L3'},
                         'X1': {'status': 'confirmed', 'test': 't-x1'}}}
    assert ledger.changed(KEPT, after) == {'L3', 'X1'}
    assert ledger.changed(None, KEPT) == set(KEPT['clauses'])


async def test_only_runs_the_named_clauses_tests():
    calls, run = await run_all({})
    record = await ledger.rerun(KEPT, run, only={'L3'})
    assert [c for c, _ in calls] == ['make', 't-l3'] and set(record['tests']) == {'L3'}


def test_touched_matches_paths_however_written():
    assert ledger.touched(KEPT, ['log.go', 'other.go']) == ['L3']
    assert ledger.touched(KEPT, []) == []


def test_challenges_are_confirmed_new_and_repeatable():
    first = ledger.pick_challenges(KEPT, [], 'run-2')
    assert first == ledger.pick_challenges(KEPT, [], 'run-2') and set(first) <= {'L3', 'C4'}
    assert ledger.pick_challenges(KEPT, ['L3', 'C4'], 'run-3') == []


def test_an_unreadable_ledger_is_none(tmp_path):
    (tmp_path / 'l.json').write_text('{"clauses": []}')
    assert ledger.load(tmp_path / 'l.json') is None and ledger.load(tmp_path / 'missing.json') is None


def test_sharing_finds_the_clauses_on_the_same_command():
    kept = {'clauses': {'A': {'test': 'x'}, 'B': {'test': 'x'}, 'C': {'test': 'y'}, 'D': {}}}
    assert ledger.sharing(kept, ['A']) == {'B'} and ledger.sharing(kept, ['C']) == set()


def test_missing_is_what_the_spec_has_and_the_ledger_does_not():
    assert ledger.missing({'clauses': {'C1': {}}}, {'C1', 'C2', 'B1'}) == ['B1', 'C2']
    assert ledger.missing(None, {'C1'}) == ['C1']
