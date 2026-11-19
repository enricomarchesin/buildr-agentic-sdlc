"""The build prompt and the network lists stay H0's, byte for byte, and prompts are built as H0 built them.
H4 changes the review and fix prompts on purpose; they are tested for what they ask, in test_loop.py."""

from __future__ import annotations

import subprocess
from pathlib import Path

import pytest

from loop import Run

HERE = Path(__file__).resolve().parent.parent
H0 = HERE.parent / 'run-h0'
SHARED = ('prompt.txt', 'allowlist.txt', 'denylist.txt')


@pytest.mark.skipif(not H0.is_dir(), reason='run-h0 is not here')
@pytest.mark.parametrize('name', SHARED)
def test_the_file_is_the_same_as_h0s(name):
    assert (HERE / name).read_bytes() == (H0 / name).read_bytes()


def run_in(tmp_path) -> Run:
    return Run(tmp_path, tmp_path, HERE, 'build-sb', 'review-sb')


@pytest.mark.parametrize('name', ['prompt.txt', 'review-prompt.txt'])
def test_a_prompt_is_what_cat_gave_h0_with_its_fields_filled_in(name, tmp_path):
    shell = subprocess.run(['sh', '-c', f'printf %s "$(cat {HERE / name})"'], capture_output=True, text=True).stdout
    run = run_in(tmp_path)
    from loop import REVIEW_SECONDS
    assert run.prompt(name) == shell.replace('{review_dir}', str(run.review_dir)).replace('{review_minutes}', str(REVIEW_SECONDS // 60))
    assert '{' + 'review_dir}' not in run.prompt(name)


def test_the_fix_prompt_is_what_h0_built_from_the_prompt_and_the_review(tmp_path):
    review = tmp_path / 'review-1.json'
    review.write_text('{"issues": []}\n')
    shell = subprocess.run(
        ['sh', '-c', f'printf %s "$(cat {HERE / "fix-prompt.txt"}; echo; cat {review})"'], capture_output=True, text=True
    ).stdout
    ours = run_in(tmp_path).prompt('fix-prompt.txt') + '\n\n' + review.read_text().rstrip('\n')
    assert ours == shell


def test_the_ledger_asks_for_commands_that_run_as_written_one_per_clause_and_flags_white_box(tmp_path):
    prompt = run_in(tmp_path).prompt('review-prompt.txt')
    assert 'run exactly as written, by sh,' in prompt.replace('\n', ' ')
    assert 'with the clause as an argument' in prompt.replace('\n', ' ')
    assert '"white_box": true' in prompt


@pytest.mark.parametrize('name, fields', [('ledger-check-prompt.txt', {'mismatches': 'L3', 'record': 'r.json', 'shared': 'none'}),
                                          ('review-again-prompt.txt', {'n': '2', 'touched': 'none', 'challenges': 'C4', 'unreviewed': 'none'}),
                                          ('review-prompt.txt', {})])
def test_every_field_of_a_prompt_is_filled(name, fields, tmp_path):
    import re
    assert not re.search(r'\{[a-z_]+\}', run_in(tmp_path).prompt(name, **fields))


def test_the_builds_own_tests_are_not_evidence_and_the_review_writes_as_it_goes(tmp_path):
    prompt = run_in(tmp_path).prompt('review-prompt.txt').replace('\n', ' ')
    assert "the repository's own tests are the builder's account of its work, not evidence" in prompt
    assert 'Write the ledger and the result as you go' in prompt and 'a clause with no entry is taken as not reviewed' in prompt
