"""Real OS primitives on Windows only; no Clash Party, network or actual probes."""
import os
import subprocess
import sys
import threading
import uuid
from pathlib import Path

import pytest

pytestmark = pytest.mark.skipif(sys.platform != 'win32', reason='requires native Windows')


def test_named_mutex_excludes_another_process():
    from routemind.probe.guard import ProbeGuardError, active_probe

    env = dict(os.environ)
    src = str(Path(__file__).resolve().parents[1] / 'src')
    env['PYTHONPATH'] = src + os.pathsep + env.get('PYTHONPATH', '')
    child = subprocess.Popen(
        [sys.executable, '-u', '-c',
         ('from routemind.probe.guard import active_probe\n'
         'import sys\n'
         'with active_probe():\n'
         ' print("ready", flush=True)\n'
         ' sys.stdin.readline()\n')],
        stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, env=env,
    )
    assert child.stdout is not None and child.stdin is not None
    ready = threading.Event()
    output = []

    def read_ready():
        output.append(child.stdout.readline().strip())
        ready.set()

    thread = threading.Thread(target=read_ready, daemon=True)
    thread.start()
    try:
        assert ready.wait(15), 'child did not signal readiness'
        assert output == ['ready'], 'child could not acquire the Windows mutex'
        with pytest.raises(ProbeGuardError, match='正在运行'), active_probe():
            pytest.fail('a second process must not acquire the lock')
        child.stdin.write('\n')
        child.stdin.flush()
        assert child.wait(timeout=15) == 0
        with active_probe():
            pass
    finally:
        if child.poll() is None:
            child.kill()
            child.wait(timeout=15)
        for stream in (child.stdin, child.stdout, child.stderr):
            if stream is not None:
                stream.close()


def test_named_pipe_real_round_trip(monkeypatch):
    import pywintypes
    import win32file
    import win32pipe

    from routemind.adapter import pipe

    path = rf'\\.\pipe\RouteMind-test-{uuid.uuid4().hex}'
    ready = threading.Event()
    errors = []
    received = []

    def server():
        handle = None
        try:
            handle = win32pipe.CreateNamedPipe(
                path, win32pipe.PIPE_ACCESS_DUPLEX,
                win32pipe.PIPE_TYPE_BYTE | win32pipe.PIPE_READMODE_BYTE | win32pipe.PIPE_WAIT,
                1, 65536, 65536, 0, None,
            )
            ready.set()
            try:
                win32pipe.ConnectNamedPipe(handle, None)
            except pywintypes.error as exc:
                if exc.winerror != 535:  # Client connected before ConnectNamedPipe.
                    raise
            _, request = win32file.ReadFile(handle, 4096)
            received.append(bytes(request))
            win32file.WriteFile(handle, b'HTTP/1.0 200 OK\r\nContent-Length: 2\r\n\r\n{}')
            win32file.FlushFileBuffers(handle)
        except Exception as exc:  # noqa: BLE001 - surface errors from the server thread
            errors.append(exc)
            ready.set()
        finally:
            if handle is not None:
                handle.Close()

    thread = threading.Thread(target=server, daemon=True)
    thread.start()
    assert ready.wait(15), 'test pipe was not created'
    assert not errors
    monkeypatch.setattr(pipe, 'discover_pipe', lambda: path)
    try:
        assert pipe.get('/version', timeout=5) == (200, b'{}')
    finally:
        thread.join(timeout=10)
    assert not thread.is_alive()
    assert not errors
    assert received == [b'GET /version HTTP/1.0\r\nHost: localhost\r\nConnection: close\r\n\r\n']
