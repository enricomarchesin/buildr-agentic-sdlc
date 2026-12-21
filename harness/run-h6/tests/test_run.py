"""The lead's three turns over its own plan, with a stand-in model and real git:
cd harness/run-h6 && uv run --frozen --project ../run-h4 pytest -q tests"""

from __future__ import annotations

import asyncio
import json
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))

import run  # noqa: E402 - puts H5 on the path and its turns in place
import base  # noqa: E402
import team  # noqa: E402
import turn  # noqa: E402

from pydantic_ai.messages import ModelResponse, ThinkingPart, ToolCallPart, UserPromptPart  # noqa: E402
from pydantic_ai.models.function import DeltaThinkingPart, DeltaToolCall, FunctionModel  # noqa: E402


def planned(tmp_path, monkeypatch, fails_at=None):
    """A lead that hands in `plan 0`, `plan 1`, … and what each request held: the last prompt and how much thinking."""
    seen = []

    async def scripted(messages, info):
        prompts = [part.content for message in messages for part in message.parts if isinstance(part, UserPromptPart)]
        thinking = sum(isinstance(part, ThinkingPart) for message in messages if isinstance(message, ModelResponse) for part in message.parts)
        seen.append((prompts[-1], thinking))
        if len(prompts) - 1 == fails_at:
            raise RuntimeError('the model is gone')
        yield {0: DeltaThinkingPart(content='hm')}
        plan = {'plan': f'plan {len(prompts) - 1}', 'areas': [{'id': 'one', 'title': 'One', 'build': 'one.txt'}], 'check': ['true']}
        yield {1: DeltaToolCall(name='plan', json_args=json.dumps(plan))}

    monkeypatch.setattr(turn, 'build_model', lambda *, run, session, model: FunctionModel(stream_function=scripted))
    monkeypatch.setattr(turn, 'settings_for', lambda model: None)

    def crew(where):
        (where / 'repo').mkdir(parents=True)
        base.sh('git', 'init', '-q', cwd=where / 'repo')
        return team.Team(run='r', archive=where, spec='the spec', planner='stand-in', worker='stand-in', sandboxes=None, say=lambda text, flush: None)

    lead = crew(tmp_path / 'a')
    assert asyncio.run(lead.make_plan(time.time() + 60))
    return lead, crew(tmp_path / 'b'), seen


def test_one_topic_a_turn_and_the_last_plan_counts(tmp_path, monkeypatch):
    lead, other, seen = planned(tmp_path, monkeypatch)
    assert list(run.TOPICS) == ['1-boundary', '2-time', '3-operator']
    assert len(seen) == 4 and seen[0][0] == team.PLAN.replace('{spec}', 'the spec'), "H5's own prompt first"
    for (prompt, thinking), topic in zip(seen[1:], run.TOPICS.values()):
        assert topic in prompt and sum(other_topic in prompt for other_topic in run.TOPICS.values()) == 1
        assert thinking == 0, 'no turn is sent the thinking of those before it'
    assert (lead.repo / 'PLAN.md').read_text() == 'plan 3\n' and lead.plan.plan == 'plan 3'
    assert [ended['status'] for ended in lead.record['turns']] == ['success'] * 3

    other.take_plan(lead.archive)
    given = [part for message in other.history for part in message.parts if isinstance(part, ToolCallPart)]
    assert other.plan.plan == 'plan 3' and len(given) == 4, 'a plan built again is the last one, with the whole conversation'


def test_a_turn_that_fails_leaves_the_plan_as_it_was(tmp_path, monkeypatch):
    lead, _, _ = planned(tmp_path, monkeypatch, fails_at=2)
    assert [ended['status'] for ended in lead.record['turns']] == ['success', 'error', 'error']
    assert lead.plan.plan == 'plan 1' and (lead.repo / 'PLAN.md').read_text() == 'plan 1\n'


def test_another_output_limit_for_the_lead_alone():
    settings_for = run.with_output(lambda model: {'max_tokens': 65536, 'openai_reasoning_effort': 'high'}, 'the lead', 131072)
    assert settings_for('the lead') == {'max_tokens': 131072, 'openai_reasoning_effort': 'high'}
    assert settings_for('a builder')['max_tokens'] == 65536


def test_the_lead_may_be_kept_from_its_own_earlier_thinking():
    from pydantic_ai.messages import ModelRequest, TextPart
    from pydantic_ai.models import ModelRequestParameters
    from pydantic_ai.models.openai import OpenAIChatModel
    from pydantic_ai.providers.openai import OpenAIProvider

    def model(*, run, session, model):
        return OpenAIChatModel(model, provider=OpenAIProvider(base_url='http://proxy.invalid/v1', api_key='k'))

    build = run.without_thinking_back(model, 'the lead')
    said = [ModelRequest(parts=[UserPromptPart(content='go')]),
            ModelResponse(parts=[ThinkingPart(content='long thoughts', id='reasoning_content', provider_name='openai'), TextPart(content='done')],
                          provider_name='openai')]

    def sent(model):
        return json.dumps(asyncio.run(model._map_messages(said, ModelRequestParameters())))

    assert 'long thoughts' in sent(build(run='r', session='s', model='a builder')), 'the others as H4 makes them'
    assert 'long thoughts' not in sent(build(run='r', session='s', model='the lead')) and 'done' in sent(build(run='r', session='s', model='the lead'))


def test_the_last_part_again_from_a_fresh_start_then_a_second_pass_on_it(tmp_path, monkeypatch):
    """The areas of a run have ended. A first pass starts a conversation of its own, not the lead's; a second pass
    keeps what the first left and is told what it said."""
    from pydantic_ai.workspaces import LocalWorkspaceBackend

    told = []

    async def scripted(messages, info):
        prompts = [part.content for message in messages for part in message.parts if isinstance(part, UserPromptPart)]
        made = sum(isinstance(part, ToolCallPart) for message in messages if isinstance(message, ModelResponse) for part in message.parts)
        if 'Your area\n\n' in prompts[0]:
            name, arguments = [('shell', {'command': 'echo right > one.txt'}), ('done', {'summary': 'one'})][made]
        elif prompts[0].startswith('You are putting together'):
            told.append(prompts[0])
            second = 'A first pass' in prompts[0]
            name, arguments = [('shell', {'command': f"echo pass > {'second' if second else 'first'}.txt"}),
                               ('stitched', {'summary': 'second pass' if second else 'first pass'})][made]
        else:
            name, arguments = 'plan', {'plan': 'the plan', 'areas': [{'id': 'one', 'title': 'One', 'build': 'one.txt'}], 'check': ['test -f one.txt']}
        yield {0: DeltaToolCall(name=name, json_args=json.dumps(arguments))}

    monkeypatch.setattr(turn, 'build_model', lambda *, run, session, model: FunctionModel(stream_function=scripted))
    monkeypatch.setattr(turn, 'settings_for', lambda model: None)
    monkeypatch.setattr(team, 'STITCH', team.STITCH)

    class Local(team.Team):
        def _backend(self, sandbox, directory):
            return LocalWorkspaceBackend(directory)

    def crew(where):
        (where / 'repo').mkdir(parents=True)
        return Local(run=where.name, archive=where, spec='the spec', planner='stand-in', worker='stand-in', sandboxes=None, say=lambda text, flush: None)

    first = crew(tmp_path / 'first')
    (first.repo / 'SPEC.md').write_text('the spec\n')
    base.sh('git', 'init', '-q', cwd=first.repo)
    base.commit(first.repo, 'spec')

    async def to_the_areas():
        assert await first.make_plan(time.time() + 60)
        await first.build_areas(time.time() + 60)

    asyncio.run(to_the_areas())
    first.save()
    (first.repo / 'half.txt').write_text('the lead ran out of time\n')
    base.commit(first.repo, 'the whole: as the lead left it')

    monkeypatch.setenv('HEATCTL_STITCH_FRESH', '1')
    one = crew(tmp_path / 'one')
    one.take_over(first.archive)
    assert one.history is None and not (one.repo / 'half.txt').exists() and (one.repo / 'one.txt').exists()
    assert asyncio.run(one.stitch(time.time() + 60))
    one.save()
    assert 'PLAN.md is the plan' in told[0] and 'A first pass' not in told[0] and '- one: merged.' in told[0]
    assert (one.repo / 'first.txt').exists()

    monkeypatch.setenv('HEATCTL_STITCH_KEEP', '1')
    two = crew(tmp_path / 'two')
    two.take_over(one.archive)
    assert (two.repo / 'first.txt').exists(), 'the first pass is kept'
    assert two.record['stitching_again_for'] == str(first.archive) and two.record['stitching_after'] == str(one.archive)
    assert asyncio.run(two.stitch(time.time() + 60))
    assert 'When it handed in, it said: "first pass"' in told[-1]
    assert (two.repo / 'first.txt').exists() and (two.repo / 'second.txt').exists()


def test_the_lead_may_be_sent_the_thinking_of_its_latest_replies_alone():
    from pydantic_ai.messages import ModelRequest, TextPart
    from pydantic_ai.models import ModelRequestParameters

    seen = []

    def answer(messages, info):
        seen.append([part.content for message in messages if isinstance(message, ModelResponse) for part in message.parts
                     if isinstance(part, ThinkingPart)])
        return ModelResponse(parts=[TextPart(content='ok')])

    said = [ModelRequest(parts=[UserPromptPart(content='go')])]
    for thought in ('first', 'second', 'third'):
        said += [ModelResponse(parts=[ThinkingPart(content=thought), TextPart(content='said')]), ModelRequest(parts=[UserPromptPart(content='on')])]
    for count in (1, 2):
        build = run.latest_thinking(lambda *, run, session, model: FunctionModel(answer), 'the lead', count)
        asyncio.run(build(run='r', session='s', model='the lead').request(said, None, ModelRequestParameters()))
    asyncio.run(build(run='r', session='s', model='a builder').request(said, None, ModelRequestParameters()))
    assert seen == [['third'], ['second', 'third'], ['first', 'second', 'third']], 'the lead its latest thinking alone, the others all of it'
    assert [part.content for part in said[1].parts] == ['first', 'said'], 'the conversation keeps it all'


def test_the_latest_thinking_reaches_the_server(monkeypatch):
    """What goes out in the request itself, through H4's model and the framework's mapping, not only what the model is handed."""
    import models
    from pydantic_ai.messages import ModelRequest, TextPart
    from pydantic_ai.models import ModelRequestParameters

    monkeypatch.setenv('HEATCTL_MODEL_URL', 'http://proxy.invalid:4000')
    monkeypatch.setattr(models, 'read_key', lambda: 'test-key')
    lead = 's256/sushi/nemochonk-flash'
    built = run.latest_thinking(models.build_model, lead, 1)(run='r', session='s', model=lead)
    said = [ModelRequest(parts=[UserPromptPart(content='go')])]
    for thought in ('first', 'second'):
        said += [ModelResponse(parts=[ThinkingPart(content=thought, id='reasoning_content', provider_name='litellm'), TextPart(content='said')],
                               provider_name='litellm'),
                 ModelRequest(parts=[UserPromptPart(content='on')])]
    sent = asyncio.run(built.wrapped._map_messages(built.latest_only(said), ModelRequestParameters(), model_settings={}))
    assert [message.get('reasoning_content') for message in sent if message['role'] == 'assistant'] == [None, 'second']


def test_which_leads_are_sent_their_own_earlier_thinking(monkeypatch):
    monkeypatch.delenv('HEATCTL_LEAD_THINKING_BACK', raising=False)
    assert run.thinking_back('claude-opus-5-5') is None and run.thinking_back('s256/sushi/hy4-flash') is None, 'all of it, as H4 sends it, by default'
    assert run.thinking_back('s256/omlx/nemochonk-flash') is None, 'the same model as below, on a server where it seldom copies it'
    assert run.thinking_back('s256/sushi/nemochonk-flash') == 0 and run.thinking_back('s256/sushi/nemochonk-flash-422b-a24b') == 0
    monkeypatch.setenv('HEATCTL_LEAD_THINKING_BACK', '1')
    assert run.thinking_back('s256/sushi/nemochonk-flash') == 1, 'the setting, when given, decides: its latest reply'
    monkeypatch.setenv('HEATCTL_LEAD_THINKING_BACK', '0')
    assert run.thinking_back('claude-opus-5-5') == 0
