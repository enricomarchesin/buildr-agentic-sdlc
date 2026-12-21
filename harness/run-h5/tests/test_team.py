"""The team's run, with everything real but the models and the sandboxes: the plan as a result, the areas in their
order, a change asked of the lead, the merges with git, the checks, and the lead's stitching. A stand-in model follows a
script; the tools and the commands run in directories of the test."""

from __future__ import annotations

import asyncio
import json
import time
from collections.abc import AsyncIterator

from pydantic_ai.messages import ModelMessage, ModelResponse, ToolCallPart, UserPromptPart
from pydantic_ai.models.function import AgentInfo, DeltaToolCall, FunctionModel
from pydantic_ai.workspaces import LocalWorkspaceBackend

import base
import team
import turn

PLAN = {'plan': '# The plan\n\none gives `one.txt`, two reads it.\n',
        'areas': [{'id': 'one', 'title': 'One', 'build': 'one.txt'}, {'id': 'two', 'title': 'Two', 'build': 'two.txt', 'needs': ['one']}],
        'check': ['grep -q right one.txt', 'test ! -f two.txt || grep -q one two.txt']}
SCRIPT = {
    'lead': [('plan', PLAN), ('decision', {'approved': True, 'reply': 'yes', 'amendment': 'one.txt says right'}),
             ('shell', {'command': 'cat one.txt two.txt > whole.txt'}), ('stitched', {'summary': 'wired'})],
    'one': [('propose_change', {'change': 'one.txt says right', 'why': 'the plan does not say'}), ('done', {'summary': 'too early'}),
            ('shell', {'command': 'echo right > one.txt'}), ('done', {'summary': 'one'})],
    'two': [('shell', {'command': 'cat one.txt > two.txt; echo one >> two.txt'}), ('done', {'summary': 'two'})],
}


class Local(team.Team):
    def _backend(self, sandbox, directory):
        return LocalWorkspaceBackend(directory)


def test_a_run_with_scripted_models(tmp_path, monkeypatch):
    asked: list[str] = []

    async def scripted(messages: list[ModelMessage], info: AgentInfo) -> AsyncIterator[dict[int, DeltaToolCall]]:
        first = next(part.content for part in messages[0].parts if isinstance(part, UserPromptPart))
        who = 'lead' if first.startswith('You are the lead') else json.loads(first[first.index('Your area\n\n') + 11:first.index('\n\nRules')])['id']
        made = sum(isinstance(part, ToolCallPart) for message in messages if isinstance(message, ModelResponse) for part in message.parts)
        asked.append(f'{who}: {SCRIPT[who][made][0]}, tools {sorted(tool.name for tool in info.function_tools)[:1]}')
        name, arguments = SCRIPT[who][made]
        yield {0: DeltaToolCall(name=name, json_args=json.dumps(arguments))}

    monkeypatch.setattr(turn, 'build_model', lambda *, run, session, model: FunctionModel(stream_function=scripted))
    monkeypatch.setattr(turn, 'settings_for', lambda model: None)
    repo = tmp_path / 'repo'
    repo.mkdir()
    (repo / 'SPEC.md').write_text('the spec\n')
    base.sh('git', 'init', '-q', cwd=repo)
    base.commit(repo, 'spec')
    crew = Local(run='r', archive=tmp_path, spec='the spec', planner='stand-in', worker='stand-in', sandboxes=None, say=lambda text, flush: None)

    async def all_of_it() -> bool:
        soon = time.time() + 60
        assert await crew.make_plan(soon)
        await crew.build_areas(soon)
        return await crew.stitch(soon)

    assert asyncio.run(all_of_it())
    record = crew.record
    assert asked[0] == 'lead: plan, tools []', 'the lead plans with no tools'
    assert {area: state['state'] for area, state in record['areas'].items()} == {'one': 'merged', 'two': 'merged'}
    assert record['areas']['one']['asked'] == 1 and record['areas']['one']['hand_ins'] == 2, 'one asked, was sent back once, then merged'
    assert record['areas']['two']['started'] >= record['areas']['one']['ended'], 'two waited for one'
    assert record['changes'][0]['approved'] and 'one.txt says right' in (repo / 'PLAN.md').read_text()
    assert (repo / 'whole.txt').read_text() == 'right\nright\none\n', "the lead's wiring is in the repository"
    log = base.sh('git', 'log', '--format=%s', cwd=repo)
    assert 'the whole: wired and tested' in log and 'one: One' in log and 'plan: amended for one' in log

    again = tmp_path / 'again'
    (again / 'repo').mkdir(parents=True)
    base.sh('git', 'init', '-q', cwd=again / 'repo')
    second = Local(run='r2', archive=again, spec='the spec', planner='stand-in', worker='stand-in', sandboxes=None, say=lambda text, flush: None)
    second.take_plan(tmp_path)
    assert [area.id for area in second.plan.areas] == ['one', 'two'] and second.check == PLAN['check'], 'the plan of the first run, taken for a second'
    assert (again / 'repo' / 'PLAN.md').read_text() == PLAN['plan'] and second.history, "with the lead's conversation to go on from"


def test_a_plan_that_cannot_run_is_told_why():
    def plan(areas):
        return team.Plan(plan='p', areas=areas, check=['true'])

    assert plan([{'id': 'a', 'title': 'A', 'build': 'a'}]).faults() is None
    assert 'not an area' in plan([{'id': 'a', 'title': 'A', 'build': 'a', 'needs': ['b']}]).faults()
    assert 'circle' in plan([{'id': 'a', 'title': 'A', 'build': 'a', 'needs': ['b']}, {'id': 'b', 'title': 'B', 'build': 'b', 'needs': ['a']}]).faults()
    assert 'same id' in plan([{'id': 'a', 'title': 'A', 'build': 'a'}, {'id': 'a', 'title': 'A', 'build': 'a'}]).faults()


HARD = {'plan': '# The plan\n\nfour areas, each a file of its own.\n',
        'areas': [{'id': name, 'title': name.title(), 'build': f'{name}.txt'} for name in ('one', 'two', 'three', 'four')],
        'check': ['test -f one.txt', 'test ! -f four.txt || grep -q fixed four.txt']}
MERGE = 'git merge merged-so-far; git checkout --ours shared.txt && git add shared.txt && git commit -q --no-edit'
HARD_SCRIPT = {
    'lead': [('plan', HARD), ('decision', {'approved': True, 'reply': 'yes', 'amendment': 'shared.txt belongs to one'}),
             ('shell', {'command': 'cp ../unmerged/four/four.txt four.txt && echo fixed >> four.txt'}), ('stitched', {'summary': 'four mended'})],
    'one': [('shell', {'command': 'echo one > shared.txt; echo 1 > one.txt'}), ('propose_change', {'change': 'shared.txt is mine', 'why': 'nobody has it'}),
            ('done', {'summary': 'one'})],
    'two': [('shell', {'command': 'sleep 1.5; echo two > two.txt'}), ('done', {'summary': 'two'}), ('done', {'summary': 'two, having read the amendment'})],
    'three': [('shell', {'command': 'sleep 3; echo three > shared.txt; echo 3 > three.txt'}), ('done', {'summary': 'three'}),
              ('done', {'summary': 'three again'}), ('shell', {'command': MERGE}), ('done', {'summary': 'three, merged'})],
    'four': [('shell', {'command': 'sleep 0.5; echo broken > four.txt'})] + [('done', {'summary': 'four'})] * 4,
}


def test_an_amendment_told_to_the_others_a_conflict_and_an_area_that_never_passes(tmp_path, monkeypatch):
    """The three paths no real run has taken: an agent hears at its hand-in of a change the lead approved for
    another; two agents write the same file and the second is given the first's work to merge; and an area is sent
    back until its rounds are used up, kept beside the repository, and finished by the lead."""
    told: dict[str, list[str]] = {}

    async def scripted(messages: list[ModelMessage], info: AgentInfo) -> AsyncIterator[dict[int, DeltaToolCall]]:
        first = next(part.content for part in messages[0].parts if isinstance(part, UserPromptPart))
        who = 'lead' if first.startswith('You are the lead') else json.loads(first[first.index('Your area\n\n') + 11:first.index('\n\nRules')])['id']
        told[who] = [str(part.content) for message in messages for part in message.parts if part.part_kind in ('retry-prompt', 'tool-return')]
        made = sum(isinstance(part, ToolCallPart) for message in messages if isinstance(message, ModelResponse) for part in message.parts)
        name, arguments = HARD_SCRIPT[who][made]
        yield {0: DeltaToolCall(name=name, json_args=json.dumps(arguments))}

    monkeypatch.setattr(turn, 'build_model', lambda *, run, session, model: FunctionModel(stream_function=scripted))
    monkeypatch.setattr(turn, 'settings_for', lambda model: None)
    repo = tmp_path / 'repo'
    repo.mkdir()
    (repo / 'SPEC.md').write_text('the spec\n')
    base.sh('git', 'init', '-q', cwd=repo)
    base.commit(repo, 'spec')
    crew = Local(run='r', archive=tmp_path, spec='the spec', planner='stand-in', worker='stand-in', sandboxes=None, say=lambda text, flush: None)

    async def all_of_it() -> bool:
        soon = time.time() + 60
        assert await crew.make_plan(soon)
        await crew.build_areas(soon)
        return await crew.stitch(soon)

    assert asyncio.run(all_of_it())
    areas = crew.record['areas']
    assert {area: state['state'] for area, state in areas.items()} == {'one': 'merged', 'two': 'merged', 'three': 'merged', 'four': 'not merged'}
    assert any('The lead amended PLAN.md' in text and 'shared.txt belongs to one' in text for text in told['two']), 'two heard of the amendment at its hand-in'
    assert not any('The lead amended PLAN.md' in text for text in told['one']), 'one, who asked, is not told again'
    conflicts = [json.loads(path.read_text()) for path in sorted((tmp_path / 'checks').glob('*-three.json'))]
    assert conflicts[0]['conflicts'] == ['shared.txt'] and conflicts[-1]['ok'], 'three conflicted on the file one had handed in, merged it, and was taken'
    assert any('git merge merged-so-far' in text for text in told['three'])
    assert (repo / 'shared.txt').read_text() == 'three\n', "three kept its own side, as its script chose"
    assert areas['four']['hand_ins'] == 3 and areas['four']['session']['status'] == 'closed', 'four was sent back twice and closed at the third'
    assert (tmp_path / 'lead-work' / 'unmerged' / 'four' / 'four.txt').read_text() == 'broken\n', "four's work is beside the lead's repository"
    assert (repo / 'four.txt').read_text() == 'broken\nfixed\n', 'and the lead finished it'


def test_a_run_whose_stitching_was_lost_is_taken_over_from_its_areas(tmp_path, monkeypatch):
    """The areas of a run have ended and its stitching died of something that was not the lead's. A second run takes
    the plan, the merged areas and the lead's conversation as it stood, and does the stitching alone."""
    async def scripted(messages: list[ModelMessage], info: AgentInfo) -> AsyncIterator[dict[int, DeltaToolCall]]:
        first = next(part.content for part in messages[0].parts if isinstance(part, UserPromptPart))
        who = 'lead' if first.startswith('You are the lead') else json.loads(first[first.index('Your area\n\n') + 11:first.index('\n\nRules')])['id']
        made = sum(isinstance(part, ToolCallPart) for message in messages if isinstance(message, ModelResponse) for part in message.parts)
        name, arguments = SCRIPT[who][made]
        yield {0: DeltaToolCall(name=name, json_args=json.dumps(arguments))}

    monkeypatch.setattr(turn, 'build_model', lambda *, run, session, model: FunctionModel(stream_function=scripted))
    monkeypatch.setattr(turn, 'settings_for', lambda model: None)
    first = tmp_path / 'first'
    (first / 'repo').mkdir(parents=True)
    (first / 'repo' / 'SPEC.md').write_text('the spec\n')
    base.sh('git', 'init', '-q', cwd=first / 'repo')
    base.commit(first / 'repo', 'spec')
    lost = Local(run='r1', archive=first, spec='the spec', planner='stand-in', worker='stand-in', sandboxes=None, say=lambda text, flush: None)

    async def to_the_areas() -> None:
        assert await lost.make_plan(time.time() + 60)
        await lost.build_areas(time.time() + 60)

    asyncio.run(to_the_areas())
    lost.record |= {'seconds_planning': 1.0, 'seconds_areas': 2.0}
    lost.save()
    (first / 'repo' / 'half.txt').write_text('half a stitching\n')  # what a lead that was cut off left behind
    base.commit(first / 'repo', 'the whole: as the lead left it')

    second = tmp_path / 'second'
    (second / 'repo').mkdir(parents=True)
    again = Local(run='r2', archive=second, spec='the spec', planner='stand-in', worker='stand-in', sandboxes=None, say=lambda text, flush: None)
    again.take_over(first)
    assert not (second / 'repo' / 'half.txt').exists(), "the cut-off lead's work is left behind"
    assert (second / 'repo' / 'two.txt').exists() and again.check == PLAN['check']
    assert asyncio.run(again.stitch(time.time() + 60))
    assert (second / 'repo' / 'whole.txt').read_text() == 'right\nright\none\n', 'the lead went on from its plan and its one decision'
    assert again.record['areas']['one']['state'] == 'merged' and again.record['stitching_again_for'] == str(first)
    assert (first / 'repo' / 'half.txt').exists(), 'the first run is as it was'


def test_what_a_nemochonk_lead_is_sent_reaches_the_server(monkeypatch, tmp_path):
    """The body of the request itself, read by a server of the test: min_p, the effort and the thinking budget together."""
    import threading
    from http.server import BaseHTTPRequestHandler, HTTPServer

    import models
    import pytest
    from pydantic_ai.exceptions import ModelHTTPError
    from session import step_store

    bodies = []

    class Server(BaseHTTPRequestHandler):
        def do_POST(self):
            bodies.append(json.loads(self.rfile.read(int(self.headers['Content-Length']))))
            self.send_response(400)
            self.send_header('Content-Length', '2')
            self.end_headers()
            self.wfile.write(b'{}')

        def log_message(self, *args):
            pass

    server = HTTPServer(('127.0.0.1', 0), Server)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    monkeypatch.setenv('HEATCTL_MODEL_URL', f'http://127.0.0.1:{server.server_port}')
    monkeypatch.setattr(models, 'read_key', lambda: 'test-key')

    async def accept(result):
        return None

    lead = turn.make_agent(run='r', name='lead', step_id='lead', store=step_store(tmp_path), model='s256/sushi/nemochonk-flash', results=[str],
                           accept=accept, thinking=40960, tools=False, effort='low')
    with pytest.raises(ModelHTTPError):
        asyncio.run(lead.run('go'))
    server.shutdown()
    assert (bodies[0]['min_p'], bodies[0]['reasoning_effort'], bodies[0]['thinking_token_budget']) == (0.005, 'low', 40960)
