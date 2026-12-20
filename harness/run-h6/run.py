"""H6: H5's team, whose lead goes over its own plan three times before any agent starts, one topic a turn. ADR 008.

    uv run --frozen --project ../run-h4 python run.py [SPEC]        (build.sh does this)

After the plan come three more turns of the same conversation, one for each file of `topics/`, in their order. Each
asks the lead to go over its plan for that topic alone and to hand in the whole plan again, with `turn-prompt.txt`.
The plan that counts is the last one handed in. A turn that fails leaves the plan as it was, and the next one starts.

Everything else is H5's, from `../run-h5`: its program, its prompts, its settings and its sandboxes. Two settings differ:
`HEATCTL_PLAN_TIMEOUT` is 3600 seconds by default, for the plan and its three turns together, and `HEATCTL_LEAD_OUTPUT`
is new: the most tokens one reply of the lead may have, thinking included, in place of H4's for its model. A lead that
thinks for longer than that hands in nothing.

`HEATCTL_LEAD_THINKING_BACK`: with 0, within a conversation the lead is not sent its own earlier thinking, only what it
said and did; with 1 it is, as H4 sends it for the model. By default it is sent, except to the models of
`NO_THINKING_BACK`, which copy it out again step after step until their time is gone (ADR 008).
"""

from __future__ import annotations

import asyncio
import os
import shutil
import sys
from dataclasses import replace
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'run-h5'))

import team  # noqa: E402 - H5's, and it puts H4 on the path
import turn  # noqa: E402

from pydantic_ai.messages import ModelMessagesTypeAdapter, ModelResponse, ThinkingPart  # noqa: E402

TURN = (HERE / 'turn-prompt.txt').read_text()
TOPICS = {path.stem: path.read_text().strip() for path in sorted((HERE / 'topics').glob('*.txt'))}


def without_thinking(messages: list) -> list:
    """The conversation as the next turn gets it: what was said and handed in, not the thinking behind it. Each turn thinks afresh."""
    return [replace(message, parts=[part for part in message.parts if not isinstance(part, ThinkingPart)]) if isinstance(message, ModelResponse) else message
            for message in messages]


first_plan = team.Team.make_plan


async def make_plan(self: team.Team, deadline: float) -> bool:
    if not await first_plan(self, deadline):
        return False

    async def accept(plan: team.Plan) -> str | None:
        return plan.faults()

    lead, self.record['turns'] = self.archive / 'lead', []
    shutil.copy(lead / 'plan.messages.json', lead / 'plan-as-led.messages.json')
    for name, topic in TOPICS.items():
        self.history = without_thinking(self.history)
        ended = await self._lead(f'plan-{name}', TURN.replace('{topic}', topic), team.Plan, accept=accept, deadline=deadline, requests=20)
        self.record['turns'].append(ended.record)
        if ended.record['status'] == 'success':
            self._adopt(ended.result, f'gone over, {name}')
        else:
            self.say(f"the turn {name} ended with {ended.record['status']}: the plan stays as it was")
    self.history = without_thinking(self.history)
    # What H5 takes a plan from, for PLAN_FROM and STITCH_FROM: the conversation with the last plan in it.
    (lead / 'plan.messages.json').write_bytes(ModelMessagesTypeAdapter.dump_json(self.history, indent=1))
    return True


team.Team.make_plan = make_plan


def with_output(settings_for, lead: str, tokens: int):
    """H4's settings for a model, with another output limit for the lead's."""
    return lambda model: {**settings_for(model), 'max_tokens': tokens} if model == lead else settings_for(model)


if tokens := team.setting('LEAD_OUTPUT', 0):
    turn.settings_for = with_output(turn.settings_for, team.setting('PLANNER', 'claude-opus-5-5'), tokens)


def without_thinking_back(build_model, lead: str):
    """H4's models, the lead's not sent its own earlier thinking within a conversation: only what it said and did."""
    def build(*, run: str, session: str, model: str):
        built = build_model(run=run, session=session, model=model)
        if model == lead:
            built.profile = {**built.profile, 'openai_chat_send_back_thinking_parts': False}
        return built
    return build


NO_THINKING_BACK = ('s256/sushi/nemochonk-flash-422b-a24b', 's256/omlx/nemochonk-flash', 's256/sushi/nemochonk-flash')
"""Mistral 5 Nemochonk Flash, as served three ways: the leads that are not sent their own earlier thinking unless asked."""


def thinking_back(lead: str) -> bool:
    """Whether this lead is sent its own earlier thinking: the setting if it is given, else by the model."""
    return bool(team.setting('LEAD_THINKING_BACK', 0 if lead in NO_THINKING_BACK else 1))


if not thinking_back(team.setting('PLANNER', 'claude-opus-5-5')):
    turn.build_model = without_thinking_back(turn.build_model, team.setting('PLANNER', 'claude-opus-5-5'))


if __name__ == '__main__':
    os.environ.setdefault('HEATCTL_PLAN_TIMEOUT', '3600')
    team.load_env()
    where, ok = None, False
    try:
        where, ok = asyncio.run(team.main(Path(sys.argv[1]) if len(sys.argv) > 1 else HERE.parent.parent / 'spec' / 'SPEC.md'))
    except asyncio.CancelledError:
        print('stopped', flush=True)
    print(f'done, status {0 if ok else 1}: {where}', flush=True)
    sys.exit(0 if ok else 1)
