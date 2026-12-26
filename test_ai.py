import socket
import tempfile
import tkinter as tk
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

import desktop
import shell_integration as si


class OverridePanelTests(unittest.TestCase):
    def setUp(self):
        # Exercise the real callbacks, without Tk, the system clipboard or an installed helper.
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(patch.multiple(desktop, DATA=root, PAUSE=root / 'pause-probes',
                                         HELPER=root / 'bundled.exe', INSTALLED=root / 'installed.exe'))
        desktop.HELPER.write_bytes(b'new')
        desktop.INSTALLED.write_bytes(b'new')
        self.installed = self.enterContext(patch.object(desktop, 'installed', return_value=desktop.VERSION))
        self.live = self.enterContext(patch.object(desktop, 'running', return_value=True))
        self.busy = self.enterContext(patch.object(desktop, '_session_busy', return_value=False))
        self.ready = self.enterContext(patch.object(desktop, 'override_ready', return_value=False))
        self.panel = Mock(manager=None, busy=False, proxies={}, marker='')
        self.panel.group.get.return_value = 'Smart'
        self.widgets = []

        class Widget(dict):
            config = configure = dict.update

            def pack(self, **kwargs):
                pass

        def widget(parent, **options):
            item = Widget(options)
            self.widgets.append(item)
            return item

        self.panel.manage_button = Widget(state='normal')
        widgets = self.enterContext(patch.object(desktop, 'tk', TclError=tk.TclError))
        self.enterContext(patch.object(desktop, 'ttk'))
        widgets.Frame.side_effect = widgets.Label.side_effect = widgets.Button.side_effect = widget
        self.win = widgets.Toplevel.return_value

    def matching(self, text):
        return [item for item in self.widgets if text in item.get('text', '')]

    def tick(self):
        delay, refresh = self.win.after.call_args.args
        self.assertEqual(delay, 1000)
        refresh()

    def test_override_revision_requires_a_single_exact_marker(self):
        name = 'RM-覆写版本-26'
        current = dict(type='Selector', hidden=True, all=['PASS', 'REJECT', 'DIRECT'])
        for proxies, expected in [
            ({}, ''), ({'RM-覆写版本-0': {}, 'RM-覆写版本-025': {}}, ''),
            ({name: current, 'RM-覆写版本-custom': {}, 'RM-覆写版本-+26': {}}, desktop.OVERRIDE_REVISION),
            ({name: dict(current, all=['PASS', 'DIRECT', 'REJECT'])}, 'v26'),
            ({name: dict(current, all=['REJECT', 'DIRECT', 'PASS', 'DNS'])}, 'v26'),
            ({name: dict(current, all=['PASS', 'DIRECT', 'REJECT', 'REJECT'])}, 'v26'),
            ({name: dict(current, all=['DIRECT'])}, 'v26'),
            ({name: dict(current, all=['DIRECT', 'REJECT'])}, 'v26'),
            ({name: dict(current, all=['DIRECT', 'REJECT', 'REJECT'])}, 'v26'),
            ({name: dict(all=['REJECT', 'DIRECT', 'PASS'])}, 'v26'),
            ({name: dict(current, hidden=False)}, 'v26'),
            ({name: dict(current, type='Fallback')}, 'v26'), ({name: {}}, 'v26'), ({name: None}, 'v26'),
            ({name: current, 'RM-覆写版本-24': {}}, 'v24'), ({'RM-覆写版本-24': {}}, 'v24'),
        ]:
            with self.subTest(proxies=proxies):
                self.assertEqual(desktop.override_version(proxies), expected)

    def test_management_guides_override_upgrade(self):
        for marker, probe, message in [
            ('', False, '先启动助手'), ('v24', True, '关闭旧卡片并从原始配置重载'),
            ('v24', True, desktop.OVERRIDE_REFRESH), ('v24', False, desktop.OVERRIDE_REFRESH),
            ('v25', True, desktop.OVERRIDE_REFRESH), ('v25', False, desktop.OVERRIDE_REFRESH),
            (desktop.OVERRIDE_REVISION, True, f'已检测到 {desktop.OVERRIDE_REVISION} 覆写'),
            (desktop.OVERRIDE_REVISION, False, '未检测到测速分组'),
            ('v26', True, desktop.OVERRIDE_REFRESH), ('v26', False, desktop.OVERRIDE_REFRESH),
        ]:
            with self.subTest(marker=marker, probe=probe):
                self.widgets.clear()
                self.panel.manager = None
                self.panel.marker = marker
                self.panel.proxies = {'RM-测速': {}} if probe else {}
                desktop.Panel.manage(self.panel)
                header, = self.matching('运行中')
                self.assertEqual(header['text'].split('·')[-1].strip(), '覆写 ' + (marker or '未检测到'))
                self.assertTrue(self.matching(message))
                self.assertEqual(bool(self.matching(desktop.OVERRIDE_REFRESH)), marker in ('v24', 'v25', 'v26'))

    def test_diagnosis_requires_current_override(self):
        self.panel.snapshot = ('dns', {}, 0, 'rule')
        self.panel.groups = {'Smart': []}
        self.panel.hide_names.get.return_value = False
        self.panel.updated = '12:00'
        diag = Mock(panel=self.panel)
        for marker, message, ready in [
            ('v24', desktop.OVERRIDE_REFRESH, False),
            ('', f'请检查 {desktop.OVERRIDE_REVISION} 覆写', False),
            ('v25', desktop.OVERRIDE_REFRESH, False),
            ('v26', desktop.OVERRIDE_REFRESH, False),
            (desktop.OVERRIDE_REVISION, 'v26 已移除 AI 专线、网站分档和网页竞速', True),
            ('v27', '请先更新面板和助手', False),
        ]:
            with self.subTest(marker=marker):
                self.panel.marker = marker
                self.panel.proxies = {}
                desktop.Diagnostic.render(diag)
                self.assertIn(message, diag.guide.config.call_args.kwargs['text'])
                self.assertIs(diag.ready, ready)

    def test_management_rechecks_both_addresses_at_click_and_refresh(self):
        desktop.Panel.manage(self.panel)
        self.assertTrue(self.matching('运行中'))
        self.assertFalse(self.matching('重装助手'))
        self.assertTrue(self.matching('覆写服务未就绪'))
        main, = self.matching('复制地址')
        dns, = self.matching('复制 DNS 关闭地址')
        for btn in (main, dns):
            self.assertEqual(btn['state'], 'disabled')
        self.ready.return_value = True
        self.tick()
        self.assertFalse(self.matching('覆写服务未就绪'))
        for btn, url in [(main, desktop.OVERRIDE), (dns, desktop.DNS_OFF)]:
            self.assertEqual(btn['state'], 'normal')
            btn['command']()
            self.win.clipboard_append.assert_called_with(url)
            self.assertEqual(btn['text'], '已复制')
        self.ready.return_value = False
        self.win.clipboard_append.reset_mock()
        self.win.clipboard_clear.reset_mock()
        for btn in (main, dns):
            btn['command']()
            self.assertEqual(btn['text'], '服务未就绪')
        self.win.clipboard_clear.assert_not_called()
        self.win.clipboard_append.assert_not_called()
        self.tick()
        self.assertEqual((main['text'], dns['text']), ('复制地址', '复制 DNS 关闭地址'))
        self.assertEqual((main['state'], dns['state']), ('disabled', 'disabled'))
        self.assertTrue(self.matching('覆写服务未就绪'))

    def test_same_version_different_build_offers_reinstall(self):
        desktop.INSTALLED.write_bytes(b'old')  # Same length as the bundled helper.
        for live in (True, False):
            with self.subTest(live=live):
                self.panel.manager = None
                self.widgets.clear()
                self.live.return_value = live
                desktop.Panel.manage(self.panel)
                self.assertEqual(self.matching('复制地址')[0]['state'], 'disabled')
                reinstall, = [item for item in self.matching('重装助手') if 'command' in item]
                reinstall['command']()
                self.panel.execute.assert_called_once_with('--install')
                self.panel.execute.reset_mock()

    def test_management_does_not_offer_addresses_when_stopped(self):
        self.live.return_value = False
        for version, busy, text in [(desktop.VERSION, False, '已停止'), ('', False, '助手未安装'),
                                    (desktop.VERSION, True, '会话占用，实例未确认')]:
            self.installed.return_value = version
            self.busy.return_value = busy
            self.panel.manager = None
            self.widgets.clear()
            desktop.Panel.manage(self.panel)
            header, = self.matching(text)
            self.assertEqual(header['text'].split('·')[0].strip(), f'助手 {version} {text}' if version else text)
            self.assertTrue(self.matching('启动助手' if version else '安装并启动'))
            self.assertFalse(self.matching('重装助手'))
            self.assertEqual(self.matching('复制地址')[0]['state'], 'disabled')
            self.assertFalse(any('command' in item for item in self.matching('复制 DNS 关闭地址')))
            self.ready.assert_not_called()

    def test_powershell_copy_uses_validated_port_and_local_script(self):
        port = 7890
        expected = si.session_script_for_port(port)
        self.ready.return_value = True
        with patch.object(desktop.shell_integration, 'fetch_active_port', return_value=port) as fetch:
            desktop.Panel.manage(self.panel)
            shell, = [item for item in self.matching('复制当前代理命令') if 'command' in item]
            self.assertEqual(shell['state'], 'normal')
            shell['command']()
            fetch.assert_called_once_with()
            self.win.clipboard_append.assert_called_with(expected)
            self.assertEqual(shell['text'], '已复制 · 在 PowerShell 粘贴执行')

    def test_powershell_copy_reports_port_error_without_touching_clipboard(self):
        self.ready.return_value = True
        with patch.object(
            desktop.shell_integration,
            'fetch_active_port',
            side_effect=si.ShellIntegrationError('端口无效'),
        ), patch.object(desktop.messagebox, 'showerror') as showerror:
            desktop.Panel.manage(self.panel)
            shell, = [item for item in self.matching('复制当前代理命令') if 'command' in item]
            shell['command']()
            showerror.assert_called_once()
            self.win.clipboard_clear.assert_not_called()
            self.win.clipboard_append.assert_not_called()

    def test_powershell_copy_rechecks_service_and_reports_clipboard_error(self):
        self.ready.return_value = True
        with patch.object(desktop.shell_integration, 'fetch_active_port', return_value=7890) as fetch, \
                patch.object(desktop.messagebox, 'showerror') as showerror:
            desktop.Panel.manage(self.panel)
            shell, = [item for item in self.matching('复制当前代理命令') if 'command' in item]
            self.ready.return_value = False
            shell['command']()
            self.assertEqual(shell['state'], 'disabled')
            self.assertEqual(shell['text'], '服务未就绪')
            fetch.assert_not_called()
            self.win.clipboard_clear.assert_not_called()
            self.win.clipboard_append.assert_not_called()

            self.ready.return_value = True
            self.tick()
            self.assertEqual(shell['text'], '复制当前代理命令')
            self.win.clipboard_append.side_effect = tk.TclError('clipboard unavailable')
            shell['command']()
            fetch.assert_called_once_with()
            showerror.assert_called_once()
            self.assertEqual(shell['state'], 'normal')


class ActualTkShellIntegrationTests(unittest.TestCase):
    """Exercise the real management window with isolated profile paths."""

    def setUp(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.documents = root / 'Documents'
        self.profile_51 = self.documents / 'WindowsPowerShell' / 'profile.ps1'
        self.profile_7 = self.documents / 'PowerShell' / 'profile.ps1'
        self.profile_51.parent.mkdir(parents=True)
        self.profile_7.parent.mkdir(parents=True)
        self.state_root = root / 'state'
        self.enterContext(patch.multiple(
            desktop,
            DATA=root,
            PAUSE=root / 'pause-probes',
            HELPER=root / 'bundled.exe',
            INSTALLED=root / 'installed.exe',
        ))
        desktop.HELPER.write_bytes(b'new')
        desktop.INSTALLED.write_bytes(b'new')
        self.installed = self.enterContext(patch.object(desktop, 'installed', return_value=desktop.VERSION))
        self.live = self.enterContext(patch.object(desktop, 'running', return_value=True))
        self.enterContext(patch.object(desktop, '_session_busy', return_value=False))
        self.enterContext(patch.object(desktop, 'override_ready', return_value=False))
        self.enterContext(patch.object(si, '_discover_profile_paths', return_value=[self.profile_51, self.profile_7]))
        self.enterContext(patch.object(si, '_state_root', return_value=self.state_root))
        probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        probe.bind(('127.0.0.1', 0))
        self.helper_port = probe.getsockname()[1]
        probe.close()
        self.enterContext(patch.object(si, 'HELPER_PORT', self.helper_port))
        self.showinfo = self.enterContext(patch.object(desktop.messagebox, 'showinfo'))
        self.showerror = self.enterContext(patch.object(desktop.messagebox, 'showerror'))
        # Start the real panel but never schedule its live core query.
        self.enterContext(patch.object(desktop.Panel, 'update_data'))
        try:
            self.root = desktop.Panel()
        except tk.TclError as error:
            if 'display' in str(error).lower():
                self.skipTest(f'Tk display unavailable: {error}')
            raise
        self.root.withdraw()
        self.addCleanup(self.root.destroy)

    def open_manage(self):
        self.root.manage_button.invoke()
        window = self.root.manager
        self.assertIsNotNone(window)
        window.update_idletasks()
        return window

    @staticmethod
    def button_map(window):
        buttons = {}

        def walk(widget):
            for child in widget.winfo_children():
                if isinstance(child, tk.Button):
                    buttons.setdefault(str(child.cget('text')), []).append(child)
                walk(child)

        walk(window)
        return buttons

    def test_actual_tk_enable_disable_roundtrip_with_isolated_profiles(self):
        original_51 = b"# user 51\r\nWrite-Output 'keep'\r\n"
        original_7 = b'# user 7\n'
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)
        window = self.open_manage()
        buttons = self.button_map(window)
        enable = buttons['启用自动接入'][0]
        disable = buttons['撤销自动接入'][0]
        self.assertEqual(str(enable.cget('state')), 'normal')
        self.assertEqual(str(disable.cget('state')), 'normal')

        enable.invoke()
        self.root.update()
        self.showinfo.assert_called_once()
        self.showerror.assert_not_called()
        raw_51 = self.profile_51.read_bytes()
        raw_7 = self.profile_7.read_bytes()
        self.assertTrue(raw_51.startswith(original_51))
        self.assertTrue(raw_7.startswith(original_7))
        self.assertIn(si.BLOCK_BEGIN.encode('ascii'), raw_51)
        self.assertIn(si.BLOCK_BEGIN.encode('ascii'), raw_7)
        self.assertIn(f'http://127.0.0.1:{self.helper_port}/shell-port'.encode('ascii'), raw_51)
        self.assertTrue((self.state_root / 'state.json').is_file())

        disable.invoke()
        self.root.update()
        self.assertEqual(self.showinfo.call_count, 2)
        self.showerror.assert_not_called()
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)

    def test_actual_tk_disable_works_without_helper(self):
        original_51 = b'# user 51\n'
        self.profile_51.write_bytes(original_51)
        self.assertTrue(si.enable())
        self.assertIn(si.BLOCK_BEGIN.encode('ascii'), self.profile_51.read_bytes())
        self.installed.return_value = ''
        self.live.return_value = False

        window = self.open_manage()
        buttons = self.button_map(window)
        self.assertIn('撤销自动接入', buttons)
        disable = buttons['撤销自动接入'][0]
        self.assertEqual(str(disable.cget('state')), 'normal')
        disable.invoke()
        self.root.update()
        self.showerror.assert_not_called()
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertFalse(self.profile_7.exists())

    def test_actual_tk_signed_profile_reports_failure_without_modification(self):
        signed = b'# SIG # Begin signature block\n# SIG # End signature block\n'
        self.profile_7.write_bytes(signed)
        window = self.open_manage()
        self.button_map(window)['启用自动接入'][0].invoke()
        self.showerror.assert_called_once()
        self.showinfo.assert_not_called()
        self.assertFalse(self.profile_51.exists())
        self.assertEqual(self.profile_7.read_bytes(), signed)
