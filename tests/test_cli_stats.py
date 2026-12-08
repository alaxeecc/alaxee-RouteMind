import sys

from routemind import cli
from routemind.store.local import NodeSummary


def test_stats_shows_counts_but_never_name(monkeypatch, capsys):
    monkeypatch.setattr(sys, 'argv', ['routemind', 'stats', 'secret-name'])
    monkeypatch.setattr(cli, 'default_path', lambda: None)
    monkeypatch.setattr(cli, 'summarize_node', lambda *args, **kwargs: NodeSummary(7, 2, 5, 2, 3, 1000, None))
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '2/5' in output and '无成功样本' in output
    assert 'secret-name' not in output


def test_history_only_displays_id_prefix(monkeypatch, capsys):
    monkeypatch.setattr(sys, 'argv', ['routemind', 'history'])
    monkeypatch.setattr(cli, 'default_path', lambda: None)
    node_id = 'a' * 12 + 'b' * 52
    monkeypatch.setattr(cli, 'recent_runs', lambda path: [(1000, node_id, 1, 1, 0, 42, 'gstatic-204-http-v1')])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert 'a' * 12 in output
    assert node_id not in output


def test_inventory_hides_names_by_default(monkeypatch, capsys):
    monkeypatch.setattr(sys, 'argv', ['routemind', 'inventory'])
    class FakeClient:
        def proxies(self):
            return {'private-node': {'type': 'Vless'}, 'local-helper': {'type': 'Http'}}
    monkeypatch.setattr(cli, 'MihomoClient', FakeClient)
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '候选节点: 1' in output and '其他/未识别: 1' in output
    assert 'private-node' not in output and 'local-helper' not in output


def test_history_identifies_target(monkeypatch, capsys):
    monkeypatch.setattr(sys, 'argv', ['routemind', 'history'])
    monkeypatch.setattr(cli, 'default_path', lambda: None)
    monkeypatch.setattr(cli, 'recent_runs', lambda path: [
        (1000, 'a' * 64, 1, 1, 0, 42, 'cloudflare-204-https-v1'),
        (999, 'b' * 64, 1, 1, 0, 42, 'unrecognized')])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert 'cloudflare-https' in output and '未知目标' in output
    assert 'unrecognized' not in output


def test_stats_filters_requested_target(monkeypatch, capsys):
    monkeypatch.setattr(sys, 'argv', ['routemind', 'stats', '--target', 'gstatic-https', 'private'])
    monkeypatch.setattr(cli, 'default_path', lambda: None)
    seen = []
    def summary(_path, _name, _days, *, target):
        seen.append(target)
        return NodeSummary(7, 0, 0, 0, 0, None, None)
    monkeypatch.setattr(cli, 'summarize_node', summary)
    assert cli.main() == 0
    assert seen == ['gstatic-https']
    assert 'gstatic-https' in capsys.readouterr().out


def test_clear_history_requires_explicit_confirmation(monkeypatch, capsys):
    from unittest.mock import Mock

    clear = Mock()
    monkeypatch.setattr(sys, 'argv', ['routemind', 'clear-history'])
    monkeypatch.setattr(cli, 'clear_history', clear)
    assert cli.main() == 1
    clear.assert_not_called()
    assert '--confirm' in capsys.readouterr().err


def test_clear_history_confirmed_uses_local_database(monkeypatch, capsys):
    from unittest.mock import Mock

    clear = Mock(return_value=2)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'clear-history', '--confirm'])
    monkeypatch.setattr(cli, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(cli, 'clear_history', clear)
    assert cli.main() == 0
    clear.assert_called_once_with('local-db')
    assert '2 条' in capsys.readouterr().out


def test_cli_check_exit_code_reports_failure(monkeypatch, capsys):
    from routemind.diagnostics.selftest import Check, DiagnosticReport

    monkeypatch.setattr(sys, 'argv', ['routemind', 'check'])
    monkeypatch.setattr(cli, 'check_environment', lambda client: DiagnosticReport(
        (Check('内核连接', 'error', '无法读取版本'),)))
    assert cli.main() == 1
    assert '需处理' in capsys.readouterr().out
