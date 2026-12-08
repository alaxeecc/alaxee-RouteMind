"""Simulated Win32 responses; these do not replace real Windows failure testing."""
import sys
from types import SimpleNamespace

import pytest

from routemind.adapter import pipe


class WinError(Exception):
    def __init__(self, code):
        self.winerror = code


class Handle:
    def __init__(self):
        self.closed = False

    def Close(self):
        self.closed = True


def setup_windows(monkeypatch, *, pending=False, unavailable=False):
    events = []
    handle = Handle()
    writes = []
    cancelled = []
    chunks = iter([b'HTTP/1.0 200 OK\r\nContent-Length: 2\r\n\r\n{}', b''])
    completed_size = [0]

    def make_event(*args):
        event = Handle()
        events.append(event)
        return event

    def write(_handle, request, _overlapped):
        writes.append(request)
        completed_size[0] = len(request)
        return (997 if pending else 0, None)

    def read(_handle, size, _overlapped):
        chunk = next(chunks)
        completed_size[0] = len(chunk)
        return 0, chunk

    def wait_pipe(*args):
        if unavailable:
            raise WinError(2)

    monkeypatch.setattr(pipe, 'discover_pipe', lambda: r'\\.\pipe\MihomoParty\mihomo-user-a-1')
    modules = {
        'pywintypes': SimpleNamespace(error=WinError, OVERLAPPED=SimpleNamespace),
        'win32con': SimpleNamespace(GENERIC_READ=1, GENERIC_WRITE=2, OPEN_EXISTING=3,
                                    FILE_FLAG_OVERLAPPED=4),
        'win32event': SimpleNamespace(CreateEvent=make_event, WAIT_OBJECT_0=0, INFINITE=-1,
                                      WaitForSingleObject=lambda event, timeout: 1),
        'win32file': SimpleNamespace(CreateFile=lambda *args: handle, WriteFile=write,
                                     ReadFile=read, GetOverlappedResult=lambda *args: completed_size[0],
                                     CancelIo=lambda h: cancelled.append(h)),
        'win32pipe': SimpleNamespace(WaitNamedPipe=wait_pipe),
    }
    for name, module in modules.items():
        monkeypatch.setitem(sys.modules, name, module)
    return handle, events, writes, cancelled


def test_get_sends_only_get_and_closes_handles(monkeypatch):
    handle, events, writes, _ = setup_windows(monkeypatch)
    assert pipe.get('/version') == (200, b'{}')
    assert writes == [b'GET /version HTTP/1.0\r\nHost: localhost\r\nConnection: close\r\n\r\n']
    assert handle.closed and all(event.closed for event in events)


def test_timeout_cancels_and_closes(monkeypatch):
    handle, events, _, cancelled = setup_windows(monkeypatch, pending=True)
    with pytest.raises(pipe.PipeError, match='超时'):
        pipe.get('/version')
    assert cancelled == [handle]
    assert handle.closed and all(event.closed for event in events)


def test_unavailable_pipe_does_not_leak_detail(monkeypatch):
    handle, _, _, _ = setup_windows(monkeypatch, unavailable=True)
    with pytest.raises(pipe.PipeError, match='无法连接'):
        pipe.get('/version')
    assert not handle.closed  # CreateFile was never called.


def test_rejects_invalid_paths_before_discovery(monkeypatch):
    monkeypatch.setattr(pipe, 'discover_pipe', lambda: pytest.fail('must not discover'))
    for path in ['version', '/a\r\nPUT /x', '/名字']:
        with pytest.raises(ValueError):
            pipe.get(path)


@pytest.mark.parametrize('names', [[], [r'MihomoParty\mihomo-user-a-1',
                                      r'MihomoParty\mihomo-user-b-2']])
def test_discovery_refuses_absent_or_ambiguous(monkeypatch, names):
    fake_os = SimpleNamespace(name='nt', scandir=lambda path: [SimpleNamespace(name=n) for n in names])
    monkeypatch.setattr(pipe, 'os', fake_os)
    with pytest.raises(pipe.PipeError):
        pipe.discover_pipe()


def test_discovery_returns_only_matching_pipe(monkeypatch):
    names = ['unrelated', r'MihomoParty\mihomo-user-a-12']
    fake_os = SimpleNamespace(name='nt', scandir=lambda path: [SimpleNamespace(name=n) for n in names])
    monkeypatch.setattr(pipe, 'os', fake_os)
    assert pipe.discover_pipe() == r'\\.\pipe\MihomoParty\mihomo-user-a-12'


def test_synchronous_operations_cannot_bypass_deadline(monkeypatch):
    handle, events, _, _ = setup_windows(monkeypatch)
    # Initial deadline, pipe wait, before write, after write: deadline reached.
    clock = iter([0.0, 0.0, 0.0, 11.0])
    monkeypatch.setattr(pipe.time, 'monotonic', lambda: next(clock))
    with pytest.raises(pipe.PipeError, match='超时'):
        pipe.get('/version', timeout=10)
    assert handle.closed and all(event.closed for event in events)
