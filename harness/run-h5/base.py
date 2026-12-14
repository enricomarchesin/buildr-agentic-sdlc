"""What a team's run stands on: where H4 is, the settings, git, what the proxy charged, and the sandboxes.

Imported first by the other modules here: it puts `harness/run-h4` on the path, whose agent, models and sessions a
team's turns are made of (`turn.py`).
"""

from __future__ import annotations

import asyncio
import json
import os
import shlex
import subprocess
import sys
import time
import urllib.request
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent
RUN_H4 = Path(os.environ.get('HEATCTL_RUN_H4') or HERE.parent / 'run-h4')
CLUSTER = HERE.parent / 'cluster'
sys.path[:0] = [str(RUN_H4), str(HERE)]

GIT = ('git', '-c', 'user.name=harness', '-c', 'user.email=harness@localhost')
SPEND_KEY = '/usr/bin/security find-generic-password -s heatctl-spend -w'
"""The command that prints the key that reads the proxy's spend, unless `HEATCTL_SPEND_KEY_COMMAND` names another."""


def setting(name: str, default: Any) -> Any:
    return type(default)(os.environ.get(f'HEATCTL_{name}') or default)


def sh(*argv: str, cwd: Path | None = None) -> str:
    return subprocess.run(argv, cwd=cwd, check=True, capture_output=True, text=True).stdout


def new_run(kind: str) -> str:
    return f"{kind}-{time.strftime('%Y%m%dT%H%M%SZ', time.gmtime())}-{os.urandom(2).hex()}"


def commit(repo: Path, message: str) -> None:
    sh(*GIT, 'add', '-A', cwd=repo)
    sh(*GIT, 'commit', '-qm', message, '--allow-empty', cwd=repo)


def spend(run: str) -> float | None:
    """What the proxy charged for the run, by its tag; `None` if it cannot be read."""
    try:
        key = sh(*shlex.split(os.environ.get('HEATCTL_SPEND_KEY_COMMAND') or SPEND_KEY)).strip()
        day = 86400
        start, end = (time.strftime('%Y-%m-%d', time.gmtime(time.time() + shift)) for shift in (-day, 2 * day))
        request = urllib.request.Request(f"{os.environ['HEATCTL_MODEL_URL'].rstrip('/')}/spend/tags?start_date={start}&end_date={end}",
                                         headers={'Authorization': f'Bearer {key}'})
        tags = json.load(urllib.request.urlopen(request, timeout=15))
        return next((round(tag['total_spend'], 4) for tag in tags if tag['individual_request_tag'] == f'run={run}'), None)
    except Exception:  # noqa: BLE001 - the cost is a note in the record, not a reason to fail a run
        return None


class Sandboxes:
    """H4's cage, one sandbox at a time (`sandbox.sh`), and the list of those a run made, so that all are removed."""

    script = 'sandbox.sh'

    def __init__(self, archive: Path) -> None:
        self.archive = archive
        self.made: list[str] = []

    async def _call(self, *argv: object) -> None:
        process = await asyncio.create_subprocess_exec('sh', str(HERE / self.script), *map(str, argv),
                                                       stdout=asyncio.subprocess.PIPE, stderr=asyncio.subprocess.STDOUT)
        output, _ = await process.communicate()
        if process.returncode:
            raise RuntimeError(f"{self.script} {argv[0]} {' '.join(map(str, argv[2:4]))}: {output.decode(errors='replace').strip()[-600:]}")

    async def preflight(self) -> None:
        await self._call('preflight', self.archive)

    async def prepare(self, label: str, name: str, workspace: Path) -> None:
        workspace.mkdir(parents=True, exist_ok=True)
        self.made.append(name)
        with (self.archive / 'sandboxes.txt').open('a') as listed:
            listed.write(name + '\n')
        await self._call('prepare', self.archive, label, name, workspace)

    async def remove(self, *names: str) -> None:
        mine = [name for name in names if name in self.made]
        if mine:
            await self._call('remove', self.archive, *mine)
            self.made = [name for name in self.made if name not in mine]

    async def remove_all(self) -> None:
        await self.remove(*self.made)
