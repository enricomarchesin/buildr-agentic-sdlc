"""A model with a context profile compacts early, summarises what it thought, refuses a bad summary and survives a
reply that fills its window. A model without one is as it was. Stand-in models, no request leaves the machine."""

from __future__ import annotations

import json
import time
from collections.abc import AsyncIterator
from dataclasses import replace

import pytest
from pydantic_ai import Agent
from pydantic_ai.capabilities import AbstractCapability
from pydantic_ai.messages import (
    CompactionPart,
    ModelMessage,
    ModelRequest,
    ModelResponse,
    TextPart,
    ThinkingPart,
    ToolCallPart,
    ToolReturnPart,
    UserPromptPart,
)
from pydantic_ai.models.function import AgentInfo, DeltaToolCall, FunctionModel
from pydantic_ai.usage import RequestUsage
from pydantic_ai.workspaces import LocalWorkspaceBackend
from pydantic_ai_harness.coder import Coder
from pydantic_ai_harness.compaction import ReportContextUsage, SummarizingCompaction, compact_now
from pydantic_ai_harness.compaction._summarizing_compaction import format_transcript
from pydantic_ai_harness.step_persistence import StepPersistence

import agent
import models
import session
from context import (
    CONTEXT_PROFILES,
    CheckedSummary,
    CheckSummary,
    ContextFull,
    ContextStillFull,
    StopAtFullContext,
    readable,
    with_thinking,
)

GOOD = '## Task and goal\nBuild it.\n\n## State at the end of this span\n' + 'The config parser is written and tested. ' * 8
BLANK = '<|message_model|><|content_thinking|><|end_message|>' * 40


def history(turns: int = 12) -> list[ModelMessage]:
    messages: list[ModelMessage] = [ModelRequest(parts=[UserPromptPart('Build the application.')])]
    for i in range(turns):
        messages.append(ModelResponse(
            parts=[ThinkingPart(f'plan {i}: use a hand-written client'), ToolCallPart('shell', {'command': f'step {i}'}, f'c{i}')],
            usage=RequestUsage(input_tokens=1000 * (i + 1), output_tokens=500),
        ))
        messages.append(ModelRequest(parts=[ToolReturnPart('shell', 'x' * 3000, f'c{i}')]))
    return messages


def summariser(replies: list[ModelResponse]) -> tuple[CheckedSummary, list[str]]:
    prompts: list[str] = []
    answers = iter(replies)

    def answer(messages: list[ModelMessage], info: AgentInfo) -> ModelResponse:
        prompts.append(str(messages[0].parts[-1].content))
        return next(answers)

    return CheckedSummary(
        model=FunctionModel(answer), max_fraction=0.5, context_window=20_000, keep_tokens=1_000,
        tool_return_max_chars=2_000, thinking_chars=600, summarization_capabilities=[CheckSummary()],
    ), prompts


def test_a_model_without_a_profile_keeps_the_plain_summary_and_its_settings(monkeypatch):
    monkeypatch.setenv('HEATCTL_MODEL_URL', 'http://proxy.invalid:4000')
    monkeypatch.setattr(models, 'read_key', lambda: 'test-key')
    for model in models.LOCAL_MODELS:
        if model in CONTEXT_PROFILES:
            continue
        built = agent.compaction(run='r', name='build', model=model)
        assert type(built) is SummarizingCompaction
        assert (built.max_fraction, built.keep_messages, built.keep_tokens, built.tool_return_max_chars) == (0.9, 15, None, 500)
        assert built.model_settings is agent.SUMMARY_SETTINGS
        assert models.settings_for(model) is models.LOCAL_SETTINGS
        assert 'profile' not in agent.compaction_record(model)


def test_the_profile_leaves_room_for_a_long_reply_and_goes_in_the_record(monkeypatch):
    monkeypatch.setenv('HEATCTL_MODEL_URL', 'http://proxy.invalid:4000')
    monkeypatch.setattr(models, 'read_key', lambda: 'test-key')
    built = agent.compaction(run='r', name='build', model='Inkling-2-Mini:low')
    assert isinstance(built, CheckedSummary)
    assert round(built.max_fraction * 65_536) == 65_536 - 16_000
    assert (built.keep_tokens, built.tool_return_max_chars, built.thinking_chars) == (16_000, 4_000, 6_000)
    assert built.model_settings['max_tokens'] == 4_000
    assert models.settings_for('Inkling-2-Mini:low') == {'max_tokens': 24_576}
    assert agent.compaction_record('Inkling-2-Mini:low')['profile']['reply_reserve'] == 16_000


def test_the_summariser_reads_the_thinking_without_it_changing_the_history():
    long = 'START ' + 'm' * 5_000 + ' END'
    messages = [ModelResponse(parts=[ThinkingPart(long), ToolCallPart('shell', {'command': 'ls'}, 'c')])]
    assert 'START' not in format_transcript(messages), 'the framework leaves thinking out'
    shown = format_transcript(with_thinking(messages, 600))
    assert 'START' in shown and 'END' in shown and len(shown) < 1_000
    assert isinstance(messages[0].parts[0], ThinkingPart) and messages[0].parts[0].content == long


@pytest.mark.parametrize('text, expected', [(GOOD, True), (BLANK, False), ('', False), ('no headings ' * 40, False)])
def test_a_summary_needs_text_under_headings(text, expected):
    assert readable(text) is expected


async def test_a_good_summary_replaces_the_older_history_and_saw_the_thinking():
    strategy, prompts = summariser([ModelResponse(parts=[TextPart(GOOD)])])
    messages = history()
    compacted = await compact_now(strategy, messages, model=strategy.model)
    assert len(compacted) < len(messages)
    assert any(isinstance(p, CompactionPart) for m in compacted for p in m.parts)
    assert 'plan 0: use a hand-written client' in prompts[0]


async def test_a_cut_off_summary_is_asked_for_again():
    strategy, prompts = summariser([
        ModelResponse(parts=[TextPart(GOOD)], finish_reason='length'),
        ModelResponse(parts=[TextPart(GOOD)]),
    ])
    compacted = await compact_now(strategy, history(), model=strategy.model)
    assert len(prompts) == 2 and any(isinstance(p, CompactionPart) for m in compacted for p in m.parts)


async def test_a_summary_that_stays_blank_leaves_the_history_as_it_was(caplog):
    strategy, prompts = summariser([ModelResponse(parts=[TextPart(BLANK)]), ModelResponse(parts=[TextPart(BLANK)])])
    messages = history()
    compacted = await compact_now(strategy, messages, model=strategy.model)
    assert len(prompts) == 2, 'one retry'
    assert compacted == messages
    assert 'summary refused' in caplog.text


class EndsAtTheWindow(AbstractCapability[object]):
    """Makes the stand-in model's chosen replies look like ones the server cut off at the window."""

    def __init__(self, full: set[int]):
        self.full, self.seen = full, 0

    async def after_model_request(self, ctx, *, request_context, response):
        self.seen += 1
        if self.seen in self.full:
            return replace(response, finish_reason='length', usage=RequestUsage(input_tokens=50_000, output_tokens=15_536))
        return response


async def test_the_guard_names_the_window_and_gives_up_right_after_a_summary():
    reply = ModelResponse(parts=[ThinkingPart('long')], finish_reason='length',
                          usage=RequestUsage(input_tokens=50_808, output_tokens=14_728))
    with pytest.raises(ContextFull, match='context window of 65536'):
        await StopAtFullContext(window=65_536).after_model_request(None, request_context=None, response=reply)
    with pytest.raises(ContextStillFull):
        await StopAtFullContext(window=65_536, just_compacted=True).after_model_request(None, request_context=None, response=reply)
    short = replace(reply, usage=RequestUsage(input_tokens=30_000, output_tokens=24_576))
    assert await StopAtFullContext(window=65_536).after_model_request(None, request_context=None, response=short) is short


def scripted(steps, seen):
    calls = iter(steps)

    async def stream(messages: list[ModelMessage], info: AgentInfo) -> AsyncIterator[str | dict[int, DeltaToolCall]]:
        seen.append(messages)
        step = next(calls)
        if step.startswith('$'):
            yield {0: DeltaToolCall(name='shell', json_args=json.dumps({'command': step[1:]}))}
        else:
            yield step

    return FunctionModel(stream_function=stream)


async def run_session(tmp_path, monkeypatch, model, full, summary_text=GOOD):
    flags, summaries = [], []
    cut_off = EndsAtTheWindow(full)

    def summarise(messages: list[ModelMessage], info: AgentInfo) -> ModelResponse:
        summaries.append(messages)
        return ModelResponse(parts=[TextPart(summary_text)])

    def make(*, run, name, step_id, store, compact_first=False, **_):
        flags.append(compact_first)
        return Agent(model, capabilities=[
            Coder(sub_agents=False, unrestricted_filesystem=True),
            StepPersistence(store=store, agent_name=name, run_id=step_id),
            CheckedSummary(model=FunctionModel(summarise), max_fraction=0.99, context_window=65_536, keep_messages=2,
                           thinking_chars=600, summarization_capabilities=[CheckSummary()], compact_first=compact_first),
            ReportContextUsage(context_window=65_536),
            StopAtFullContext(window=65_536, just_compacted=compact_first),
            cut_off,
        ])

    monkeypatch.setattr(session, 'make_agent', make)
    record = await session.run_session(archive=tmp_path, run_id='r', name='build', prompt='go',
                                       backend=LocalWorkspaceBackend(tmp_path), deadline=time.time() + 60)
    return record, flags, summaries


async def test_a_reply_that_fills_the_window_summarises_and_carries_on(tmp_path, monkeypatch):
    seen = []
    steps = ['$echo a >> work.log', '$echo b >> work.log', '$echo c >> work.log', 'never used', '$echo d >> work.log', 'done']
    record, flags, summaries = await run_session(tmp_path, monkeypatch, scripted(steps, seen), {4})
    assert record['status'] == 'success' and flags == [False, True] and len(summaries) == 1
    assert len(record['full_replies']) == 1 and 'context window of 65536' in record['full_replies'][0]
    assert record['retries'] == []
    assert (tmp_path / 'work.log').read_text().split() == ['a', 'b', 'c', 'd'], 'no step lost, none run twice'
    assert any(isinstance(p, CompactionPart) for m in seen[-2] for p in m.parts), 'the next request has the summary'


async def test_a_reply_that_fills_the_window_right_after_a_summary_ends_the_session_with_the_real_reason(tmp_path, monkeypatch):
    steps = ['$echo a >> work.log', '$echo b >> work.log', '$echo c >> work.log', 'cut', 'cut again']
    record, flags, _ = await run_session(tmp_path, monkeypatch, scripted(steps, []), {4, 5})
    assert record['status'] == 'error' and flags == [False, True]
    assert record['error'].startswith('ContextStillFull') and 'context window of 65536' in record['error']
