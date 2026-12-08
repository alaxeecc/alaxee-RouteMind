#!/usr/bin/env python3
"""Zero-install root launcher for ALAXEE RouteMind.

Allows running `python routemind.py ...` directly from the repository root on Windows,
macOS, or Linux without manually configuring `PYTHONPATH=src` or `pip install -e .`.
"""

from __future__ import annotations

import sys
from pathlib import Path

_SRC_DIR = Path(__file__).resolve().parent / "src"
if str(_SRC_DIR) not in sys.path:
    sys.path.insert(0, str(_SRC_DIR))

from routemind.cli import main  # noqa: E402

if __name__ == "__main__":
    raise SystemExit(main())
