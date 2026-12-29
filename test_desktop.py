"""Exercise desktop status without starting Tk, a helper, or the installed application."""
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch

import desktop


class WebExtensionTests(unittest.TestCase):
    def test_export_matches_bundle_and_does_not_overwrite(self):
        with TemporaryDirectory() as root:
            parent = Path(root)
            folder = desktop.export_web_extension(parent)
            manifest = json.loads((folder / 'manifest.json').read_text(encoding='utf-8'))
            self.assertEqual(manifest['version'], desktop.VERSION)
            self.assertCountEqual([p.name for p in folder.iterdir()], desktop.WEB_FILES)
            for file in folder.iterdir():
                self.assertEqual(file.read_bytes(), Path(__file__).with_name('browser').joinpath(file.name).read_bytes())
            (folder / 'page.js').write_bytes(b'user data')
            with self.assertRaises(FileExistsError):
                desktop.export_web_extension(parent)
            self.assertEqual((folder / 'page.js').read_bytes(), b'user data')

    def test_interrupted_export_cleans_only_its_own_files(self):
        original = Path.open
        def fail(path, mode='r', *args, **kwargs):
            if mode == 'xb' and path.name == 'popup.css':
                raise OSError('disk full')
            return original(path, mode, *args, **kwargs)
        with TemporaryDirectory() as root, patch.object(Path, 'open', fail):
            with self.assertRaisesRegex(OSError, 'disk full'):
                desktop.export_web_extension(Path(root))
            self.assertEqual(list(Path(root).iterdir()), [])

    def test_cancel_export_leaves_disk_untouched(self):
        with patch.object(desktop.filedialog, 'askdirectory', return_value=''), \
                patch.object(desktop, 'export_web_extension') as export:
            desktop.Panel.export_browser(Mock(), Mock())
            export.assert_not_called()


class PanelUpdateTests(unittest.TestCase):
    def test_only_close_after_verified_download_and_replacement_worker_start(self):
        for error, launch_error in [(OSError(), None), (None, OSError()), (None, None)]:
            panel = Mock()
            with patch.object(desktop.updater, 'restart', side_effect=launch_error) as restart, \
                    patch.object(desktop, 'messagebox') as dialogs:
                desktop.Panel.finish_download(panel, 'release', 'staged', error)
                self.assertEqual(restart.called, error is None)
                self.assertEqual(panel.destroy.called, not (error or launch_error))
                self.assertEqual(dialogs.showerror.called, bool(error or launch_error))


class DesktopStatusTests(unittest.TestCase):
    def test_live_requires_session_and_installed_image_marker(self):
        with patch.object(desktop, '_run_marker', return_value='image'), \
                patch.object(desktop, '_mutex_exists') as exists:
            for locks, expected in [([False], 'stopped'), ([True, False], 'busy'), ([True, True], 'live')]:
                exists.side_effect = locks
                self.assertEqual(desktop.helper_state(), expected)

    def test_image_removed_during_refresh_is_not_live(self):
        with patch.object(desktop, '_mutex_exists', return_value=True), \
                patch.object(desktop, '_run_marker', side_effect=FileNotFoundError):
            self.assertEqual(desktop.helper_state(), 'busy')

    def test_refresh_reads_once_and_clears_stale_port_while_helper_is_running(self):
        panel = Mock()
        offline = desktop.shell_integration.ShellIntegrationError('offline')
        with patch.object(desktop, 'installed', return_value=desktop.VERSION), \
                patch.object(desktop, 'helper_state', return_value='live'), \
                patch.object(desktop.shell_integration, 'fetch_active_port', side_effect=[7890, offline, 7891]) as fetch:
            for expected, connection in [('7890', '核心已连接'), ('', '端口暂不可用'), ('7891', '核心已连接')]:
                desktop.Panel.refresh(panel)
                panel.status.config.assert_called_with(text=f'助手 {desktop.VERSION} · 运行中')
                panel.connection.config.assert_called_with(text=connection)
                text = panel.port.config.call_args.kwargs['text']
                self.assertEqual(text, f'当前 PowerShell 代理：127.0.0.1:{expected}' if expected else '')
            self.assertEqual(fetch.call_count, 3)

    def test_copy_rechecks_helper_and_preserves_clipboard_when_unavailable(self):
        panel = Mock()
        offline = desktop.shell_integration.ShellIntegrationError('offline')
        with patch.object(desktop, 'installed', side_effect=['', '26.6', '26.6', desktop.VERSION, desktop.VERSION]), \
                patch.object(desktop, 'helper_state', side_effect=['busy', 'stopped', 'live', 'live']), \
                patch.object(desktop.shell_integration, 'fetch_active_port', side_effect=[offline, 17891]) as fetch, \
                patch.object(desktop, 'messagebox') as dialogs:
            for _ in range(3):
                desktop.Panel.copy_session(panel)
                fetch.assert_not_called()
            desktop.Panel.copy_session(panel)
            panel.clipboard_clear.assert_not_called()
            panel.clipboard_append.assert_not_called()
            self.assertEqual(dialogs.showerror.call_count, 4)
            desktop.Panel.copy_session(panel)
            panel.clipboard_clear.assert_called_once_with()
            panel.clipboard_append.assert_called_once_with(desktop.shell_integration.session_script_for_port(17891))
            dialogs.showinfo.assert_called_once()
            self.assertEqual(fetch.call_count, 2)

    def test_unconfirmed_installations_ignore_an_unrelated_listener(self):
        for version, state, label in [('', 'live', '未安装'), ('26.6', 'busy', '会话已占用'), ('26.6', 'stopped', '已停止')]:
            panel = Mock()
            with patch.object(desktop, 'installed', return_value=version), \
                    patch.object(desktop, 'helper_state', return_value=state), \
                    patch.object(desktop.shell_integration, 'fetch_active_port') as fetch:
                desktop.Panel.refresh(panel)
                self.assertIn(label, panel.status.config.call_args.kwargs['text'])
                panel.port.config.assert_called_with(text='')
                fetch.assert_not_called()
