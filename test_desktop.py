"""Exercise desktop status without starting Tk, a helper, or the installed application."""
import unittest
from unittest.mock import Mock, patch

import desktop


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
