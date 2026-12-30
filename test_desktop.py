"""Exercise desktop layout and status without starting a helper or the installed application."""
import json
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch

import desktop
import models_window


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


class ModelsWindowTests(unittest.TestCase):
    def setUp(self):
        self.connect = self.enterContext(patch.object(models_window.socket, 'create_connection'))

    def test_cancel_does_not_contact_helper_or_launch_browser(self):
        with patch.object(desktop.messagebox, 'askokcancel', return_value=False), \
                patch.object(desktop, 'installed') as installed, \
                patch.object(desktop.shell_integration, 'fetch_active_port') as fetch, \
                patch.object(models_window, 'open_window') as launch:
            for direct in (True, False):
                desktop.Panel.open_models_window(Mock(), Mock(), direct=direct)
            installed.assert_not_called()
            fetch.assert_not_called()
            launch.assert_not_called()

    def test_confirm_requires_live_helper_and_fresh_port_each_time(self):
        with patch.object(desktop, 'messagebox') as dialogs, \
                patch.object(desktop, 'installed', side_effect=['', '26.9', '26.9', '26.9', '26.9', '26.9']), \
                patch.object(desktop, 'helper_state', side_effect=['busy', 'stopped', 'live', 'live', 'live']), \
                patch.object(desktop.shell_integration, 'fetch_active_port', side_effect=[
                    desktop.shell_integration.ShellIntegrationError('offline'), 8123, 8124]) as fetch, \
                patch.object(models_window, 'open_window', side_effect=[FileNotFoundError(), None]) as launch:
            for direct in (False, True, False):
                desktop.Panel.open_models_window(Mock(), Mock(), direct=direct)
            fetch.assert_not_called()
            desktop.Panel.open_models_window(Mock(), Mock(), direct=True)
            launch.assert_not_called()
            desktop.Panel.open_models_window(Mock(), Mock(), direct=False)
            launch.assert_called_once_with(8123, direct=False)
            self.assertIn('https://huggingface.co/\n', dialogs.askokcancel.call_args.args[1])
            self.assertIn('禁用 HTTP/2', dialogs.askokcancel.call_args.args[1])
            desktop.Panel.open_models_window(Mock(), Mock(), direct=True)
            launch.assert_called_with(8124, direct=True)
            self.assertIn('https://huggingface.co/models\n', dialogs.askokcancel.call_args.args[1])
            self.assertIn('默认协议', dialogs.askokcancel.call_args.args[1])
            self.assertEqual(dialogs.showerror.call_count, 5)
            self.assertEqual(dialogs.askokcancel.call_count, 6)

    def test_edge_must_be_in_a_system_install_directory(self):
        with TemporaryDirectory() as root, patch.dict(models_window.os.environ, {
                'ProgramFiles(x86)': '', 'ProgramFiles': 'relative', 'ProgramW6432': root}):
            with self.assertRaises(FileNotFoundError):
                models_window.system_edge()
            edge = Path(root) / 'Microsoft/Edge/Application/msedge.exe'
            edge.parent.mkdir(parents=True)
            edge.touch()
            self.assertEqual(models_window.system_edge(), edge)

    def test_only_explicit_loopback_port_and_public_home(self):
        for bad in (True, None, 0, -1, 65536, '1234', '1 --disable-web-security'):
            with self.assertRaises(ValueError):
                models_window.arguments(Path('example'), bad)
        for port in (1, 65535):
            self.assertEqual(models_window.arguments(Path('test profile'), port), [
                '--user-data-dir=test profile', '--inprivate', '--disable-http2', '--no-first-run',
                '--disable-background-mode', '--disable-sync', '--no-default-browser-check',
                '--edge-skip-compat-layer-relaunch', f'--proxy-server=http://127.0.0.1:{port}',
                'https://huggingface.co/',
            ])

    def test_direct_mode_uses_only_the_fixed_models_url_and_default_protocol(self):
        profile = Path('test profile')
        for invalid in ('https://example.org/', '--disable-web-security', None, 1, 0):
            with self.assertRaises(ValueError):
                models_window.arguments(profile, 8123, direct=invalid)
        expected = models_window.arguments(profile, 8123, direct=False)
        expected.remove('--disable-http2')
        expected[-1] = 'https://huggingface.co/models'
        self.assertEqual(models_window.arguments(profile, 8123, direct=True), expected)
        for bad in (True, 0, 65536, '1234'):
            with self.assertRaises(ValueError):
                models_window.arguments(profile, bad, direct=True)

    def test_unreachable_port_never_launches_or_falls_back(self):
        with TemporaryDirectory() as root, patch.object(models_window.tempfile, 'tempdir', root), \
                patch.object(models_window, 'system_edge', return_value=Path('msedge.exe')), \
                patch.object(models_window.subprocess, 'Popen') as popen:
            with self.assertRaises(ValueError):
                models_window.open_window(True)
            self.connect.assert_not_called()
            self.connect.side_effect = TimeoutError()
            with self.assertRaisesRegex(OSError, '端口无法连接'):
                models_window.open_window(8123, direct=True)
            self.connect.assert_called_once_with(('127.0.0.1', 8123), timeout=0.5)
            popen.assert_not_called()
            self.assertEqual(list(Path(root).iterdir()), [])

    @unittest.skipUnless(models_window.os.name == 'nt', 'Windows only')
    def test_locked_profile_is_kept_intact_until_released(self):
        with TemporaryDirectory() as root, patch.object(models_window.time, 'sleep'):
            profile = Path(root) / 'temp'
            profile.mkdir()
            original = profile.lstat()
            (profile / 'keep').touch()
            with (profile / 'lock').open('wb'):
                models_window._cleanup(profile, original)
                self.assertTrue((profile / 'keep').is_file())
            models_window._cleanup(profile, original)
            self.assertEqual(list(Path(root).iterdir()), [])

    @unittest.skipUnless(models_window.os.name == 'nt', 'Windows only')
    def test_bundled_dll_directory_restored_even_if_launch_fails(self):
        with patch.object(models_window.sys, '_MEIPASS', 'bundle', create=True), \
                patch.object(models_window.ctypes, 'WinDLL') as dll, \
                patch.object(models_window.subprocess, 'Popen', side_effect=OSError()):
            with self.assertRaises(OSError):
                models_window._launch(Path('msedge.exe'), [])
            calls = dll.return_value.SetDllDirectoryW.call_args_list
            self.assertEqual([c.args for c in calls], [(None,), ('bundle',)])

    def test_temp_profile_lives_until_its_process_exits(self):
        edge = Path('system') / 'msedge.exe'
        with TemporaryDirectory(prefix='models window ') as root, \
                patch.object(models_window.tempfile, 'tempdir', root), \
                patch.object(models_window, 'system_edge', return_value=edge), \
                patch.object(models_window.subprocess, 'Popen') as popen, \
                patch.object(models_window.threading, 'Thread') as thread:
            profiles = []
            for direct in (True, False):
                models_window.open_window(8123, direct=direct)
                profile = Path(popen.call_args.args[0][1].removeprefix('--user-data-dir='))
                self.assertTrue(profile.parent.samefile(root))
                self.assertEqual(list(profile.iterdir()), [])
                self.assertNotIn(profile, profiles)
                profiles.append(profile)
                popen.assert_called_with([str(edge), *models_window.arguments(profile, 8123, direct=direct)],
                                         cwd=edge.parent)
                (profile / 'test').touch()
            popen.return_value.wait.assert_not_called()
            for index, invocation in enumerate(thread.call_args_list):
                self.assertTrue(profiles[index].exists())
                invocation.kwargs['target']()
                self.assertFalse(profiles[index].exists())
            self.assertEqual(popen.return_value.wait.call_count, 2)
            popen.return_value.kill.assert_not_called()
            popen.return_value.terminate.assert_not_called()

    def test_start_failure_and_directory_replacement(self):
        with TemporaryDirectory() as root, patch.object(models_window.tempfile, 'tempdir', root), \
                patch.object(models_window, 'system_edge', return_value=Path('msedge.exe')), \
                patch.object(models_window.subprocess, 'Popen', side_effect=OSError()):
            other = Path(root) / 'unrelated'
            other.mkdir()
            with self.assertRaises(OSError):
                models_window.open_window(1234)
            self.assertEqual(list(Path(root).iterdir()), [other])
            original = other.lstat()
            other.rename(Path(root) / 'moved')
            other.mkdir()
            (other / 'keep').touch()
            models_window._cleanup(other, original)
            self.assertTrue((other / 'keep').exists())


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


@unittest.skipUnless(models_window.os.name == 'nt', 'Windows only')
class PanelLayoutTests(unittest.TestCase):
    def test_scaled_panel_keeps_web_assistant_and_other_actions_visible(self):
        tk = desktop.tk
        initialize = tk.Tk.__init__

        def transparent_panel(panel):
            initialize(panel)
            panel.attributes('-alpha', 0)
            panel.tk.call('tk', 'scaling', 192 / 72)

        def buttons(parent):
            for child in parent.winfo_children():
                if isinstance(child, tk.Button):
                    yield child
                yield from buttons(child)

        def visible_actions(window):
            window.update()
            actions = {widget['text']: widget for widget in buttons(window)}
            for name, widget in actions.items():
                with self.subTest(button=name):
                    self.assertTrue(widget.winfo_ismapped())
                    self.assertGreaterEqual(widget.winfo_width(), widget.winfo_reqwidth())
                    self.assertGreaterEqual(widget.winfo_height(), widget.winfo_reqheight())
            return actions

        with patch.object(tk.Tk, '__init__', transparent_panel), patch.object(desktop.Panel, 'after'), \
                patch.object(desktop, 'installed', return_value=desktop.VERSION), \
                patch.object(desktop, 'helper_state', return_value='live'), \
                patch.object(desktop.shell_integration, 'fetch_active_port', return_value=8123):
            panel = desktop.Panel()
            self.addCleanup(panel.destroy)
            panel.refresh()
            actions = visible_actions(panel)
            self.assertIn('网页助手', actions)
            self.assertIn(panel.update_button, actions.values())
            with patch.object(tk.Toplevel, 'grab_set'), \
                    patch.object(panel, 'open_models_window') as open_window, \
                    patch.object(panel, 'export_browser') as export:
                actions['网页助手'].invoke()
                dialog, = (w for w in panel.winfo_children() if isinstance(w, tk.Toplevel))
                dialog.attributes('-alpha', 0)
                choices = visible_actions(dialog)
                choices['直达 Models…'].invoke()
                open_window.assert_called_once_with(dialog, direct=True)
                open_window.reset_mock()
                choices['用兼容窗口打开首页…'].invoke()
                open_window.assert_called_once_with(dialog, direct=False)
                choices['导出网页助手…'].invoke()
                export.assert_called_once_with(dialog)
                choices['关闭'].invoke()
                self.assertFalse(dialog.winfo_exists())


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
