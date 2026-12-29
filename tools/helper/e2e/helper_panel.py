"""Read the real panel's view of a disposable GitHub-hosted Windows installation."""
import os
from pathlib import Path
import sys

if os.environ.get('RUNNER_ENVIRONMENT') != 'github-hosted' or os.environ.get('GITHUB_ACTIONS') != 'true':
    raise RuntimeError('Requires a GitHub-hosted runner')

sys.path.insert(0, str(Path(__file__).resolve().parents[3]))
import desktop

if not desktop.DATA.samefile(os.environ['RM_DATA_DIR']):
    raise RuntimeError('Panel and helper must use the same isolated directory')
if not desktop.DATA.resolve().is_relative_to(Path(os.environ['RUNNER_TEMP']).resolve()):
    raise RuntimeError('Expected a temporary installation')
print(desktop.helper_state(), desktop.installed())
