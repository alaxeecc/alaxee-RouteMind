import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import subprocess
import tempfile
from threading import Event
import unittest
from unittest.mock import patch

import updater


class UpdateTests(unittest.TestCase):
    def setUp(self):
        self.body = b'test release'
        self.sha = hashlib.sha256(self.body).hexdigest()
        self.asset = dict(name='RouteMind.exe', size=len(self.body), digest='sha256:' + self.sha)
        self.info = dict(tagName='v24.10', isDraft=False, isPrerelease=False, assets=[self.asset])

    def latest(self, current='24.4'):
        with patch.object(updater, 'github', return_value=json.dumps(self.info)):
            return updater.latest(current)

    def test_numeric_stable_upgrades_only(self):
        self.assertEqual(self.latest().tag, 'v24.10')
        for current in ('24.10', '24.11', '25.0'):
            self.assertIsNone(self.latest(current))
        for field in ('isDraft', 'isPrerelease'):
            with patch.dict(self.info, {field: True}):
                self.assertIsNone(self.latest())
        for tag in ('v24.5-rc1', '24.5', 'v24.5/other'):
            self.info['tagName'] = tag
            self.assertIsNone(self.latest())

    def test_require_one_verifiable_asset(self):
        for assets in ([], [self.asset] * 2, [dict(self.asset, digest=None)],
                       [dict(self.asset, size=0)], [dict(self.asset, name='other.exe')]):
            self.info['assets'] = assets
            with self.assertRaises(ValueError):
                self.latest()

    def test_stage_and_verify_before_replacement(self):
        release = self.latest()
        with tempfile.TemporaryDirectory() as root:
            def download(*args, **kwargs):
                self.assertEqual(args[:4], ('download', 'v24.10', '--pattern', 'RouteMind.exe'))
                (Path(args[-1]) / 'RouteMind.exe').write_bytes(data)

            with patch.object(updater, 'github', side_effect=download):
                for data in (b'', b'X' * len(self.body)):
                    with self.assertRaises(ValueError):
                        updater.download(release, root)
                    self.assertEqual(list(Path(root).iterdir()), [])
                data = self.body
                staged = updater.download(release, root)
                self.assertEqual(staged.read_bytes(), data)
                self.assertNotEqual(staged, Path(root) / 'RouteMind.exe')

    def test_timeout_discards_partial_and_retries_only_the_failed_range(self):
        body = bytes(range(251)) * 17000
        release = updater.Release('v26.8', len(body), hashlib.sha256(body).hexdigest())
        calls = []

        def interrupted(*args, **kwargs):
            (Path(args[-1]) / updater.ASSET).write_bytes(b'partial')
            raise subprocess.TimeoutExpired('gh', 45)

        def part(cmd, **kwargs):
            self.assertEqual(cmd[-1], f'https://{updater.REPO}/releases/download/v26.8/RouteMind.exe')
            start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
            calls.append(start)
            self.assertIn('--include', cmd)
            self.assertIn('--suppress-connect-headers', cmd)
            if calls.count(start) == 1:
                if start == 1048576:
                    return subprocess.CompletedProcess(cmd, 28, b'')
                if start == 2097152:
                    raise subprocess.TimeoutExpired('curl', 22)
                if start == 3145728:
                    start, end = 0, 1048575
            headers = (b'HTTP/1.1 302 Found\r\nContent-Range: ignored\r\n\r\nHTTP/2 206 \r\n' +
                       f'content-range: bytes {start}-{end}/{release.size}\r\n\r\n'.encode())
            return subprocess.CompletedProcess(cmd, 0, headers + body[start:end + 1])

        with tempfile.TemporaryDirectory() as root, patch.object(updater, 'github', side_effect=interrupted), \
                patch.object(subprocess, 'run', side_effect=part):
            self.assertEqual(updater.download(release, root).read_bytes(), body)
            self.assertCountEqual(calls, [i * 1048576 for i in (0, 1, 1, 2, 2, 3, 3, 4)])

    def test_resume_cli_bytes_and_repair_only_bad_prefix_with_one_deadline(self):
        block = 1024 * 1024
        body = bytes(range(251)) * 13000
        release = updater.Release('v26.10', len(body), hashlib.sha256(body).hexdigest())
        cut = 2 * block + 127
        for mode in ('partial', 'corrupt', 'complete', 'full-bad', 'oversize', 'bad-tail', 'expired'):
            requests = []
            now = 0

            def interrupted(*args, **kwargs):
                prefix = body[:cut]
                if mode in ('complete', 'full-bad', 'oversize'):
                    prefix = body + (b'x' if mode == 'oversize' else b'')
                if mode in ('corrupt', 'full-bad', 'expired'):
                    prefix = b'x' + prefix[1:]
                (Path(args[-1]) / updater.ASSET).write_bytes(prefix)
                raise subprocess.TimeoutExpired('gh', 45)

            def fetch(cmd, **kwargs):
                nonlocal now
                start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
                requests.append((start, end))
                data = body[start:end + 1]
                if mode == 'bad-tail' and start == cut:
                    data = b'x' + data[1:]
                if mode == 'expired' and end == len(body) - 1:
                    now = 135
                header = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{len(body)}\r\n\r\n'
                return subprocess.CompletedProcess(cmd, 0, header.encode() + data)

            with self.subTest(mode=mode), tempfile.TemporaryDirectory() as root, \
                    patch.object(updater, 'github', side_effect=interrupted), \
                    patch.object(updater, 'monotonic', side_effect=lambda: now), \
                    patch.object(subprocess, 'run', side_effect=fetch):
                if mode in ('bad-tail', 'expired'):
                    with self.assertRaises(TimeoutError if mode == 'expired' else ValueError):
                        updater.download(release, root)
                    self.assertEqual(list(Path(root).iterdir()), [])
                else:
                    staged = updater.download(release, root)
                    self.assertEqual(staged.read_bytes(), body)
                    self.assertEqual(list(staged.parent.iterdir()), [staged])
                if mode == 'complete':
                    self.assertEqual(requests, [])
                    continue
                if mode not in ('oversize', 'full-bad'):
                    self.assertEqual(requests[0][0], cut)
                first = cut if mode in ('partial', 'expired') else 0
                # Each missing byte is requested exactly once, even after prefix repair.
                for start, end in sorted(requests):
                    self.assertEqual(start, first)
                    self.assertLessEqual(end - start + 1, block)
                    first = end + 1
                self.assertEqual(first, len(body))

    def test_never_write_through_a_link_left_by_the_cli(self):
        with tempfile.TemporaryDirectory() as root:
            original = Path(root) / 'other'
            original.write_bytes(b'x' * 65536)

            def interrupted(*args, **kwargs):
                (Path(args[-1]) / updater.ASSET).hardlink_to(original)
                raise subprocess.TimeoutExpired('gh', 45)

            with patch.object(updater, 'github', side_effect=interrupted), patch.object(subprocess, 'run') as fetch:
                with self.assertRaises(ValueError):
                    updater.download(updater.Release('v26.10', 65537, '0' * 64), root)
                fetch.assert_not_called()
                self.assertEqual(list(Path(root).iterdir()), [original])
                self.assertEqual(original.read_bytes(), b'x' * 65536)

    def test_fallback_rejects_ignored_ranges_truncation_and_corruption(self):
        release = self.latest()
        partial = b'HTTP/1.1 206 Partial Content\r\n'
        header = f'Content-Range: bytes 0-{release.size - 1}/{release.size}\r\n'.encode()
        valid = partial + header + b'\r\n'
        for data, attempts in [
            (b'HTTP/1.1 200 OK\r\n\r\n' + self.body, 1),
            (valid + b'x', 3), (valid + b'x' * release.size, 1),
            (partial + b'\r\n' + self.body, 3),
            (partial + header * 2 + b'\r\n' + self.body, 3),
            (partial + b'Content-Range: bytes 0-11/13\r\n\r\n' + self.body, 3),
        ]:
            with tempfile.TemporaryDirectory() as root, \
                    patch.object(updater, 'github', side_effect=subprocess.CalledProcessError(1, 'gh')), \
                    patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, data)) as fetch:
                with self.assertRaises(ValueError):
                    updater.download(release, root)
                self.assertEqual(fetch.call_count, attempts)
                self.assertEqual(list(Path(root).iterdir()), [])

    def test_interrupted_range_reuses_only_a_valid_prefix(self):
        release = self.latest()
        for fault, offsets in [('twice', [0, 4, 8]), ('wrong', [0, 0]), ('corrupt', [0, 4]),
                               ('reset', [0, 4]), ('permanent', [0, 2, 4])]:
            calls = []

            def fetch(cmd, **kwargs):
                start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
                calls.append(start)
                self.assertEqual(end, release.size - 1)
                self.assertEqual(int(cmd[cmd.index('--max-filesize') + 1]), release.size - start)
                code = 0
                data = self.body[start:]
                if fault == 'permanent':
                    code, data = 28, data[:2]
                elif len(calls) == 1:
                    code, data = (56 if fault == 'reset' else 28), data[:4]
                    if fault == 'wrong':
                        start += 1
                    if fault == 'corrupt':
                        data = b'xxxx'
                elif fault == 'twice' and len(calls) == 2:
                    code, data = 18, data[:4]
                headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{release.size}\r\n\r\n'
                return subprocess.CompletedProcess(cmd, code, headers.encode() + data)

            with self.subTest(fault=fault), tempfile.TemporaryDirectory() as root, \
                    patch.object(updater, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
                    patch.object(subprocess, 'run', side_effect=fetch):
                if fault in ('permanent', 'corrupt'):
                    with self.assertRaises(ValueError):
                        updater.download(release, root)
                    self.assertEqual(list(Path(root).iterdir()), [])
                else:
                    self.assertEqual(updater.download(release, root).read_bytes(), self.body)
                self.assertEqual(calls, offsets)

    def test_parallel_ranges_resume_independently_including_short_tail(self):
        block = 1024 * 1024
        body = bytes(range(251)) * 13000
        release = updater.Release('v26.8', len(body), hashlib.sha256(body).hexdigest())
        calls = []

        def fetch(cmd, **kwargs):
            start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
            calls.append((start, end))
            self.assertEqual(int(cmd[cmd.index('--max-filesize') + 1]), end - start + 1)
            code, data = 0, body[start:end + 1]
            if start in (block, 3 * block):
                code, data = 28, data[:12345]
            headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{release.size}\r\n\r\n'
            return subprocess.CompletedProcess(cmd, code, headers.encode() + data)

        with tempfile.TemporaryDirectory() as root, \
                patch.object(updater, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
                patch.object(subprocess, 'run', side_effect=fetch):
            self.assertEqual(updater.download(release, root).read_bytes(), body)
            self.assertCountEqual(calls, [
                (0, block - 1), (block, 2 * block - 1), (block + 12345, 2 * block - 1),
                (2 * block, 3 * block - 1), (3 * block, len(body) - 1),
                (3 * block + 12345, len(body) - 1),
            ])

    def test_slow_probe_starts_one_distinct_range_and_refills_after_validation(self):
        block = 1024 * 1024
        body = b''.join(bytes([i]) * block for i in range(5))
        release = updater.Release('v26.11', len(body), hashlib.sha256(body).hexdigest())
        advanced = Event()
        calls, windows = [], []
        wait = updater.wait

        def observe(active, *, return_when, timeout=None):
            windows.append((len(active), timeout))
            return wait(active, return_when=return_when, timeout=timeout)

        def fetch(cmd, **kwargs):
            start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
            calls.append((start, end))
            if start == 0:
                self.assertTrue(advanced.wait(3), 'the slow first request blocked all other ranges')
            if start == 3 * block:
                advanced.set()
            headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{release.size}\r\n\r\n'
            return subprocess.CompletedProcess(cmd, 0, headers.encode() + body[start:end + 1])

        with tempfile.TemporaryDirectory() as root, \
                patch.object(updater, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
                patch.object(updater, 'wait', side_effect=observe), \
                patch.object(subprocess, 'run', side_effect=fetch):
            self.assertEqual(updater.download(release, root).read_bytes(), body)
        self.assertEqual(windows[:3], [(1, 0.75), (2, None), (3, None)])
        self.assertEqual(sum(timeout is not None for _, timeout in windows), 1)
        self.assertEqual(sorted(calls), [(i, i + block - 1) for i in range(0, len(body), block)])

    def test_late_probe_cannot_undo_backoff_when_its_neighbour_fails(self):
        block = 1024 * 1024
        body = b'x' * (5 * block)
        release = updater.Release('v26.11', len(body), hashlib.sha256(body).hexdigest())
        windows = []
        wait = updater.wait

        def observe(active, *, return_when, timeout):
            windows.append(sorted(active.values()))
            if len(windows) == 1:
                self.assertEqual(timeout, 0.75)
                return set(), set(active)
            self.assertIsNone(timeout)
            if len(windows) == 2:
                # Report the second request first, regardless of worker scheduling.
                return wait([f for f, job in active.items() if job[0] == block])
            return wait(active)

        def fetch(cmd, **kwargs):
            start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
            headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{release.size}\r\n\r\n'
            if start == block:
                return subprocess.CompletedProcess(cmd, 56, headers.encode() + b'x')
            return subprocess.CompletedProcess(cmd, 0, headers.encode() + body[start:end + 1])

        with tempfile.TemporaryDirectory() as root, \
                patch.object(updater, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
                patch.object(updater, 'wait', side_effect=observe), \
                patch.object(subprocess, 'run', side_effect=fetch):
            self.assertEqual(updater.download(release, root).read_bytes(), body)
        self.assertEqual([len(w) for w in windows], [1, 2, 1, 1, 1, 2])
        self.assertEqual(windows[3], [(block + 1, 2 * block - 1, 2)])

    def test_slow_range_does_not_block_healthy_slots(self):
        block = 1024 * 1024
        body = b''.join(bytes([i]) * block for i in range(5)) + b'tail'
        release = updater.Release('v26.8', len(body), hashlib.sha256(body).hexdigest())
        advanced = Event()

        def fetch(cmd, **kwargs):
            start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
            if start == block:
                self.assertTrue(advanced.wait(3), 'slow range blocked the next request')
            if start == 4 * block:
                advanced.set()
            headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{release.size}\r\n\r\n'
            return subprocess.CompletedProcess(cmd, 0, headers.encode() + body[start:end + 1])

        with tempfile.TemporaryDirectory() as root, \
                patch.object(updater, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
                patch.object(subprocess, 'run', side_effect=fetch):
            self.assertEqual(updater.download(release, root).read_bytes(), body)

    def test_concurrency_falls_on_interruptions_then_recovers_only_after_clean_ranges(self):
        block = 1024 * 1024
        body = b''.join(bytes([i]) * block for i in range(11))
        release = updater.Release('v26.8', len(body), hashlib.sha256(body).hexdigest())
        timeouts = set()

        def fetch(cmd, **kwargs):
            start, end = map(int, cmd[cmd.index('--range') + 1].split('-'))
            if start in (block, 2 * block) and start not in timeouts:
                timeouts.add(start)
                if start == block:
                    raise subprocess.TimeoutExpired('curl', 22)
                headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{release.size}\r\n\r\n'
                return subprocess.CompletedProcess(cmd, 56, headers.encode() + body[start:start + 7])
            headers = f'HTTP/2 206\r\nContent-Range: bytes {start}-{end}/{release.size}\r\n\r\n'
            return subprocess.CompletedProcess(cmd, 0, headers.encode() + body[start:end + 1])

        windows = []
        wait_all = updater.wait

        def observe(active, *, return_when, timeout=None):
            self.assertEqual(timeout, None if windows else 0.75)
            # Collect each wave in the coordinator, independent of worker execution order.
            windows.append(sorted(offset for offset, _, _ in active.values()))
            return wait_all(active)

        with tempfile.TemporaryDirectory() as root, \
                patch.object(updater, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
                patch.object(updater, 'wait', side_effect=observe), \
                patch.object(subprocess, 'run', side_effect=fetch):
            self.assertEqual(updater.download(release, root).read_bytes(), body)
            self.assertEqual([len(w) for w in windows], [1, 3, 1, 1, 1, 1, 2, 3])
            self.assertEqual(windows[0], [0])
            self.assertEqual(windows[1], [block, 2 * block, 3 * block])
            self.assertCountEqual(windows[2:4], [[block], [2 * block + 7]])
            self.assertEqual(windows[4:], [[4 * block], [5 * block], [6 * block, 7 * block],
                                           [8 * block, 9 * block, 10 * block]])

    def test_range_timeouts_respect_attempts_and_shared_deadline(self):
        release = self.latest()
        for times, attempts in [([0, 1, 2, 3], 3), ([0, 134, 135], 1)]:
            with tempfile.TemporaryDirectory() as root, \
                    patch.object(updater, 'github', side_effect=subprocess.TimeoutExpired('gh', 45)), \
                    patch.object(updater, 'monotonic', side_effect=times), \
                    patch.object(subprocess, 'run', side_effect=subprocess.TimeoutExpired('curl', 22)) as fetch:
                with self.assertRaises(TimeoutError):
                    updater.download(release, root)
                self.assertEqual(fetch.call_count, attempts)
                self.assertEqual(fetch.call_args.kwargs['timeout'], min(22, 135 - times[attempts]))
                self.assertEqual(list(Path(root).iterdir()), [])

    @unittest.skipUnless(sys.platform == 'win32', 'Windows one-file replacement')
    @patch.dict(os.environ, RM_UPDATE_TEST='1')
    def test_windows_replace_and_backup_in_isolated_directory(self):
        # Use a disposable target and a harmless Windows utility as the new EXE.
        with tempfile.TemporaryDirectory(prefix='panel [更新] ') as root:
            target = Path(root) / 'RouteMind.exe'
            target.write_bytes(b'old')
            stage = Path(root) / 'stage'
            stage.mkdir()
            staged = stage / 'RouteMind.exe'
            shutil.copyfile(Path(os.environ['SystemRoot']) / 'System32/where.exe', staged)
            release = updater.Release('v24.10', staged.stat().st_size, hashlib.sha256(staged.read_bytes()).hexdigest())
            with patch.object(sys, 'frozen', True, create=True), patch.object(sys, 'executable', str(target)):
                with target.open('rb'):
                    proc = updater.restart(staged, release)
                _, error = proc.communicate(timeout=35)
                self.assertEqual(proc.returncode, 0, error)
            self.assertEqual((stage / 'previous.exe').read_bytes(), b'old')
            self.assertEqual(hashlib.sha256(target.read_bytes()).hexdigest(), release.sha256)

    def test_packaged_versions_match(self):
        import desktop
        manifest = Path(__file__).with_name('browser') / 'manifest.json'
        self.assertEqual(json.loads(manifest.read_text(encoding='utf-8'))['version'], desktop.VERSION)
        helper = Path(__file__).with_name('tools') / 'helper/main.go'
        self.assertIn(f'const Version = "{desktop.VERSION}"', helper.read_text(encoding='utf-8'))
