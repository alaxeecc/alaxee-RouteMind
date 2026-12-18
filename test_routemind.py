import errno
import gc
import http.client
import io
import sqlite3
import sys
import threading
import time
import unittest
import uuid
import weakref
from datetime import datetime, timezone
from unittest.mock import patch

import routemind as rm


class PipeTests(unittest.TestCase):
    def test_fragmented_chunked_response(self):
        class FragmentedPipe(io.RawIOBase):
            def readable(self):
                return True

            def readinto(self, buf):
                return self.data.readinto(memoryview(buf)[:4096])

            def write(self, buf):
                self.requests.append(buf)
                return len(buf)

        body = b'{"proxies":{}}' + b' ' * 9500
        header = b'HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n%x\r\n' % len(body)
        for truncated in (False, True):
            with self.subTest(truncated=truncated):
                stream = FragmentedPipe()
                stream.data = io.BytesIO(header + (body[:-1] if truncated else body + b'\r\n0\r\n\r\n'))
                stream.requests = []
                with patch('builtins.open', return_value=stream) as opened:
                    pipe = rm.Pipe('fixture')
                    if truncated:
                        with self.assertRaisesRegex(RuntimeError, '核心响应被截断'):
                            pipe.get('/proxies')
                    else:
                        self.assertEqual(pipe.get('/proxies'), {'proxies': {}})
                    opened.assert_called_once()
                    self.assertEqual(len(stream.requests), 1)
                    self.assertTrue(stream.closed)

    @patch('routemind.time.sleep')
    def test_busy_open_only(self, sleep):
        pipe = rm.Pipe('fixture')
        stream = object()
        busy = OSError(errno.EINVAL, 'Invalid argument')
        with patch('builtins.open', side_effect=[busy, stream]) as attempt:
            self.assertIs(pipe.makefile('rb'), stream)
            self.assertEqual(attempt.call_count, 2)
            attempt.assert_called_with(pipe.path, 'r+b', buffering=0)
        sleep.assert_called_once()
        with patch('builtins.open', side_effect=busy) as attempt:
            with self.assertRaises(OSError):
                pipe.makefile('rb')
            self.assertEqual(attempt.call_count, 10)
        with patch('builtins.open', side_effect=PermissionError()) as attempt:
            with self.assertRaises(PermissionError):
                pipe.makefile('rb')
            attempt.assert_called_once()


class CoreReadTests(unittest.TestCase):
    def setUp(self):
        self.enterContext(patch.object(rm.os, 'listdir', return_value=[r'MihomoParty\mihomo-fixture']))

    def test_one_waiter_and_inspection_errors(self):
        failure = ValueError('fixture')

        def inspect(pipe):
            with self.assertRaisesRegex(RuntimeError, '上次读取'):
                rm.read_core(lambda _: None)
            raise failure

        with self.assertRaises(ValueError) as caught:
            rm.read_core(inspect)
        self.assertIs(caught.exception, failure)
        self.assertEqual(rm.read_core(lambda _: 'fresh'), 'fresh')

    def test_inspection_error_releases_snapshot_without_gc(self):
        snapshots = []

        def fail(pipe):
            snapshots.append((weakref.ref(pipe), threading.current_thread()))
            raise ValueError('fixture')

        if gc.isenabled():
            self.addCleanup(gc.enable)
            gc.disable()
        # assertRaises would clear traceback frames and hide the reference cycle.
        try:
            rm.read_core(fail)
        except ValueError:
            pass
        else:
            self.fail('inspection error not propagated')
        snapshot, worker = snapshots[0]
        worker.join(1)
        self.assertFalse(worker.is_alive())
        self.assertIsNone(snapshot())

    def test_stalled_callbacks_are_bounded_and_late_results_isolated(self):
        gates = [threading.Event(), threading.Event()]
        workers = []

        def stall(pipe):
            gate = gates[len(workers)]
            workers.append(threading.current_thread())
            gate.wait(5)
            return 'late'

        def fresh(pipe):
            gates[1].set()
            workers[1].join(1)
            self.assertFalse(workers[1].is_alive())
            return 'fresh'

        try:
            for _ in gates:
                with self.assertRaisesRegex(RuntimeError, '^读取本地核心超时，请稍后刷新。$'):
                    rm.read_core(stall, timeout=0.1)
            with self.assertRaisesRegex(RuntimeError, '尚未结束'):
                rm.read_core(stall, timeout=0.1)
            self.assertEqual(len(workers), 2)
            gates[0].set()
            workers[0].join(1)
            self.assertEqual(rm.read_core(fresh, timeout=2), 'fresh')
        finally:
            for gate in gates:
                gate.set()
            for worker in workers:
                worker.join(1)

    def test_failed_thread_start_returns_slot(self):
        with patch.object(threading.Thread, 'start', side_effect=RuntimeError('fixture')):
            for _ in range(3):
                with self.assertRaisesRegex(RuntimeError, 'fixture'):
                    rm.read_core(lambda _: None)
        self.assertEqual(rm.read_core(lambda _: 'fresh'), 'fresh')

    def test_busy_retry_respects_snapshot_deadline(self):
        pipe = rm.Pipe('fixture', deadline=time.monotonic() + 1)
        busy = OSError(errno.EINVAL, 'busy')
        opener = 'routemind._TimedPipe' if sys.platform == 'win32' else 'builtins.open'
        with (patch(opener, side_effect=busy) as attempt, patch.object(rm, 'time') as clock):
            clock.monotonic.side_effect = [pipe.deadline - 0.01, pipe.deadline - 0.01, pipe.deadline]
            with self.assertRaisesRegex(RuntimeError, '读取本地核心超时'):
                pipe.makefile('rb')
            attempt.assert_called_once()
            self.assertAlmostEqual(clock.sleep.call_args.args[0], 0.01)

    def make_server(self):
        import _winapi

        path = r'\\.\pipe\unit-read-' + uuid.uuid4().hex
        # One duplex byte-stream instance; reject an already existing pipe.
        server = _winapi.CreateNamedPipe(path, 0x3 | 0x80000, 0, 1, 4096, 4096, 0, _winapi.NULL)
        self.addCleanup(_winapi.CloseHandle, server)
        return path, server

    @unittest.skipUnless(sys.platform == 'win32', 'Windows named pipes')
    def test_failed_descriptor_transfer_closes_pipe(self):
        import _winapi
        import msvcrt

        for failure in (OSError('fixture'), RuntimeError('audit veto')):
            with self.subTest(error=type(failure).__name__):
                path, server = self.make_server()
                with patch.object(msvcrt, 'open_osfhandle', side_effect=failure) as convert:
                    with self.assertRaises(type(failure)) as caught:
                        rm._TimedPipe(path, time.monotonic() + 2)
                self.assertIs(caught.exception, failure)
                convert.assert_called_once()
                try:
                    _winapi.PeekNamedPipe(server)
                except BrokenPipeError:
                    pass
                else:
                    _winapi.CloseHandle(convert.call_args.args[0])  # Clean up a leaked client.
                    self.fail('client remained connected after descriptor transfer failed')

    @unittest.skipUnless(sys.platform == 'win32', 'Windows named pipes')
    def test_blocked_write_releases_worker(self):
        import _winapi

        path, server = self.make_server()
        clients = []
        writes = []
        statuses = []
        write_file = _winapi.WriteFile

        def submit(*args, **kwargs):
            result = write_file(*args, **kwargs)
            writes.append(result)
            return result

        def inspect(pipe):
            pipe.path = path
            with pipe.makefile('rb') as stream, patch.object(_winapi, 'WriteFile', submit):
                clients.append((stream, threading.current_thread()))
                try:
                    stream.write(b'x' * 524288)  # No reader draining the 4 KiB server buffer.
                finally:
                    # Check completion while the client handle is still valid.
                    for operation, status in writes:
                        statuses.append((status, operation.GetOverlappedResult(False)[1]))

        with self.assertRaisesRegex(RuntimeError, '读取本地核心超时'):
            rm.read_core(inspect, timeout=0.5)
        self.assertEqual(len(clients), 1)
        stream, worker = clients[0]
        worker.join(1)
        self.assertFalse(worker.is_alive())
        self.assertEqual(statuses, [(_winapi.ERROR_IO_PENDING, _winapi.ERROR_OPERATION_ABORTED)])
        self.assertTrue(stream.closed)
        with self.assertRaises(BrokenPipeError):
            _winapi.PeekNamedPipe(server)

    @unittest.skipUnless(sys.platform == 'win32', 'Windows named pipes')
    def test_two_stalled_pipes_then_fresh_snapshot(self):
        import _winapi
        import msvcrt

        def response(body):
            return b'HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n' % len(body) + body

        # Keep both silent servers open until after the successful refresh.
        fixtures = []
        for data in (b'', response(b'{}')[:-1], response(b'{"version":"fresh"}'),
                     response(b'{"proxies":{}}'), response(b'{"providers":{}}')):
            fixtures.append((*self.make_server(), data))

        streams = []
        deadlines = []
        workers = set()

        class LocalPipe(rm.Pipe):
            def makefile(self, mode):
                self.path, server, data = fixtures[len(streams)]
                stream = super().makefile(mode)
                streams.append(stream)
                deadlines.append(self.deadline)
                workers.add(threading.current_thread())
                msvcrt.get_osfhandle(stream.fileno())  # Required by diagnosis.core_pid.
                if data:
                    _winapi.WriteFile(server, data)
                return stream

        with patch.object(rm, 'Pipe', LocalPipe):
            for count in (1, 2):
                with self.assertRaisesRegex(RuntimeError, '读取本地核心超时'):
                    rm.read_core(timeout=0.5)
                self.assertEqual(len(streams), count)
            self.assertEqual(rm.read_core(timeout=2), ('fresh', {}, {}))
        self.assertEqual(len(streams), 5)
        self.assertEqual(len(set(deadlines[2:])), 1)  # One budget for all three requests.
        for worker in workers:
            worker.join(1)
            self.assertFalse(worker.is_alive())
        self.assertTrue(all(stream.closed for stream in streams))


class RankingTests(unittest.TestCase):
    def setUp(self):
        self.db = sqlite3.connect(':memory:')
        self.addCleanup(self.db.close)
        self.salt = rm.initialize(self.db)
        self.now = 1800000000
        self.group = dict(name='smart', testUrl='target', all=['A', 'B'])
        self.nodes = {}

    def add(self, name, delays):
        history = []
        for age, delay in enumerate(reversed(delays)):
            stamp = datetime.fromtimestamp(self.now - age * 120, timezone.utc)
            history.append(dict(time=stamp.isoformat(), delay=delay))
        node = dict(name=name, type='Http', alive=True,
                    extra={'target': dict(alive=True, history=history)})
        self.nodes[name] = [('provider', node)]

    def ranked(self, network='home'):
        results, _ = rm.rank(self.db, self.salt, network, self.group,
                             self.nodes, self.now * 1_000_000, True)
        return [row[3] for row in results]

    def test_tail_and_latest_failure(self):
        self.add('A', [10, 10, 900])
        self.add('B', [100, 100, 100])
        self.assertEqual(self.ranked(), ['B', 'A'])
        self.now += 120
        self.add('B', [0])
        self.assertEqual(self.ranked(), ['A'])
        self.now += 1201
        self.assertEqual(self.ranked(), [])

    def test_overlapping_snapshots_and_context(self):
        self.add('A', [20, 30])
        self.assertEqual(self.ranked(), [])
        self.assertEqual(self.ranked(), [])
        self.now += 120
        self.add('A', [30, 40])
        self.assertEqual(self.ranked(), ['A'])
        self.assertEqual(self.ranked('office'), [])
        self.group['testUrl'] = 'other'
        self.assertEqual(self.ranked(), [])

    def test_provider_mirrors_and_ambiguity(self):
        self.add('A', [40, 40, 40])
        node = self.nodes['A'][0][1]
        providers = {'real': dict(vehicleType='HTTP', proxies=[node]),
                     'mirror': dict(vehicleType='Compatible', proxies=[node])}
        self.nodes = rm.inventory({}, providers)
        self.assertEqual(self.ranked(), ['A'])
        self.nodes = rm.inventory({'A': node}, providers)
        self.assertEqual(self.ranked(), [])
