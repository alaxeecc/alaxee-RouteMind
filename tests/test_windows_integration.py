"""Real OS primitives on Windows only; no Clash Party, network or actual probes."""
import os
import subprocess
import sys
import threading
import uuid
from pathlib import Path

import pytest

pytestmark = pytest.mark.skipif(sys.platform != 'win32', reason='requires native Windows')


def _run_isolated_tk(case: str) -> bool:
    """Run each native Tk test in a fresh, time-limited interpreter."""
    if os.environ.get('ROUTEMIND_NATIVE_TK_CASE') == case:
        return False
    env = dict(os.environ)
    env['ROUTEMIND_NATIVE_TK_CASE'] = case
    command = [sys.executable, '-m', 'pytest', '-q', '-s', f'{Path(__file__).resolve()}::{case}']
    try:
        child = subprocess.run(command, env=env, capture_output=True, text=True, timeout=60, check=False)
    except subprocess.TimeoutExpired as exc:
        out = (exc.stdout or b'').decode('utf-8', errors='replace') if isinstance(exc.stdout, bytes) else exc.stdout
        pytest.fail(f'Native Tk test timed out; last output: {(out or "")[-2000:]}')
    assert child.returncode == 0, f'Native Tk test failed: {(child.stdout + child.stderr)[-3500:]}'
    return True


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


def test_named_pipe_stall_times_out_and_cancels():
    import pywintypes
    import win32file
    import win32pipe

    path = rf'\\.\pipe\RouteMind-stall-{uuid.uuid4().hex}'
    ready, release = threading.Event(), threading.Event()
    errors = []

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
                if exc.winerror != 535:
                    raise
            win32file.ReadFile(handle, 4096)
            release.wait(15)  # No response until the client has timed out.
        except Exception as exc:  # noqa: BLE001 - surface test server failures
            errors.append(exc)
            ready.set()
        finally:
            if handle is not None:
                handle.Close()

    thread = threading.Thread(target=server, daemon=True)
    thread.start()
    assert ready.wait(15) and not errors
    env = dict(os.environ)
    src = str(Path(__file__).resolve().parents[1] / 'src')
    env['PYTHONPATH'] = src + os.pathsep + env.get('PYTHONPATH', '')
    script = (
        'import sys, time\n'
        'from routemind.adapter import pipe\n'
        'pipe.discover_pipe = lambda: sys.argv[1]\n'
        'start = time.monotonic()\n'
        'try:\n'
        ' pipe.get("/version", timeout=0.5)\n'
        'except pipe.PipeError:\n'
        ' assert time.monotonic() - start < 5\n'
        'else:\n'
        ' raise AssertionError("stalled request did not fail")\n'
    )
    try:
        # An isolated child ensures a broken cancellation cannot hang the test runner.
        child = subprocess.run([sys.executable, '-c', script, path], env=env,
                               capture_output=True, text=True, timeout=10, check=False)
        assert child.returncode == 0, child.stderr
    finally:
        release.set()
        thread.join(timeout=10)
    assert not thread.is_alive()
    assert not errors


def test_native_tk_window_starts_and_closes_without_core(monkeypatch):
    if _run_isolated_tk('test_native_tk_window_starts_and_closes_without_core'):
        return
    import tkinter

    from routemind.desktop import app

    real_tk = tkinter.Tk
    root = real_tk()
    root.withdraw()  # Smoke-test widget construction and event loop, not visual layout.
    root.after(250, root.destroy)
    monkeypatch.setattr(tkinter, 'Tk', lambda: root)
    core = []
    monkeypatch.setattr(app, 'MihomoClient', lambda: core.append('unexpected connection'))
    assert app.launch() == 0
    assert core == []


@pytest.mark.parametrize('scenario', ['success', 'busy', 'changed', 'busy_midrun'])
def test_windows_cli_sample_end_to_end_against_fake_pipe(monkeypatch, tmp_path, capsys, scenario):
    import json
    from urllib.parse import urlsplit

    import pywintypes
    import win32file
    import win32pipe

    from routemind import cli
    from routemind.adapter import pipe
    from routemind.store.local import summarize_node

    path = rf'\\.\pipe\RouteMind-e2e-{uuid.uuid4().hex}'
    requests = []
    errors = []
    expected_count = {'success': 5, 'busy': 3, 'changed': 4, 'busy_midrun': 7}[scenario]
    handles = []
    threads = []

    def serve(handle):
        try:
            try:
                win32pipe.ConnectNamedPipe(handle, None)
            except pywintypes.error as exc:
                if exc.winerror != 535:
                    raise
            _, raw = win32file.ReadFile(handle, 65536)
            request = bytes(raw).decode('ascii')
            line = request.split('\r\n', 1)[0]
            requests.append(line)
            method, target, version = line.split(' ')
            assert method == 'GET' and version == 'HTTP/1.0'
            endpoint = urlsplit(target).path
            if endpoint == '/proxies':
                changed = scenario == 'changed' and len(requests) == 4
                node = {'type': 'Selector', 'all': []} if changed else {'type': 'Vless'}
                payload = {'proxies': {'private-node': node}}
            elif endpoint == '/connections':
                busy = (scenario == 'busy' and len(requests) == 3 or
                        scenario == 'busy_midrun' and len(requests) == 7)
                payload = {'uploadTotal': 0, 'downloadTotal': 10 * 1024 * 1024 if busy else 0,
                           'connections': [], 'memory': 0}
            elif endpoint == '/proxies/private-node/delay':
                assert 'timeout=5000' in target and 'gstatic.com' in target
                payload = {'delay': 123}
            else:
                raise AssertionError('unexpected request')
            body = json.dumps(payload).encode('utf-8')
            response = b'HTTP/1.0 200 OK\r\nContent-Length: ' + str(len(body)).encode() + b'\r\n\r\n' + body
            win32file.WriteFile(handle, response)
            win32file.FlushFileBuffers(handle)
        except Exception as exc:  # noqa: BLE001 - propagate thread failures after cleanup
            errors.append(exc)
        finally:
            handle.Close()

    try:
        # Multiple instances are listening before the client starts, so there is
        # no race between closing one instance and opening the next.
        for _ in range(expected_count):
            handles.append(win32pipe.CreateNamedPipe(
                path, win32pipe.PIPE_ACCESS_DUPLEX,
                win32pipe.PIPE_TYPE_BYTE | win32pipe.PIPE_READMODE_BYTE | win32pipe.PIPE_WAIT,
                expected_count, 65536, 65536, 0, None,
            ))
        for handle in handles:
            thread = threading.Thread(target=serve, args=(handle,), daemon=True)
            threads.append(thread)
            thread.start()
        monkeypatch.setattr(pipe, 'discover_pipe', lambda: path)
        monkeypatch.setenv('LOCALAPPDATA', str(tmp_path))
        count = '2' if scenario == 'busy_midrun' else '1'
        monkeypatch.setattr(sys, 'argv', ['routemind', 'sample', '--count', count, '--interval', '2',
                                         '--save', 'private-node'])
        result = cli.main()
        captured = capsys.readouterr()
        assert 'private-node' not in captured.out + captured.err
        path_db = tmp_path / 'RouteMind' / 'observations.sqlite3'
        if scenario == 'success':
            assert result == 0
            assert '成功: 1 次' in captured.out and '123 ms' in captured.out
            summary = summarize_node(path_db, 'private-node')
            assert (summary.runs, summary.successes, summary.attempts, summary.latest_median_ms) == (1, 1, 1, 123)
        else:
            assert result == 1
            assert not path_db.exists()
            assert ('节点不存在或类型未列入候选' if scenario == 'changed' else '较高的内核流量') in captured.err
    finally:
        for thread in threads:
            thread.join(timeout=5)
        # If the client aborted before reaching all instances, closing handles
        # prevents orphan resources; no actual Clash Party pipe is involved.
        for handle, thread in zip(handles, threads, strict=True):
            if thread.is_alive():
                handle.Close()
    assert not any(thread.is_alive() for thread in threads)
    assert not errors
    paths = [urlsplit(request.split(' ')[1]).path for request in requests]
    first_sample = ['/proxies', '/connections', '/connections', '/proxies', '/proxies/private-node/delay']
    expected = {'success': first_sample, 'busy': first_sample[:3], 'changed': first_sample[:4],
                'busy_midrun': [*first_sample, '/connections', '/connections']}
    assert paths == expected[scenario]


def test_native_tk_manual_save_and_history_with_fake_core(monkeypatch, tmp_path):
    if _run_isolated_tk('test_native_tk_manual_save_and_history_with_fake_core'):
        return
    import time
    import tkinter
    from contextlib import nullcontext

    from routemind.desktop import app
    from routemind.diagnostics.selftest import Check, DiagnosticReport
    from routemind.probe.repeat import RepeatResult

    root = tkinter.Tk()
    root.withdraw()  # Exercise actual Tk widgets and callbacks, not visual layout.
    monkeypatch.setattr(tkinter, 'Tk', lambda: root)
    monkeypatch.setattr(app, 'MihomoClient', lambda: object())
    monkeypatch.setattr(app, 'active_probe', nullcontext)
    raw_name = 'fake\u202enode'
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: [raw_name])
    measured_names = []

    def sample(_client, name, _stop, _target, **_kwargs):
        measured_names.append(name)
        return RepeatResult((123,), 0)

    monkeypatch.setattr(app.tasks, 'sample', sample)
    monkeypatch.setattr(app, 'default_path', lambda: tmp_path / 'samples.db')
    report = DiagnosticReport(tuple(Check(f'检查{i}', 'ok', '结果正常') for i in range(30)))
    monkeypatch.setattr(app, 'check_environment', lambda client: report)
    stage = ['load']
    errors = []
    deadline = time.monotonic() + 15

    def children(widget):
        for child in widget.winfo_children():
            yield child
            yield from children(child)

    def tick():
        try:
            assert time.monotonic() < deadline, f'timed out at {stage[0]}'
            widgets = list(children(root))
            buttons = {w.cget('text'): w for w in widgets if w.winfo_class() == 'TButton'}
            labels = [w for w in widgets if w.winfo_class() == 'TLabel']
            status_texts = [root.getvar(w.cget('textvariable')) for w in labels if w.cget('textvariable')]
            status_texts += [w.get('1.0', 'end-1c') for w in widgets if w.winfo_class() == 'Text']
            if stage[0] == 'load':
                buttons['读取节点'].invoke()
                stage[0] = 'wait_load'
            elif stage[0] == 'wait_load' and str(buttons['测量节点 A'].cget('state')) == 'normal':
                buttons['测量节点 A'].invoke()
                stage[0] = 'wait_sample'
            elif stage[0] == 'wait_sample' and str(buttons['保存本次 A 的结果'].cget('state')) == 'normal':
                assert any('123' in text for text in status_texts)
                buttons['保存本次 A 的结果'].invoke()
                stage[0] = 'wait_save'
            elif stage[0] == 'wait_save' and any('已保存本次汇总' in text for text in status_texts):
                buttons['查看 A 的历史'].invoke()
                stage[0] = 'wait_history'
            elif stage[0] == 'wait_history' and any('本地统计读取完成' in text for text in status_texts):
                assert any('成功 1/1' in text and '123' in text for text in status_texts)
                buttons['检查环境'].invoke()
                stage[0] = 'wait_report'
            elif stage[0] == 'wait_report' and any('检查完成' in text for text in status_texts):
                output = next(w for w in widgets if w.winfo_class() == 'Text')
                assert output.cget('state') == 'disabled'
                assert '检查29' in output.get('1.0', 'end-1c')
                root.update_idletasks()
                assert output.yview()[1] < 1.0
                output.yview_moveto(1.0)
                root.update_idletasks()
                assert output.yview()[1] == 1.0
                stage[0] = 'done'
                root.destroy()
                return
            root.after(50, tick)
        except Exception as exc:  # noqa: BLE001 - report callback errors to pytest
            errors.append(exc)
            root.destroy()

    root.after(100, tick)
    assert app.launch() == 0
    assert not errors, str(errors)
    assert stage[0] == 'done'
    assert measured_names == [raw_name]
    assert (tmp_path / 'samples.db').is_file()


def test_native_tk_small_high_dpi_window_can_scroll_all_actions(monkeypatch):
    if _run_isolated_tk('test_native_tk_small_high_dpi_window_can_scroll_all_actions'):
        return
    import tkinter

    from routemind.desktop import app

    root = tkinter.Tk()
    root.withdraw()
    root.tk.call('tk', 'scaling', 2.0)
    monkeypatch.setattr(tkinter, 'Tk', lambda: root)
    errors = []

    def inspect():
        try:
            root.geometry('660x640')
            root.update_idletasks()
            canvas = next(w for w in root.winfo_children() if w.winfo_class() == 'Canvas')
            assert canvas.bbox('all')[3] > canvas.winfo_height()
            assert canvas.yview()[0] == 0.0
            assert canvas.yview()[1] < 1.0
            canvas.yview_moveto(1.0)
            root.update_idletasks()
            assert canvas.yview()[1] == 1.0
            assert canvas.yview()[0] > 0.0
        except Exception as exc:  # noqa: BLE001 - report callback errors to pytest
            errors.append(exc)
        finally:
            root.destroy()

    root.after(300, inspect)
    assert app.launch() == 0
    assert not errors, str(errors)


def test_native_desktop_full_flow_with_fake_windows_pipe(monkeypatch, tmp_path):
    if _run_isolated_tk('test_native_desktop_full_flow_with_fake_windows_pipe'):
        return

    import json
    import time
    import tkinter
    from urllib.parse import parse_qs, urlsplit

    import pywintypes
    import win32file
    import win32pipe

    from routemind.adapter import pipe
    from routemind.desktop import app, tasks
    from routemind.store.local import summarize_node

    path = rf'\\.\pipe\RouteMind-gui-e2e-{uuid.uuid4().hex}'
    server_errors = []
    requests = []
    handles = []
    threads = []
    root = tkinter.Tk()
    root.withdraw()
    monkeypatch.setattr(tkinter, 'Tk', lambda: root)
    monkeypatch.setattr(pipe, 'discover_pipe', lambda: path)
    db = tmp_path / 'gui-e2e.db'
    monkeypatch.setattr(app, 'default_path', lambda: db)
    real_wait = tasks._wait
    # Keep genuine one-second traffic sampling, but shorten the inter-probe wait
    # in this isolated fake-controller test; no real target is contacted.
    monkeypatch.setattr(tasks, '_wait', lambda stop, seconds: real_wait(stop, seconds) if seconds < 5 else None)

    def server(handle):
        try:
            try:
                win32pipe.ConnectNamedPipe(handle, None)
            except pywintypes.error as exc:
                if exc.winerror != 535:
                    raise
            _, raw = win32file.ReadFile(handle, 65536)
            method, target, version = bytes(raw).decode('ascii').split('\r\n', 1)[0].split(' ')
            assert method == 'GET' and version == 'HTTP/1.0'
            parsed = urlsplit(target)
            requests.append(parsed.path)
            print(f'fake GUI server: {len(requests)} {parsed.path}', flush=True)
            if parsed.path == '/proxies':
                data = {'proxies': {'fake-node': {'type': 'Vless'}}}
            elif parsed.path == '/connections':
                data = {'uploadTotal': 0, 'downloadTotal': 0, 'connections': [], 'memory': 0}
            elif parsed.path == '/proxies/fake-node/delay':
                assert parse_qs(parsed.query) == {
                    'timeout': ['5000'], 'url': ['http://www.gstatic.com/generate_204']}
                data = {'delay': 123}
            else:
                raise AssertionError('unexpected endpoint')
            body = json.dumps(data).encode('utf-8')
            response = b'HTTP/1.0 200 OK\r\nContent-Length: ' + str(len(body)).encode() + b'\r\n\r\n' + body
            win32file.WriteFile(handle, response)
            win32file.FlushFileBuffers(handle)
        except Exception as exc:  # noqa: BLE001 - report test server failures after cleanup
            server_errors.append(exc)
        finally:
            handle.Close()

    errors = []
    stage = ['load']
    closed = []
    saw_progress = []
    deadline = time.monotonic() + 30

    def descendants(widget):
        for child in widget.winfo_children():
            yield child
            yield from descendants(child)

    def tick():
        try:
            assert time.monotonic() < deadline, f'timed out at {stage[0]}'
            widgets = list(descendants(root))
            buttons = {w.cget('text'): w for w in widgets if w.winfo_class() == 'TButton'}
            labels = [w for w in widgets if w.winfo_class() == 'TLabel' and w.cget('textvariable')]
            texts = [root.getvar(w.cget('textvariable')) for w in labels]
            text_widgets = [w for w in widgets if w.winfo_class() == 'Text']
            texts += [w.get('1.0', 'end-1c') for w in text_widgets]
            if any('准备第' in text for text in texts):
                saw_progress.append(True)
            if stage[0] == 'load':
                buttons['读取节点'].invoke()
                stage[0] = 'wait_load'
            elif stage[0] == 'wait_load' and str(buttons['测量节点 A'].cget('state')) == 'normal':
                buttons['测量节点 A'].invoke()
                stage[0] = 'wait_sample'
            elif stage[0] == 'wait_sample' and str(buttons['保存本次 A 的结果'].cget('state')) == 'normal':
                assert any('成功 3/3' in text and '123 毫秒' in text for text in texts)
                buttons['保存本次 A 的结果'].invoke()
                stage[0] = 'wait_save'
            elif stage[0] == 'wait_save' and any('已保存本次汇总' in text for text in texts):
                buttons['查看 A 的历史'].invoke()
                stage[0] = 'wait_history'
            elif stage[0] == 'wait_history' and any('本地统计读取完成' in text for text in texts):
                assert any('成功 3/3' in text and '123 毫秒' in text for text in texts)
                stage[0] = 'done'
                print('fake GUI: finished', flush=True)
                root.destroy()
                closed.append(True)
                return
            root.after(50, tick)
        except Exception as exc:  # noqa: BLE001 - report GUI callback errors to pytest
            print(f'fake GUI failed at {stage[0]}: {exc}', flush=True)
            errors.append(exc)
            root.destroy()
            closed.append(True)

    try:
        for _ in range(14):
            handles.append(win32pipe.CreateNamedPipe(
                path, win32pipe.PIPE_ACCESS_DUPLEX,
                win32pipe.PIPE_TYPE_BYTE | win32pipe.PIPE_READMODE_BYTE | win32pipe.PIPE_WAIT,
                14, 65536, 65536, 0, None,
            ))
        for handle in handles:
            thread = threading.Thread(target=server, args=(handle,), daemon=True)
            threads.append(thread)
            thread.start()
        root.after(200, tick)
        print('fake GUI: launching', flush=True)
        assert app.launch() == 0
        print(f'fake GUI: exited at {stage[0]}', flush=True)
        assert not errors, str(errors)
        assert stage[0] == 'done' and saw_progress
        summary = summarize_node(db, 'fake-node')
        assert (summary.runs, summary.attempts, summary.successes, summary.latest_median_ms) == (1, 3, 3, 123)
    finally:
        deadline = time.monotonic() + 5
        for thread in threads:
            thread.join(timeout=max(0, deadline - time.monotonic()))
        for index, handle in enumerate(handles):
            if index >= len(threads) or threads[index].is_alive():
                handle.Close()
        if not closed:
            try:
                root.destroy()
            except tkinter.TclError:
                pass
    assert not any(thread.is_alive() for thread in threads)
    assert not server_errors
    assert requests == ['/proxies', '/proxies', *(['/connections', '/connections', '/proxies',
                                                   '/proxies/fake-node/delay'] * 3)]


def test_windows_shadow_against_real_pipe_and_fake_controller(monkeypatch):
    """Real Windows pipe, real pinned transport and decision core; no real network."""
    import json
    from unittest.mock import Mock
    from urllib.parse import urlsplit

    import pywintypes
    import win32file
    import win32pipe

    from routemind.adapter import pipe
    from routemind.adapter.client import MihomoClient
    from routemind.policy.shadow import run_shadow
    from routemind.probe.guard import active_probe

    path = rf'\\.\pipe\RouteMind-shadow-{uuid.uuid4().hex}'
    inventory = {'proxies': {
        'current': {'type': 'Vless'}, 'alternate': {'type': 'Trojan'},
        'group': {'type': 'Selector', 'all': ['current', 'alternate'], 'now': 'current'},
    }}
    requests = []
    errors = []
    handles = []
    threads = []

    def serve(handle):
        try:
            try:
                win32pipe.ConnectNamedPipe(handle, None)
            except pywintypes.error as exc:
                if exc.winerror != 535:
                    raise
            _, request = win32file.ReadFile(handle, 65536)
            method, target, version = bytes(request).decode('ascii').split('\r\n', 1)[0].split(' ')
            assert method == 'GET' and version == 'HTTP/1.0'
            requests.append(target)
            endpoint = urlsplit(target).path
            if endpoint == '/proxies':
                response = inventory
            elif endpoint in ('/proxies/current/delay', '/proxies/alternate/delay'):
                response = {'delay': 500 if endpoint == '/proxies/current/delay' else 100}
            else:
                raise AssertionError('unexpected endpoint')
            body = json.dumps(response).encode('utf-8')
            win32file.WriteFile(handle, b'HTTP/1.0 200 OK\r\nContent-Length: ' +
                                str(len(body)).encode('ascii') + b'\r\n\r\n' + body)
            win32file.FlushFileBuffers(handle)
        except Exception as exc:  # noqa: BLE001 - report worker failure after cleanup
            errors.append(exc)
        finally:
            handle.Close()

    try:
        for _ in range(19):
            handles.append(win32pipe.CreateNamedPipe(
                path, win32pipe.PIPE_ACCESS_DUPLEX,
                win32pipe.PIPE_TYPE_BYTE | win32pipe.PIPE_READMODE_BYTE | win32pipe.PIPE_WAIT,
                19, 65536, 65536, 0, None,
            ))
        for handle in handles:
            thread = threading.Thread(target=serve, args=(handle,), daemon=True)
            threads.append(thread)
            thread.start()
        monkeypatch.setattr(pipe, 'discover_pipe', lambda: path)
        with active_probe():
            client = MihomoClient(pipe.pinned_transport())
            gate = Mock()
            outcome = run_shadow(client, 'group', 'gstatic-http', gate=gate, wait=lambda _: None,
                                 choose=lambda options: options[0])
        assert outcome.advice.candidate == 'B'
        assert gate.check.call_count == 8
        assert len(requests) == 19
        assert sum('/delay?' in request for request in requests) == 8
        assert not errors
    finally:
        for thread in threads:
            thread.join(timeout=3)
        for handle, thread in zip(handles, threads, strict=True):
            if thread.is_alive():
                try:
                    handle.Close()
                except pywintypes.error as exc:
                    if exc.winerror != 6:  # Worker may have just closed its handle.
                        raise
        for thread in threads:
            thread.join(timeout=3)
