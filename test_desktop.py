"""Exercise desktop layout and status without starting a helper or the installed application."""
import os
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from unittest.mock import Mock, patch

import desktop


@unittest.skipUnless(os.name == 'nt', 'Windows only')
class PanelLayoutTests(unittest.TestCase):
    def test_scaled_panel_keeps_only_proxy_and_helper_actions_visible(self):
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

        with (
            TemporaryDirectory() as root,
            patch.object(desktop, 'DATA', Path(root)),
            patch.object(tk.Tk, '__init__', transparent_panel),
            patch.object(desktop.Panel, 'after'),
            patch.object(desktop, 'installed', return_value=desktop.VERSION) as installed,
            patch.object(desktop, 'helper_build_matches', return_value=True),
            patch.object(desktop, 'helper_state', return_value='live') as state,
            patch.object(desktop.shell_integration, 'fetch_active_port', return_value=8123),
            patch.object(desktop.shell_integration, 'strategy_status', return_value={'applied': False}),
        ):
            panel = desktop.Panel()
            self.addCleanup(panel.destroy)
            panel.refresh()
            actions = visible_actions(panel)
            self.assertCountEqual(actions, ['助手管理', '立即刷新', '复制当前代理命令', '启用自动接入', '撤销自动接入'])
            with patch.object(panel, 'run_operation') as run:
                actions['启用自动接入'].invoke()
                self.assertIs(run.call_args.args[0], desktop.shell_integration.enable)
                actions['撤销自动接入'].invoke()
                self.assertIs(run.call_args.args[0], desktop.shell_integration.disable)
            for version, running, expected in [
                ('', 'stopped', ['安装/升级并启动']),
                (desktop.VERSION, 'stopped', ['启动助手', '卸载助手']),
                (desktop.VERSION, 'live', ['回退上一版本', '卸载助手']),
            ]:
                installed.return_value = version
                state.return_value = running
                if running == 'live':
                    (desktop.DATA / 'routemind-helper.exe.previous').touch()
                actions['助手管理'].invoke()
                dialog = panel.manager
                dialog.attributes('-alpha', 0)
                self.assertCountEqual(visible_actions(dialog), expected)
                dialog.destroy()


class DesktopStatusTests(unittest.TestCase):
    def test_packaged_versions_match(self):
        helper = Path(__file__).with_name('tools') / 'helper/main.go'
        self.assertIn(f'const Version = "{desktop.VERSION}"', helper.read_text(encoding='utf-8'))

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
                patch.object(desktop.shell_integration, 'strategy_status', side_effect=[
                    {'applied': True, 'web': {'current': 'A'}, 'idm': {'current': 'B'}}, offline,
                ]) as status, \
                patch.object(desktop.shell_integration, 'fetch_active_port', side_effect=[7890, offline, 7891]) as fetch:
            for expected, connection in [('7890', '核心已连接'), ('', '端口暂不可用'), ('7891', '核心已连接')]:
                desktop.Panel.refresh(panel)
                panel.status.config.assert_called_with(text=f'助手 {desktop.VERSION} · 运行中')
                panel.connection.config.assert_called_with(text=connection)
                text = panel.port.config.call_args.kwargs['text']
                self.assertEqual(text, f'当前 PowerShell 代理：127.0.0.1:{expected}' if expected else '')
                panel.copy.config.assert_called_with(state='normal' if expected else 'disabled')
                panel.enable.config.assert_called_with(state='normal' if expected else 'disabled')
                panel.disable.config.assert_called_with(state='normal')
                summary = panel.strategy.config.call_args.kwargs['text']
                if expected == '7890':
                    self.assertIn('网页：A', summary)
                    self.assertIn('IDM：B', summary)
                elif not expected:
                    self.assertEqual(summary, '')
                else:
                    self.assertIn('策略状态暂不可用', summary)
            self.assertEqual(fetch.call_count, 3)
            self.assertEqual(status.call_count, 2)
            status.assert_called_with(timeout=1.0)

    def test_strategy_summary_reports_group_failure_and_recovery_state(self):
        self.assertIn('未启用', desktop.strategy_summary({'applied': False}))
        self.assertIn('未知', desktop.strategy_summary({}))
        self.assertIn('未知', desktop.strategy_summary({'applied': True, 'web': 'unavailable'}))
        failure = {'applied': True, 'failure': '策略组不完整'}
        self.assertIn('策略组不完整', desktop.strategy_summary(failure))
        self.assertIn('启用自动接入', desktop.strategy_summary({'applied': True, 'failure': 'Mihomo 策略已丢失或被外部配置重载，请重新启用'}))
        summary = desktop.strategy_summary({
            'applied': True,
            'web': {'current': 'A', 'failure': '健康检查失败，回退到 DIRECT'},
            'idm': {'current': 'B'},
        })
        self.assertIn('网页：健康检查失败，回退到 DIRECT', summary)
        self.assertIn('IDM：B', summary)

    def test_controls_and_status_recover_after_success_or_failure(self):
        for error in (None, desktop.shell_integration.ShellIntegrationError('策略恢复失败')):
            panel = Mock()
            panel.controls = (Mock(), Mock())
            panel.after.side_effect = lambda delay, fn, *args: fn(*args)
            panel.finish_operation.side_effect = lambda *args: desktop.Panel.finish_operation(panel, *args)
            task = Mock(return_value='已撤销', side_effect=error)
            with patch.object(desktop.threading, 'Thread') as thread, patch.object(desktop, 'messagebox') as dialogs:
                desktop.Panel.run_operation(panel, task, '正在恢复…')
                for control in panel.controls:
                    control.config.assert_called_once_with(state='disabled')
                thread.call_args.kwargs['target']()
                task.assert_called_once_with()
                panel.refresh.assert_called_once_with()
                for control in panel.controls:
                    control.config.assert_called_with(state='normal')
                self.assertEqual(dialogs.showerror.called, bool(error))
                self.assertEqual(dialogs.showinfo.called, not error)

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
                    patch.object(desktop, 'messagebox'), \
                    patch.object(desktop.shell_integration, 'strategy_status') as status, \
                    patch.object(desktop.shell_integration, 'fetch_active_port') as fetch:
                desktop.Panel.refresh(panel)
                desktop.Panel.profile_action(panel, 'enable')
                panel.run_operation.assert_not_called()
                status.assert_not_called()
                self.assertIn(label, panel.status.config.call_args.kwargs['text'])
                panel.port.config.assert_called_with(text='')
                for action in (panel.copy, panel.enable, panel.disable):
                    action.config.assert_called_with(state='disabled')
                fetch.assert_not_called()
