"""Compare the real range schedulers offline with identical delayed curl responses."""
import hashlib
import json
from pathlib import Path
import subprocess
import tempfile
from threading import Lock
from time import monotonic, sleep
from types import ModuleType
from unittest.mock import patch


ROOT = Path(__file__).resolve().parents[2]
BASE = '0588912fa45de263efbb9c6e04d10a6167f19989'
BLOCK = 1024 * 1024
BODY = b''.join(bytes([index]) * BLOCK for index in range(7))
DIGEST = hashlib.sha256(BODY).hexdigest()


def trial(module, first_ms, other_ms):
    release = module.Release('v26.10', len(BODY), DIGEST)
    lock = Lock()
    requests = []
    active = peak = 0

    def fetch(cmd, **kwargs):
        nonlocal active, peak
        start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
        with lock:
            requests.append((start, end))
            active += 1
            peak = max(peak, active)
        sleep((first_ms if start == 0 else other_ms) / 1000)
        with lock:
            active -= 1
        headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{len(BODY)}\r\n\r\n'
        return subprocess.CompletedProcess(cmd, 0, headers.encode() + BODY[start:end + 1])

    with tempfile.TemporaryDirectory() as root, \
            patch.object(module, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
            patch.object(subprocess, 'run', side_effect=fetch):
        started = monotonic()
        staged = module.download(release, root)
        elapsed = round((monotonic() - started) * 1000)
        if staged.read_bytes() != BODY or sorted(requests) != [(i, i + BLOCK - 1) for i in range(0, len(BODY), BLOCK)]:
            raise ValueError('Unexpected bytes or ranges')
    return dict(elapsedMs=elapsed, requests=len(requests), peak=peak, removed=not Path(root).exists())


def run():
    sources = {'26.10': subprocess.check_output(['git', 'show', BASE + ':updater.py'], cwd=ROOT),
               'current': (ROOT / 'updater.py').read_bytes()}
    versions = []
    for name, source in sources.items():
        module = ModuleType(name)
        exec(compile(source, 'updater.py', 'exec'), vars(module))
        versions.append(module)
    failed = False
    for first, other in [(80, 80), (1000, 1000), (8000, 1000)]:
        for pair in range(1, 4):
            for module in reversed(versions) if pair == 2 else versions:
                row = dict(pair=pair, version=module.__name__, firstMs=first, otherMs=other)
                try:
                    row.update(trial(module, first, other))
                except Exception as error:
                    row['error'] = type(error).__name__
                    failed = True
                print(json.dumps(row), flush=True)
    if failed:
        raise SystemExit(1)


if __name__ == '__main__':
    run()
