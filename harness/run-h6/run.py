"""H6: H5's team, whose lead goes over its own plan three times before any agent starts, one topic a turn. ADR 008.

    uv run --frozen --project ../run-h4 python run.py [SPEC]        (build.sh does this)

After the plan come three more turns of the same conversation, one for each file of `topics/`, in their order. Each
asks the lead to go over its plan for that topic alone and to hand in the whole plan again, with `turn-prompt.txt`.
The plan that counts is the last one handed in. A turn that fails leaves the plan as it was, and the next one starts.

Everything else is H5's, from `../run-h5`: its program, its prompts, its settings and its sandboxes. Two settings differ:
`HEATCTL_PLAN_TIMEOUT` is 3600 seconds by default, for the plan and its three turns together, and `HEATCTL_LEAD_OUTPUT`
is new: the most tokens one reply of the lead may have, thinking included, in place of H4's for its model. A lead that
thinks for longer than that hands in nothing.

`HEATCTL_LEAD_THINKING_BACK=N`: within a conversation the lead is sent the thinking of its N latest replies alone; with 0,
none of its own earlier thinking, only what it said and did. Unset, all of it is sent, as H4 sends it for the model, except
to the models of `NO_THINKING_BACK`, which copy it out again step after step until their time is gone (ADR 008): they get
none.
"""

from __future__ import annotations

import asyncio
import json
import os
import shutil
import sys
from contextlib import asynccontextmanager
from dataclasses import replace
from pathlib import Path

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'run-h5'))

import team  # noqa: E402 - H5's, and it puts H4 on the path
import turn  # noqa: E402

from pydantic_ai.messages import ModelMessagesTypeAdapter, ModelResponse, ThinkingPart  # noqa: E402
from pydantic_ai.models.wrapper import WrapperModel  # noqa: E402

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


NO_THINKING_BACK = ('s256/sushi/nemochonk-flash-422b-a24b', 's256/sushi/nemochonk-flash')
"""Mistral 5 Nemochonk Flash as Sushi serves it, under its two names: the leads that are not sent their own earlier thinking unless
asked. On Sushi it copied that thinking out again in four last parts of six. The same model on oMLX was one of these until 21 December
2026: there it did so in one of seven, and handed in more often sent its thinking than not, six of eight against two of six."""


def thinking_back(lead: str) -> int | None:
    """How many of its latest replies this lead is sent the thinking of: the setting if it is given, 0 for none; else by
    the model, none for those of `NO_THINKING_BACK` and all (`None`) for every other."""
    given = os.environ.get('HEATCTL_LEAD_THINKING_BACK', '')
    if given:
        return int(given)
    return 0 if lead in NO_THINKING_BACK else None


class LatestThinking(WrapperModel):
    """A model sent the thinking of its `count` latest replies alone: each request leaves out that of every earlier
    reply. The conversation itself keeps all of it."""

    def __init__(self, wrapped, count: int):
        super().__init__(wrapped)
        self.count = count

    def latest_only(self, messages: list) -> list:
        replies = [i for i, message in enumerate(messages) if isinstance(message, ModelResponse)]
        kept = set(replies[-self.count:]) if self.count > 0 else set()
        return [replace(message, parts=[part for part in message.parts if not isinstance(part, ThinkingPart)])
                if isinstance(message, ModelResponse) and i not in kept else message for i, message in enumerate(messages)]

    async def request(self, messages, model_settings, model_request_parameters):
        return await super().request(self.latest_only(messages), model_settings, model_request_parameters)

    @asynccontextmanager
    async def request_stream(self, messages, model_settings, model_request_parameters, run_context=None):
        async with super().request_stream(self.latest_only(messages), model_settings, model_request_parameters, run_context) as streamed:
            yield streamed


def latest_thinking(build_model, lead: str, count: int):
    """H4's models, the lead's sent the thinking of its `count` latest replies alone within a conversation."""
    def build(*, run: str, session: str, model: str):
        built = build_model(run=run, session=session, model=model)
        if model != lead:
            return built
        # `'auto'`, the framework's default: the thinking goes back in the field it came in. `True` is none of the framework's
        # values (`'auto'`, `'tags'`, `'field'`, `False`) and sent no thinking at all, until 20 December 2026.
        built.profile = {**built.profile, 'openai_chat_send_back_thinking_parts': 'auto'}
        return LatestThinking(built, count)
    return build


if (back := thinking_back(team.setting('PLANNER', 'claude-opus-5-5'))) == 0:
    turn.build_model = without_thinking_back(turn.build_model, team.setting('PLANNER', 'claude-opus-5-5'))
elif back is not None:
    turn.build_model = latest_thinking(turn.build_model, team.setting('PLANNER', 'claude-opus-5-5'), back)


FRESH = (HERE / 'stitch-fresh-prompt.txt').read_text()
AFTER = ('\nA first pass of putting it together has been done, by another agent, and its work is in the repository: the commits after the '
         "areas' (`git log`). {how}\n\nGo over the whole again against SPEC.md and PLAN.md: what it did, what it left undone, and what it got wrong.\n")
first_take_over = team.Team.take_over


def origin_of(earlier: Path) -> Path:
    """The run whose plan and areas an archive's last part was done on: itself, or the run it took over, back to the first."""
    while 'stitching_again_for' in (old := json.loads((earlier / 'team.json').read_text())):
        earlier = Path(old['stitching_again_for'])
    return earlier


def take_over(self: team.Team, earlier: Path) -> None:
    """H5's, and two settings for the last part done again. `HEATCTL_STITCH_FRESH=1`: it starts a conversation of its own,
    not the lead's, told what it needs by `stitch-fresh-prompt.txt`; the plan and the areas are still the first run's.
    `HEATCTL_STITCH_KEEP=1` as well: what the last part of `earlier` left is kept, and the new one goes on from it, told so."""
    fresh, keep = team.setting('STITCH_FRESH', 0), team.setting('STITCH_KEEP', 0)
    if keep and not fresh:
        raise SystemExit('HEATCTL_STITCH_KEEP needs HEATCTL_STITCH_FRESH=1')
    first_take_over(self, origin_of(earlier))
    if not fresh:
        return
    self.history = None
    self.record['stitch_fresh'] = True
    told = ''
    if keep:
        shutil.rmtree(self.repo, ignore_errors=True)
        team.sh('git', 'clone', '-q', str(earlier / 'repo'), str(self.repo))
        last = json.loads((earlier / 'team.json').read_text()).get('stitch') or {}
        how = (f"When it handed in, it said: \"{last['summary']}\"" if last.get('status') == 'success' and last.get('summary')
               else 'It ran out of time before it handed in; what it left is in the last commit.')
        told = AFTER.replace('{how}', how)
        self.record['stitching_after'] = str(earlier)
        self.say(f'the last part goes on from that of {earlier.name}')
    team.STITCH = FRESH.replace('{earlier}', told)


team.Team.take_over = take_over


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
