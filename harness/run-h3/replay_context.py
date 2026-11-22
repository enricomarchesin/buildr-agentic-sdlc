"""What a context profile would have left of recorded runs, read from their step logs, with no model call.

    uv run --frozen python replay_context.py MODEL ARCHIVE [ARCHIVE...]

For every saved round at or past the profile's trigger: what stays verbatim, how large the context would be after a
summary, and how much thinking the summariser would read.
"""

from __future__ import annotations

import json
import shutil
import sqlite3
import statistics
import sys
import tempfile
from dataclasses import dataclass
from pathlib import Path

from pydantic_ai.messages import ModelMessage, ModelMessagesTypeAdapter, ModelResponse, ThinkingPart
from pydantic_ai_harness.compaction import estimate_message_tokens
from pydantic_ai_harness.compaction._shared import find_token_cutoff

from context import CONTEXT_PROFILES, ContextProfile, with_thinking
from models import context_window

SUMMARY_TOKENS = 1_500
"""About what a summary adds back to the context."""


@dataclass(frozen=True)
class Replayed:
    context: int
    kept: int
    after: int
    thinking_chars: int


def replay(messages: list[ModelMessage], profile: ContextProfile, base: int) -> Replayed | None:
    """One saved history under the profile; `base` is the context of the session's first request."""
    responses = [m for m in messages if isinstance(m, ModelResponse)]
    if not responses:
        return None
    context = responses[-1].usage.input_tokens + responses[-1].usage.output_tokens
    cutoff = find_token_cutoff(messages, profile.keep_tokens)
    kept = sum(estimate_message_tokens(messages)[cutoff:])
    shown = with_thinking(messages[:cutoff], profile.thinking_chars)
    original = [p for m in messages[:cutoff] if isinstance(m, ModelResponse) for p in m.parts if isinstance(p, ThinkingPart)]
    thinking = sum(min(len(p.content), profile.thinking_chars) for p in original) if shown else 0
    return Replayed(context, kept, base + SUMMARY_TOKENS + kept, thinking)


def rounds(archive: Path) -> dict[str, list[list[ModelMessage]]]:
    """Each session's saved histories, read from a copy: the log of a stopped run can still hold a write-ahead file."""
    with tempfile.TemporaryDirectory() as tmp:
        for file in archive.glob('steps.db*'):
            shutil.copy(file, tmp)
        db = sqlite3.connect(Path(tmp) / 'steps.db')
        found: dict[str, list[list[ModelMessage]]] = {}
        for seq, run in db.execute('select seq, run_id from snapshots order by seq').fetchall():
            rows = db.execute('select m.message from snapshot_message_refs r join snapshot_messages m on m.sha256 = r.sha256 '
                              'where r.snapshot_seq = ? order by r.position', (seq,)).fetchall()
            raw = [json.loads(v if isinstance(v, str) else bytes(v).decode()) for (v,) in rows]
            for part in (p for message in raw for p in message.get('parts', [])):
                if part.get('part_kind') == 'thinking':  # the log leaves out the text of an empty thinking part
                    part.setdefault('content', '')
            found.setdefault(run, []).append(list(ModelMessagesTypeAdapter.validate_python(raw)))
        db.close()
    return found


def main() -> None:
    model, archives = sys.argv[1], [Path(a) for a in sys.argv[2:]]
    profile, window = CONTEXT_PROFILES[model], context_window(model)
    trigger = window - profile.reply_reserve
    print(f'{model}: trigger {trigger}, keep {profile.keep_tokens}, window {window}')
    for archive in archives:
        results: list[Replayed] = []
        for histories in rounds(archive).values():
            first = next((m for m in histories[0] if isinstance(m, ModelResponse)), None)
            base = first.usage.input_tokens if first else 0
            results += [r for h in histories if (r := replay(h, profile, base)) and r.context >= trigger]
        if not results:
            print(f'{archive.name[-4:]}: no round reached the trigger')
            continue
        after = [r.after for r in results]
        print(f'{archive.name[-4:]}: {len(results)} rounds at the trigger, context after a summary: median '
              f'{round(statistics.median(after))}, largest {max(after)}; thinking the summariser reads: up to '
              f'{max(r.thinking_chars for r in results)} chars')


if __name__ == '__main__':
    main()
