"""The modules under test are the files beside this directory, and H4's, which they build on."""

import sys
from pathlib import Path

HERE = Path(__file__).resolve().parent.parent
if str(HERE) not in sys.path:
    sys.path.insert(0, str(HERE))

import base  # noqa: E402, F401 - puts H4 on the path
