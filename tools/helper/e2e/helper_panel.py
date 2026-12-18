"""Read the real panel's view of a disposable Windows helper installation."""
import os
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parents[3]))
import desktop

if not desktop.DATA.samefile(os.environ['RM_DATA_DIR']):
    raise RuntimeError('panel and helper must use the same test directory')

state = 'live' if desktop.running() else 'busy' if desktop._session_busy() else 'stopped'
print(state, desktop.installed())
