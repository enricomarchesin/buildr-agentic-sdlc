"""A team: a lead plans, an agent builds each area, the lead puts the parts together. H5, ADR 007.

    uv run --frozen --project ../run-h4 python team.py [SPEC]        (build.sh does this)

Three stages, one run, one archive.

1. The plan. The lead reads SPEC.md and writes a document: the areas, the interfaces between them, the commands a
   hand-in must pass. It has no shell and no files, and nothing is run. A plan is a plan.
2. The areas. One agent an area, in a sandbox and a clone of the repository of its own. It builds its area as it sees
   fit and tests it itself. An area that needs another starts when that one has ended; the rest start together. When
   an agent says it is done its work is merged with git, as a team's is, and the plan's commands are run on the whole.
   If the merge or a command fails the agent gets the output and goes on, `ROUNDS` times at most.
   An agent that needs an interface changed stops and asks the lead (`propose_change`). The lead approves or refuses.
   What it approves is added to PLAN.md, and the other agents are told when they hand in.
3. The whole. The repository goes back to the lead, now with a sandbox. Work that never passed is beside it, not in
   it. The lead wires the parts, makes them one program, runs the tests and writes those of the whole.

The lead is one conversation from the plan to the end. There is no retry by a new agent, no file given to anyone,
and no test written by the lead before the parts exist.

Settings, all `HEATCTL_…`, with the values of the counted builds as defaults: `PLANNER` (claude-opus-5-5) and `WORKER`
(s256/splash/qwen4-35b-a3b), `WORKER_STREAMS` (4, the agents' requests the model is sent at once), `WORKER_THINKING`
(32768, a thinking budget in tokens for one reply of an agent, for a server that takes one), `WORKER_REQUESTS` (120),
`ROUNDS` (2, the times a hand-in may be sent back), `LEAD_REQUESTS` (200, the stitching), `PLAN_TIMEOUT` (1800),
`BUILD_TIMEOUT` (3600, the areas), `STITCH_TIMEOUT` (2400), `COMMAND_SECONDS` (600, one command of the check), `TEAMS`
(the archive root, ~/heatctl-teams), `CAGE` (`sbx`, the sandboxes of this machine, or `kube`, Kata pods on the cluster:
`team_kube.py`, as the counted builds ran), `STITCH_FROM` (the archive of an earlier run whose areas ended and whose
stitching was lost: its plan, its merged areas and its lead's conversation are taken and the stitching alone is done
again), `PLAN_FROM` (the archive of an earlier run whose plan is built again in place of a new one; `PLANNER` must then
be that run's lead, whose conversation goes on), `PLAN_ONLY` (1 to stop when the plan is written: no sandbox is made),
`LEAD_EFFORT` and `LEAD_THINKING` (a reasoning effort and a thinking budget in tokens for a lead that is not Claude,
in place of H4's for its model).

Model-written code is compiled and run only in the sandboxes. Nothing but SPEC.md and the team's own work reaches a model.
"""

from __future__ import annotations

import asyncio
import json
import shutil
import signal
import subprocess
import sys
import time
from pathlib import Path
from typing import Any

from pydantic import BaseModel, Field

from base import GIT, HERE, Sandboxes, commit, new_run, setting, sh, spend  # first: base.py puts H4 on the path

from models import load_env  # noqa: E402
from pydantic_ai import ConcurrencyLimiter, ToolOutput  # noqa: E402
from pydantic_ai.messages import ToolCallPart  # noqa: E402
from sbx_backend import SbxBackend  # noqa: E402

from turn import Closed, conversation, turn  # noqa: E402

PLAN, WORKER, CHANGE, STITCH = ((HERE / f'{name}-prompt.txt').read_text() for name in ('plan', 'worker', 'change', 'stitch'))
KEPT = 6000
"""Characters of a command's output that are kept: its end."""
NOT_SOURCE = ':!.pydantic-ai-harness'


class Area(BaseModel):
    id: str = Field(pattern=r'^[a-z][a-z0-9-]*$', description='Short, lower case: `config`, `engine`.')
    title: str
    build: str = Field(description='What to build: the packages, what they are for, the clauses of SPEC.md the area carries.')
    needs: list[str] = Field(default_factory=list, description='The ids of the areas that must be merged before this one can start.')


class Plan(BaseModel):
    """The plan is complete."""

    plan: str = Field(description='PLAN.md, whole.')
    areas: list[Area]
    check: list[str] = Field(description='The shell commands every hand-in must pass, run from the root of the repository with the hand-in merged.')

    def faults(self) -> str | None:
        """Why the plan cannot be run as written, or `None`."""
        ids = [area.id for area in self.areas]
        said = []
        if not self.areas or not self.check or not self.plan.strip():
            said.append('A plan needs its text, at least one area, and at least one check command.')
        if len(set(ids)) != len(ids):
            said.append('Two areas have the same id.')
        said += [f'Area {area.id} needs {need}, which is not an area.' for area in self.areas for need in area.needs if need not in ids]
        ended: set[str] = set()
        while True:
            more = {area.id for area in self.areas if area.id not in ended and all(need in ended or need not in ids for need in area.needs)}
            if not more:
                break
            ended |= more
        if not said and len(ended) != len(ids):
            said.append(f"These areas need each other in a circle and could never start: {', '.join(sorted(set(ids) - ended))}.")
        return '\n'.join(said) or None


class Decision(BaseModel):
    """Your answer to the agent that asked for a change."""

    approved: bool
    reply: str = Field(description='For the agent that asked, short: what it may do, or what it should do instead.')
    amendment: str = Field(default='', description='If approved: the text added to PLAN.md, for every agent. Empty if PLAN.md needs no change.')
    check: list[str] | None = Field(default=None, description='Only if the check commands themselves must change: all of them, as they should now be.')


class Stitched(BaseModel):
    """The parts are one program, and the tests of the whole pass."""

    summary: str = Field(description='What you wired, changed and tested, in a few sentences.')


class Done(BaseModel):
    """Your area is built and tested. The program merges and checks it now."""

    summary: str = Field(description='What you built, in a sentence or two.')


class ProposeChange(BaseModel):
    """An interface or a rule of PLAN.md cannot hold, or lacks something you need. The lead will decide; then you go on."""

    change: str = Field(description='What should change in PLAN.md, exactly: the signature, the type, the rule.')
    why: str = Field(description='Why the plan as written does not work for your area.')


OF_THE_LEAD = [ToolOutput(Plan, name='plan'), ToolOutput(Decision, name='decision'), ToolOutput(Stitched, name='stitched')]
OF_AN_AGENT = [ToolOutput(Done, name='done'), ToolOutput(ProposeChange, name='propose_change')]
CALLED = {Plan: 'plan', Decision: 'decision', Stitched: 'stitched'}


def git(*argv: str, cwd: Path) -> subprocess.CompletedProcess:
    """A git command that may fail, as a merge does."""
    return subprocess.run((*GIT, *argv), cwd=cwd, capture_output=True, text=True)


def clone(source: Path, directory: Path) -> None:
    """`source` as last committed, in `directory`, as a repository an agent can commit and merge in."""
    directory.mkdir(parents=True, exist_ok=True)
    sh('git', 'init', '-q', cwd=directory)
    sh('git', 'config', 'user.name', 'harness', cwd=directory)
    sh('git', 'config', 'user.email', 'harness@localhost', cwd=directory)
    sh('git', 'fetch', '-q', str(source), 'HEAD', cwd=directory)
    sh('git', 'reset', '-q', '--hard', 'FETCH_HEAD', cwd=directory)


def commit_work(directory: Path, message: str, keep: tuple[str, ...] = ()) -> None:
    """Everything in `directory` committed, but the harness's own files; `keep` are put back as they were first."""
    for path in keep:
        git('checkout', 'HEAD', '--', path, cwd=directory)
    sh(*GIT, 'add', '-A', '--', '.', NOT_SOURCE, cwd=directory)
    sh(*GIT, 'commit', '-qm', message, '--allow-empty', cwd=directory)


class Team:
    """One run. `_backend` and `sandboxes` are what a test replaces."""

    def __init__(self, *, run: str, archive: Path, spec: str, planner: str, worker: str, sandboxes: Any, say=print,
                 rounds: int = 2, worker_requests: int | None = 120, lead_requests: int | None = 200, streams: int = 0,
                 thinking: int = 0, seconds: float = 300.0, lead_effort: str = '', lead_thinking: int = 0) -> None:
        self.run, self.archive, self.spec, self.planner, self.worker, self.sandboxes = run, archive, spec, planner, worker, sandboxes
        self.rounds, self.worker_requests, self.lead_requests, self.thinking, self.seconds = rounds, worker_requests, lead_requests, thinking, seconds
        self.lead_effort, self.lead_thinking = lead_effort, lead_thinking
        self.streams = ConcurrencyLimiter(max_running=streams, name='workers') if streams else None
        self.repo = archive / 'repo'
        self.began = time.time()
        self.say = lambda text: say(f'{time.time() - self.began:>7.1f} s  {text}', flush=True)
        self.history: list | None = None
        """The lead's conversation so far."""
        self.merging, self.asking = asyncio.Lock(), asyncio.Lock()
        """Merges go one at a time, and so do the lead's turns."""
        self.plan: Plan | None = None
        self.check: list[str] = []
        self.amendments: list[tuple[str, str]] = []
        """(the area that asked, the text), in the order they were approved."""
        self.checks = 0
        self.work_root = archive / 'work'
        """Where each area's working copy is; an earlier run's, when its stitching is done again here."""
        self.record: dict = {'run': run, 'planner': planner, 'worker': worker, 'lead_effort': lead_effort or None,
                             'lead_thinking': lead_thinking or None, 'areas': {}, 'changes': []}

    def name(self, sandbox: str) -> str:
        """The run's sandbox called `sandbox`: `check`, `lead`, or an area's id."""
        return f'{self.run}-{sandbox}'

    def _backend(self, sandbox: str, directory: Path) -> Any:
        return SbxBackend(self.name(sandbox), working_dir=str(directory))

    async def into(self, sandbox: str, directory: Path) -> None:
        """`directory` as the program has it is what the sandbox works on. Under sbx it is mounted there, so there
        is nothing to do; a cage that shares no files with this machine copies it in (`team_kube.py`)."""

    async def out_of(self, sandbox: str, directory: Path) -> None:
        """`directory` as the sandbox left it is what the program reads. Nothing to do under sbx."""

    def save(self) -> None:
        (self.archive / 'team.json').write_text(json.dumps(self.record, indent=1))

    # The lead

    async def _lead(self, name: str, prompt: str, expected: type, *, backend: Any = None, accept=None, deadline: float, requests: int | None):
        async def of_the_kind_asked(result: Any) -> str | None:
            if not isinstance(result, expected):
                return f'Call `{CALLED[expected]}` here.'
            return await accept(result) if accept else None

        ended = await turn(sessions=self.archive / 'lead', run=self.run, name=name, conversation='lead', prompt=prompt, history=self.history,
                           backend=backend, model=self.planner, results=OF_THE_LEAD, accept=of_the_kind_asked, deadline=deadline, requests=requests,
                           thinking=self.lead_thinking, effort=self.lead_effort)
        if ended.record['status'] == 'success':
            self.history = ended.messages
        return ended

    async def make_plan(self, deadline: float) -> bool:
        async def accept(plan: Plan) -> str | None:
            return plan.faults()

        ended = await self._lead('plan', PLAN.replace('{spec}', self.spec), Plan, accept=accept, deadline=deadline, requests=20)
        self.record['plan'] = ended.record
        if ended.record['status'] != 'success':
            return False
        self._adopt(ended.result, f"{ended.record['requests']} requests")
        return True

    def take_plan(self, earlier: Path) -> None:
        """The plan of an earlier run in place of a new one, with the lead's conversation as it stood when it gave
        it: the same plan built again, by other agents. `earlier` is that run's archive, or a copy of it with the lead's
        conversation under `sessions/lead/`."""
        messages = next(path for path in (earlier / 'lead' / 'plan.messages.json', earlier / 'sessions' / 'lead' / 'plan.messages.json') if path.is_file())
        self.history = conversation(messages)
        given = [part for message in self.history for part in message.parts if isinstance(part, ToolCallPart) and part.tool_name == 'plan']
        self.record['plan'] = {'from': str(earlier)}
        self._adopt(Plan.model_validate(given[-1].args_as_dict()), f'taken from {earlier.name}')

    def take_over(self, earlier: Path) -> None:
        """An earlier run from where its areas ended, to do its stitching again: its plan, its areas as they were
        merged, and the lead's conversation as it stood before the stitching began. For a run whose stitching was
        lost to a fault that was not the lead's, as a model service that stops answering. What the lead had done of
        its stitching is left behind, with its archive."""
        old = json.loads((earlier / 'team.json').read_text())
        turns = sorted([earlier / 'lead' / 'plan.messages.json', *(earlier / 'lead').glob('change-*.messages.json')], key=lambda path: path.stat().st_mtime)
        self.history = conversation(turns[-1])
        given = [part for message in conversation(turns[0]) for part in message.parts if isinstance(part, ToolCallPart) and part.tool_name == 'plan']
        self.plan = Plan.model_validate(given[-1].args_as_dict())
        self.check = json.loads((earlier / 'areas.json').read_text())['check']
        self._write_areas()
        self.record |= {key: old[key] for key in ('plan', 'areas', 'changes', 'seconds_planning', 'seconds_areas') if key in old}
        self.record['stitching_again_for'] = str(earlier)
        self.work_root = earlier / 'work'
        shutil.rmtree(self.repo, ignore_errors=True)
        sh('git', 'clone', '-q', str(earlier / 'repo'), str(self.repo))
        left = git('log', '--format=%H', '--grep=^the whole: ', '-1', cwd=self.repo).stdout.strip()
        if left:  # the earlier lead's unfinished work is not part of the areas' repository
            sh('git', 'reset', '-q', '--hard', f'{left}^', cwd=self.repo)
        self.say(f'taken over from {earlier.name}: {len(self.plan.areas)} areas, the repository as they left it')

    def _adopt(self, plan: Plan, how: str) -> None:
        self.plan, self.check = plan, list(plan.check)
        (self.repo / 'PLAN.md').write_text(plan.plan.rstrip('\n') + '\n')
        self._write_areas()
        commit(self.repo, 'plan')
        self.say(f"the plan: {len(plan.areas)} areas ({', '.join(a.id for a in plan.areas)}), {how}")

    def _write_areas(self) -> None:
        (self.archive / 'areas.json').write_text(json.dumps({'areas': [a.model_dump() for a in self.plan.areas], 'check': self.check}, indent=1))

    async def ask(self, area: Area, proposal: ProposeChange, deadline: float) -> str:
        """The lead's decision on a change an agent asks for, as the agent is told it."""
        async with self.asking:
            number = len(self.record['changes']) + 1
            self.say(f'{area.id} asks the lead for a change')
            ended = await self._lead(f'change-{number:02d}-{area.id}', CHANGE.replace('{id}', area.id).replace('{change}', proposal.change)
                                     .replace('{why}', proposal.why), Decision, deadline=deadline, requests=10)
            kept = {'area': area.id, 'at': round(time.time() - self.began, 1), 'change': proposal.change, 'why': proposal.why, 'turn': ended.record}
            self.record['changes'].append(kept)
            if ended.record['status'] != 'success':
                self.save()
                return 'The lead could not be asked. Go on within the plan as it is, and say in your summary what you could not do.'
            decision: Decision = ended.result
            kept |= decision.model_dump()
            if decision.approved and (decision.amendment.strip() or decision.check):
                async with self.merging:
                    if decision.amendment.strip():
                        text = (self.repo / 'PLAN.md').read_text()
                        if '\n## Amendments\n' not in text:
                            text += '\n## Amendments\n'
                        (self.repo / 'PLAN.md').write_text(f'{text}\n{len(self.amendments) + 1}. (asked by {area.id}) {decision.amendment.strip()}\n')
                        self.amendments.append((area.id, decision.amendment.strip()))
                    if decision.check:
                        self.check = list(decision.check)
                        self._write_areas()
                    commit(self.repo, f'plan: amended for {area.id}')
            self.save()
            self.say(f"the lead {'approved' if decision.approved else 'refused'} the change {area.id} asked for")
            return (f"The lead {'approved' if decision.approved else 'refused'} the change.\n\n{decision.reply}"
                    + (f'\n\nAdded to PLAN.md:\n\n{decision.amendment.strip()}' if decision.approved and decision.amendment.strip() else '')
                    + ('\n\nThe check commands are now:\n\n' + '\n'.join(decision.check) if decision.approved and decision.check else '')
                    + '\n\nGo on.')

    # Merging and checking

    async def run_check(self, sandbox: str, directory: Path) -> list[dict]:
        backend, results = self._backend(sandbox, directory), []
        for command in self.check:
            started = time.monotonic()
            try:
                done = await backend.run(['sh', '-c', command], timeout=self.seconds)
                code, output = done.exit_code, done.stdout + done.stderr
            except Exception as error:  # noqa: BLE001 - a timeout, or a command the sandbox could not run
                code, output = None, f'{type(error).__name__}: {error}'
            results.append({'command': command, 'exit': code, 'seconds': round(time.monotonic() - started, 1), 'output': output[-KEPT:]})
        return results

    async def hand_in(self, who: str, directory: Path, message: str) -> tuple[bool, str]:
        """What is in `directory`, committed there, merged with the repository and checked. If it passes, it is the
        repository. Returns whether it did, and what to tell its author if not."""
        async with self.merging:
            self.checks += 1
            name = f'{self.checks:03d}-{who}'
            commit_work(directory, message, keep=('SPEC.md',) if who == 'lead' else ('SPEC.md', 'PLAN.md'))
            candidate = self.archive / 'check' / name
            clone(self.repo, candidate)
            sh('git', 'fetch', '-q', str(directory), 'HEAD', cwd=candidate)
            merged = git('merge', '-q', '--no-edit', 'FETCH_HEAD', cwd=candidate)
            if not merged.returncode:
                await self.into('check', candidate)
            kept: dict = {'who': who, 'at': round(time.time() - self.began, 1)}
            if merged.returncode:
                conflicts = git('diff', '--name-only', '--diff-filter=U', cwd=candidate).stdout.split()
                sh('git', 'fetch', '-q', str(self.repo), '+HEAD:refs/heads/merged-so-far', cwd=directory)
                ok, feedback = False, ('Your work does not merge with what the others have handed in since you started. In conflict:\n\n'
                                       + '\n'.join(conflicts or [merged.stdout + merged.stderr])
                                       + '\n\nTheir work is in your repository as the branch `merged-so-far`. Run `git merge merged-so-far`, '
                                         'settle the conflicts keeping what both sides need, commit, and call `done` again.')
                kept |= {'ok': False, 'conflicts': conflicts}
            else:
                results = await self.run_check('check', candidate)
                ok = bool(results) and all(r['exit'] == 0 for r in results)
                feedback = '\n\n'.join(f"$ {r['command']}\nexit status: {r['exit'] if r['exit'] is not None else 'none, it did not end'}\n{r['output']}"
                                       for r in results if r['exit'] != 0)
                kept |= {'ok': ok, 'commands': results}
                if ok:
                    sh('git', 'fetch', '-q', str(candidate), 'HEAD', cwd=self.repo)
                    sh('git', 'merge', '-q', '--ff-only', 'FETCH_HEAD', cwd=self.repo)
            (self.archive / 'checks').mkdir(exist_ok=True)
            (self.archive / 'checks' / f'{name}.json').write_text(json.dumps(kept, indent=1))
            shutil.rmtree(candidate, ignore_errors=True)
            return ok, feedback

    # An area

    async def build_area(self, area: Area, ended: dict[str, asyncio.Event], deadline: float) -> None:
        state = self.record['areas'][area.id] = {'title': area.title, 'state': 'waiting', 'hand_ins': 0, 'asked': 0}
        try:
            await asyncio.gather(*(ended[need].wait() for need in area.needs))
            directory = self.archive / 'work' / area.id
            clone(self.repo, directory)
            await self.into(area.id, directory)
            seen, failed = len(self.amendments), 0
            state |= {'state': 'working', 'started': round(time.time() - self.began, 1)}
            self.say(f'{area.id} working')

            async def accept(result: Done | ProposeChange) -> str | None:
                nonlocal seen, failed
                if isinstance(result, ProposeChange):
                    state['asked'] += 1
                    return await self.ask(area, result, deadline)
                new, seen = [text for by, text in self.amendments[seen:] if by != area.id], len(self.amendments)
                if new:
                    return ('The lead amended PLAN.md while you worked:\n\n' + '\n\n'.join(new)
                            + '\n\nIf this touches your area, bring your work in line with it. Then call `done` again.')
                state['hand_ins'] += 1
                self.say(f'{area.id} hands in')
                await self.out_of(area.id, directory)
                ok, feedback = await self.hand_in(area.id, directory, f'{area.id}: {area.title}')
                if ok:
                    return None
                await self.into(area.id, directory)  # with what the hand-in left in its git directory
                failed += 1
                if failed > self.rounds:
                    raise Closed(feedback)
                return f'Your hand-in was not merged.\n\n{feedback}\n\nMend it and call `done` again.'

            prompt = (WORKER.replace('{check}', '\n'.join(f'    {command}' for command in self.check))
                      .replace('{area}', area.model_dump_json(indent=1)))
            turned = await turn(sessions=self.archive / 'areas' / area.id, run=self.run, name=area.id, conversation=area.id, prompt=prompt,
                                history=None, backend=self._backend(area.id, directory), model=self.worker, results=OF_AN_AGENT,
                                accept=accept, deadline=deadline, requests=self.worker_requests, limiter=self.streams, thinking=self.thinking)
            state['session'] = turned.record
            merged = turned.record['status'] == 'success'
            if not merged and turned.record['status'] != 'closed':  # it stopped without saying it was done: its work may pass all the same
                state['hand_ins'] += 1
                await self.out_of(area.id, directory)
                merged, _ = await self.hand_in(area.id, directory, f'{area.id}: {area.title}')
            state['state'] = 'merged' if merged else 'not merged'
        except Exception as error:  # noqa: BLE001 - one area failing must not end the others
            state |= {'state': 'not merged', 'error': f'{type(error).__name__}: {error}'}
        finally:
            state['ended'] = round(time.time() - self.began, 1)
            self.say(f"{area.id} {state['state']}")
            self.save()
            ended[area.id].set()

    async def build_areas(self, deadline: float) -> None:
        ended = {area.id: asyncio.Event() for area in self.plan.areas}
        await asyncio.gather(*(self.build_area(area, ended, deadline) for area in self.plan.areas))

    # The whole

    async def stitch(self, deadline: float) -> bool:
        place = self.archive / 'lead-work'
        directory = place / 'repo'
        clone(self.repo, directory)
        lines = []
        for area in self.plan.areas:
            state = self.record['areas'][area.id]
            if state['state'] == 'merged':
                lines.append(f'- {area.id}: merged.')
                continue
            work = self.work_root / area.id
            if (work / '.git').is_dir():
                beside = place / 'unmerged' / area.id
                beside.mkdir(parents=True, exist_ok=True)
                commit_work(work, f'{area.id}: as it was left')
                subprocess.run(f'git -C "{work}" archive HEAD | tar -x -C "{beside}"', shell=True, check=True)
                lines.append(f'- {area.id}: NOT merged; it never passed the check. What its agent left is in ../unmerged/{area.id}/, '
                             'outside the repository. Take from it what is right and finish the area.')
            else:
                lines.append(f'- {area.id}: NOT built; an area it needs never ended. It is yours to build.')
        state_text = 'The areas:\n\n' + '\n'.join(lines)
        await self.into('lead', directory)
        for beside in sorted((place / 'unmerged').glob('*')):
            await self.into('lead', beside)
        failed = 0
        last: list = []

        async def accept(result: Stitched) -> str | None:
            nonlocal failed
            self.say('the lead hands in the whole')
            await self.out_of('lead', directory)
            ok, feedback = await self.hand_in('lead', directory, 'the whole: wired and tested')
            if ok:
                return None
            await self.into('lead', directory)
            failed += 1
            last[:] = [feedback]
            if failed > self.rounds:
                raise Closed(feedback)
            return f'The check does not pass on what you have.\n\n{feedback}\n\nMend it and call `stitched` again.'

        self.say('every area has ended: the lead puts the whole together')
        prompt = STITCH.replace('{state}', state_text).replace('{check}', '\n'.join(f'    {command}' for command in self.check))
        ended = await self._lead('stitch', prompt, Stitched, backend=self._backend('lead', directory), accept=accept,
                                 deadline=deadline, requests=self.lead_requests)
        ok = ended.record['status'] == 'success'
        self.record['stitch'] = ended.record | {'hand_ins_failed': failed, 'summary': ended.result.summary if ok else None}
        if not ok:  # what the lead left is still the build: it is kept, though the check does not pass on it
            try:
                await self.out_of('lead', directory)
            except Exception:  # noqa: BLE001 - a sandbox that is gone leaves what was last copied out
                pass
            commit_work(directory, 'the whole: as the lead left it', keep=('SPEC.md',))
            sh('git', 'fetch', '-q', str(directory), 'HEAD', cwd=self.repo)
            if git('merge', '-q', '--no-edit', 'FETCH_HEAD', cwd=self.repo).returncode:
                git('merge', '--abort', cwd=self.repo)
        return ok


async def main(spec: Path) -> tuple[Path, bool]:
    asyncio.get_running_loop().add_signal_handler(signal.SIGTERM, asyncio.current_task().cancel)  # so that the sandboxes are removed
    run = new_run('team').lower()  # a pod's name has no capitals
    archive = Path(setting('TEAMS', str(Path.home() / 'heatctl-teams'))) / run
    repo = archive / 'repo'
    again = Path(setting('STITCH_FROM', '')).expanduser() if setting('STITCH_FROM', '') else None
    repo.mkdir(parents=True)
    if not again:
        shutil.copy2(spec, repo / 'SPEC.md')
        sh('git', 'init', '-q', cwd=repo)
        commit(repo, 'spec')
    cage = setting('CAGE', 'sbx')
    if cage == 'kube':  # Kata pods on the cluster in place of sbx sandboxes on this machine
        from team_kube import KubeSandboxes as Sandboxes_, KubeTeam as Team_
    else:
        Sandboxes_, Team_ = Sandboxes, Team
    sandboxes = Sandboxes_(archive)
    earlier = Path(setting('PLAN_FROM', '')).expanduser() if setting('PLAN_FROM', '') else None
    team = Team_(run=run, archive=archive, spec=spec.read_text(), planner=setting('PLANNER', 'claude-opus-5-5'),
                worker=setting('WORKER', 's256/splash/qwen4-35b-a3b'), sandboxes=sandboxes, rounds=setting('ROUNDS', 2),
                worker_requests=setting('WORKER_REQUESTS', 120), lead_requests=setting('LEAD_REQUESTS', 200),
                streams=setting('WORKER_STREAMS', 4), thinking=setting('WORKER_THINKING', 32768), seconds=setting('COMMAND_SECONDS', 600.0),
                lead_effort=setting('LEAD_EFFORT', ''), lead_thinking=setting('LEAD_THINKING', 0))
    only = bool(setting('PLAN_ONLY', 0))
    print(f"run {run}, lead {team.planner}, {'the plan only' if only else f'agents {team.worker}'}, cage {cage}: {archive}", flush=True)
    record, ok = team.record, False
    record['cage'] = cage
    try:
        if not only:
            await sandboxes.preflight()
            shared = asyncio.gather(sandboxes.prepare('check', team.name('check'), archive / 'check'),
                                    sandboxes.prepare('lead', team.name('lead'), archive / 'lead-work'))  # made while the lead plans
        if again:
            team.take_over(again)
        elif earlier:
            team.take_plan(earlier)
        planned = bool(again or earlier) or await team.make_plan(time.time() + setting('PLAN_TIMEOUT', 1800.0))
        if not again:
            record['seconds_planning'] = round(time.time() - team.began, 1)
        if only:
            ok = planned
        else:
            await shared
        if planned and not only and not again:
            await asyncio.gather(*(sandboxes.prepare(f'area-{area.id}', team.name(area.id), archive / 'work' / area.id) for area in team.plan.areas))
            await team.build_areas(time.time() + setting('BUILD_TIMEOUT', 3600.0))
            record['seconds_areas'] = round(time.time() - team.began - record['seconds_planning'], 1)
        if planned and not only:
            stitching = time.time()
            ok = await team.stitch(time.time() + setting('STITCH_TIMEOUT', 2400.0))
            record['seconds_stitching'] = round(time.time() - stitching, 1)
    finally:
        await sandboxes.remove_all()
        record |= {'ok': ok, 'seconds_in_all': round(time.time() - team.began, 1), 'cost_usd_by_the_proxy': spend(run)}
        team.save()
    return archive, ok


if __name__ == '__main__':
    load_env()
    where, ok = None, False
    try:
        where, ok = asyncio.run(main(Path(sys.argv[1]) if len(sys.argv) > 1 else HERE.parent.parent / 'spec' / 'SPEC.md'))
    except asyncio.CancelledError:
        print('stopped', flush=True)
    print(f'done, status {0 if ok else 1}: {where}', flush=True)
    sys.exit(0 if ok else 1)
