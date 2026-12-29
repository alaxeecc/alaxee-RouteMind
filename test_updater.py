import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
import subprocess
import tempfile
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
            if start == 1048576 and calls.count(start) == 1:
                return subprocess.CompletedProcess(cmd, 28, b'000')
            return subprocess.CompletedProcess(cmd, 0, body[start:end + 1] + b'206')

        with tempfile.TemporaryDirectory() as root, patch.object(updater, 'github', side_effect=interrupted), \
                patch.object(subprocess, 'run', side_effect=part):
            self.assertEqual(updater.download(release, root).read_bytes(), body)
            self.assertCountEqual(calls, [i * 1048576 for i in (0, 1, 1, 2, 3, 4)])

    def test_fallback_rejects_ignored_ranges_truncation_and_corruption(self):
        release = self.latest()
        for data, attempts in [(self.body + b'200', 1), (b'x206', 3), (b'x' * release.size + b'206', 1)]:
            with tempfile.TemporaryDirectory() as root, \
                    patch.object(updater, 'github', side_effect=subprocess.CalledProcessError(1, 'gh')), \
                    patch.object(subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, data)) as fetch:
                with self.assertRaises(ValueError):
                    updater.download(release, root)
                self.assertEqual(fetch.call_count, attempts)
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
        helper = Path(__file__).with_name('tools') / 'helper/main.go'
        self.assertIn(f'const Version = "{desktop.VERSION}"', helper.read_text(encoding='utf-8'))
