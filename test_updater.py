import hashlib
import json
import os
from pathlib import Path
import shutil
import sys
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
