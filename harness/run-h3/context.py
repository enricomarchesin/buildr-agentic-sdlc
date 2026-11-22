"""How a model with a small context window keeps its history in it, a trial outside episode 4's settings.

A model with a profile here compacts early enough to leave room for a long reply, gets a summary that saw its thinking
and more of each tool result, refuses a summary that is blank or cut off, and survives a reply that fills the window. A
model without a profile is exactly as it was.
"""

from __future__ import annotations

import logging
import re
from collections.abc import Sequence
from dataclasses import dataclass, field, replace
from typing import Any

from pydantic_ai import RunContext
from pydantic_ai.capabilities import AbstractCapability
from pydantic_ai.exceptions import ModelRetry, UnexpectedModelBehavior
from pydantic_ai.messages import ModelMessage, ModelResponse, ModelResponsePart, TextPart, ThinkingPart
from pydantic_ai_harness.compaction import SummarizingCompaction
from pydantic_ai_harness.compaction._shared import context_for_request

logger = logging.getLogger('heatctl.context')


@dataclass(frozen=True, kw_only=True)
class ContextProfile:
    output_limit: int
    """The most one reply may generate."""
    reply_reserve: int
    """The room left for a reply: the history is summarised when less than this is free in the window."""
    keep_tokens: int
    """How much of the newest history stays verbatim. Whole messages, so what is kept can be a little more."""
    summary_limit: int
    """The most the summary call may generate, its thinking included."""
    tool_result_chars: int
    """How much of each tool result the summariser reads. The framework's default is 500 characters."""
    thinking_chars: int
    """How much of each reply's thinking the summariser reads. The framework gives it none."""

    def compact_at(self, window: int) -> float:
        return (window - self.reply_reserve) / window


CONTEXT_PROFILES = {
    'Inkling-2-Mini:low': ContextProfile(
        output_limit=24_576,
        reply_reserve=16_000,
        keep_tokens=16_000,
        summary_limit=4_000,
        tool_result_chars=4_000,
        thinking_chars=6_000,
    ),
}
"""The models with a profile. Inkling plans in its thinking, in replies of up to 16,000 tokens, in a window of 65,536."""

FULL_MARGIN = 64
"""A reply cut off within this many tokens of the window was stopped by the window, not by the output limit."""


class ContextFull(UnexpectedModelBehavior):
    """A reply filled the window. The session summarises its history and asks again."""


class ContextStillFull(UnexpectedModelBehavior):
    """The reply right after a summary filled the window too. Asking again would not change that."""


def readable(summary: str) -> bool:
    """Whether a summary has text under headings, once the template's stray markers are gone. Inkling's `:nothink`
    alias answered baef's first summary with 667 empty thinking blocks and no text."""
    text = re.sub(r'<\|[^|]*\|>', '', summary).strip()
    return len(text) >= 200 and '## ' in text


def with_thinking(messages: Sequence[ModelMessage], limit: int) -> list[ModelMessage]:
    """The messages for the summariser, each reply's thinking as text it can read: its start and, for the conclusions,
    more of its end. The history itself is not changed."""

    def notes(part: ModelResponsePart) -> ModelResponsePart:
        if not isinstance(part, ThinkingPart) or not part.content:
            return part
        text = part.content
        if len(text) > limit:
            text = f'{text[:limit // 3]}\n[...]\n{text[-(limit - limit // 3):]}'
        return TextPart(f"[the assistant's working notes]\n{text}")

    return [replace(m, parts=[notes(p) for p in m.parts]) if isinstance(m, ModelResponse) else m for m in messages]


@dataclass
class CheckSummary(AbstractCapability[Any]):
    """Sends a blank or cut-off summary back, on the summary's own agent."""

    async def after_model_request(self, ctx: RunContext[Any], *, request_context: Any, response: ModelResponse) -> ModelResponse:
        text = ''.join(p.content for p in response.parts if isinstance(p, TextPart))
        if response.finish_reason == 'length' or not readable(text):
            raise ModelRetry('The summary was cut off or empty. Write it again, shorter, under the same headings.')
        return response


@dataclass
class CheckedSummary(SummarizingCompaction[Any]):
    """The framework's summary, reading the thinking too. One that is still bad after its retry leaves the history as
    it was, and says so in the run's log."""

    thinking_chars: int = field(default=0, kw_only=True)
    compact_first: bool = field(default=False, kw_only=True)
    """Summarise before the first request whatever the history's size: the last reply filled the window."""

    async def before_model_request(self, ctx: RunContext[Any], request_context: Any) -> Any:
        if not self.compact_first:
            return await super().before_model_request(ctx, request_context)
        self.compact_first = False
        compacted = await self.compact(list(ctx.messages), context_for_request(ctx, request_context))
        ctx.messages[:] = compacted
        return replace(request_context, messages=compacted)

    async def compact(self, messages: list[ModelMessage], ctx: RunContext[Any]) -> list[ModelMessage]:
        try:
            return await super().compact(messages, ctx)
        except UnexpectedModelBehavior as exc:
            logger.warning('summary refused, the history stays as it was: %s', exc)
            return messages

    async def _summarize(self, messages: list[ModelMessage], ctx: RunContext[Any], *, previous_summary: str | None = None) -> Any:
        return await super()._summarize(with_thinking(messages, self.thinking_chars), ctx, previous_summary=previous_summary)


@dataclass
class StopAtFullContext(AbstractCapability[Any]):
    """Turns a reply that filled the window into an error that names the window. The framework's own names the output
    limit, which is not what was reached."""

    window: int
    just_compacted: bool = False

    async def after_model_request(self, ctx: RunContext[Any], *, request_context: Any, response: ModelResponse) -> ModelResponse:
        first, self.just_compacted = self.just_compacted, False
        used = response.usage.input_tokens + response.usage.output_tokens
        if response.finish_reason == 'length' and used >= self.window - FULL_MARGIN:
            kind = ContextStillFull if first else ContextFull
            raise kind(f'the reply filled the context window of {self.window}: '
                       f'{response.usage.input_tokens} tokens in, {response.usage.output_tokens} generated')
        return response
