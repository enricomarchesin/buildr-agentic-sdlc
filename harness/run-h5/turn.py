"""One turn of a conversation with a model, for the lead and for the agents.

Both are H4's agent (`harness/run-h4/agent.py`): the framework's coding tools, our model, every step recorded as it
happens. Two things are added here.

A turn ends with a typed result, not with a last line to be read: the lead calls `plan`, `decision` or `stitched`,
an agent calls `done` or `propose_change` (`team.py`).

And the result is accepted by a function of ours before the turn ends (the framework's output validator). `accept` is
called with the result; if it returns text, the text goes back to the model as the answer to its call, in the same
conversation, and the model goes on. So a hand-in that is not merged is not a new session: it is the agent's call to
`done`, answered with the commands that failed.

A transient error of the model service is tried again from the last saved step, as a session of H4 does.
"""

from __future__ import annotations

import json
import time
from collections.abc import Awaitable, Callable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import base  # noqa: F401 - first: it puts H4 on the path

import anyio  # noqa: E402
from pydantic_ai import Agent, ConcurrencyLimiter, ModelRetry  # noqa: E402
from pydantic_ai.exceptions import UsageLimitExceeded  # noqa: E402
from pydantic_ai.messages import ModelMessagesTypeAdapter  # noqa: E402
from pydantic_ai.models.concurrency import ConcurrencyLimitedModel  # noqa: E402
from pydantic_ai.models.openai import OpenAIChatModelSettings  # noqa: E402
from pydantic_ai.usage import UsageLimits  # noqa: E402
from pydantic_ai_harness.compaction import ReportContextUsage  # noqa: E402
from pydantic_ai_harness.step_persistence import StepPersistence  # noqa: E402

from agent import compaction, make_coder, without_clearing  # noqa: E402
from models import LOCAL_MODELS, build_model, context_window, settings_for  # noqa: E402
from session import RETRY_AFTER, TRANSIENT, drain, resumable, step_store, usage_of  # noqa: E402

RESULT_RETRIES = 50
"""Times a model may be told that its result was not accepted before the framework ends the run. Our own limit, the
rounds of a hand-in, is far lower and ends it first."""


class Closed(Exception):
    """The hand-ins are over. Raised where the model said it was done, so that its conversation ends there."""


Accept = Callable[[Any], Awaitable[str | None]]
"""Given a result: `None` to accept it, or what to tell the model, which then goes on. May raise `Closed`."""


def make_agent(*, run: str, name: str, step_id: str, store: Any, model: str, results: list, accept: Accept,
               limiter: ConcurrencyLimiter | None = None, thinking: int = 0, tools: bool = True, effort: str = '') -> Agent:
    """H4's agent for one session (`agent.make_agent`), with a typed result that `accept` must accept. `limiter` is
    shared by the sessions that may not all ask the model at once; `thinking`, a number of tokens, is sent as the
    server's budget for the thinking of one reply (`thinking_token_budget`, which the local servers honour). Without
    `tools` the model has no shell and no files, only its result to give. `effort` is sent as the reasoning effort in
    place of H4's for the model, for a model reached in the OpenAI format."""
    local = model in LOCAL_MODELS
    capabilities: list = [StepPersistence(store=store, agent_name=name, run_id=step_id)]
    if tools:
        capabilities.insert(0, without_clearing(make_coder()) if local else make_coder())
    if local:
        capabilities += [compaction(run=run, name=name, model=model), ReportContextUsage(context_window=context_window(model))]
    asked, settings = build_model(run=run, session=name, model=model), settings_for(model)
    if thinking:
        settings = OpenAIChatModelSettings(**settings, extra_body={**(settings.get('extra_body') or {}), 'thinking_token_budget': thinking})
    if effort:
        settings = OpenAIChatModelSettings(**{**settings, 'openai_reasoning_effort': effort})
    agent = Agent(ConcurrencyLimitedModel(asked, limiter) if limiter else asked, output_type=results, capabilities=capabilities,
                  model_settings=settings, retries={'output': RESULT_RETRIES})

    @agent.output_validator
    async def accepted(result: Any) -> Any:
        back = await accept(result)
        if back is None:
            return result
        raise ModelRetry(back)

    return agent


@dataclass
class Turn:
    record: dict
    """How the turn ended, `status`: `success`, `closed` (ended from outside, by `Closed`), `timeout`, `limit`, `error`."""
    messages: list
    """The whole conversation after it."""
    result: Any = None
    """The accepted result, when `status` is `success`."""


async def turn(*, sessions: Path, run: str, name: str, conversation: str, prompt: str, history: list | None, backend: Any,
               model: str, results: list, accept: Accept, deadline: float, requests: int | None = None,
               limiter: ConcurrencyLimiter | None = None, thinking: int = 0, effort: str = '') -> Turn:
    """One turn of a conversation, to its end: `prompt` after `history`. Leaves `NAME.messages.json`, `NAME.session.json`
    and the step log in `sessions`. `deadline` is a `time.time()` value; `requests`, the most the model may be asked;
    `limiter`, `thinking` and `effort` are `make_agent`'s. With no `backend` the model has no tools."""
    sessions.mkdir(parents=True, exist_ok=True)
    store = step_store(sessions)
    started = time.monotonic()
    status, error, result = 'success', None, None
    retries: list[str] = []
    step_id, send, before = name, prompt, history
    messages = history or []
    try:
        while True:
            try:
                with anyio.fail_after(max(deadline - time.time(), 0.001)):
                    agent = make_agent(run=run, name=name, step_id=step_id, store=store, model=model, results=results, accept=accept,
                                       limiter=limiter, thinking=thinking, tools=backend is not None, effort=effort)
                    where = {'workspace': backend} if backend is not None else {}
                    ran = await agent.run(send, message_history=before, conversation_id=conversation, **where,
                                          usage_limits=UsageLimits(request_limit=requests), event_stream_handler=drain)
                messages, result = ran.all_messages(), ran.output
                break
            except TRANSIENT as exc:
                retries.append(f'{type(exc).__name__}: {exc}')
                if len(retries) > len(RETRY_AFTER):
                    raise
                snapshot = await store.latest_snapshot(run_id=step_id, include_interrupted=True)
                if snapshot:
                    before, send = resumable(snapshot.messages), None
                step_id = f'{name}-retry-{len(retries)}'
                await anyio.sleep(RETRY_AFTER[len(retries) - 1])
    except Closed:
        status = 'closed'
    except TimeoutError:
        status = 'timeout'
    except UsageLimitExceeded as exc:
        status, error = 'limit', str(exc)
    except Exception as exc:  # noqa: BLE001 - a turn that fails still leaves its record
        status, error = 'error', f'{type(exc).__name__}: {exc}'
    if status != 'success':
        snapshot = await store.latest_snapshot(run_id=step_id, include_interrupted=True)
        messages = resumable(snapshot.messages) if snapshot else (before or [])
    (sessions / f'{name}.messages.json').write_bytes(ModelMessagesTypeAdapter.dump_json(messages, indent=1))
    usage = usage_of(messages[len(history or []):])
    record = {'session': name, 'model': model, 'status': status, 'error': error, 'retries': retries, 'requests': usage.pop('requests'),
              'duration_ms': round((time.monotonic() - started) * 1000), 'usage': usage}
    (sessions / f'{name}.session.json').write_text(json.dumps(record, indent=1))
    return Turn(record, messages, result)


def conversation(path: Path) -> list:
    """A conversation as `turn` left it, to go on from."""
    return ModelMessagesTypeAdapter.validate_json(path.read_bytes())
