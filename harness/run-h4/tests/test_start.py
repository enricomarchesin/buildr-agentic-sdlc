"""start.sh runs build.sh in a session of its own, so stopping what started it does not stop the run."""

from __future__ import annotations

import os
import shutil
import subprocess
import time
from pathlib import Path

HERE = Path(__file__).resolve().parent.parent


def test_the_build_runs_in_its_own_session_and_outlives_its_starter(tmp_path):
    shutil.copy(HERE / 'start.sh', tmp_path / 'start.sh')
    marks = tmp_path / 'marks'
    (tmp_path / 'build.sh').write_text(f'#!/bin/sh\necho "$$ $(ps -o sess= -p $$ 2>/dev/null || echo x)" > {marks}\nsleep 2\necho done >> {marks}\n')
    log = tmp_path / 'start.log'
    starter = subprocess.Popen(['sh', str(tmp_path / 'start.sh')], env={**os.environ, 'HEATCTL_START_LOG': str(log)},
                               stdout=subprocess.PIPE, text=True, start_new_session=True)
    out, _ = starter.communicate(timeout=10)
    assert out.startswith('started: process ') and str(log) in out
    for _ in range(50):
        if marks.exists():
            break
        time.sleep(0.1)
    build_pid = int(marks.read_text().split()[0])
    assert os.getsid(build_pid) == build_pid, 'the build leads a session of its own'
    assert os.getsid(build_pid) != os.getsid(0), 'not the session of whatever started it'
    for _ in range(50):
        if 'done' in marks.read_text():
            break
        time.sleep(0.1)
    assert 'done' in marks.read_text(), 'it ran to the end after its starter had exited'
