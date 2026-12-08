import sys

from routemind import cli
from routemind.store.local import NodeSummary


def test_stats_shows_counts_but_never_name(monkeypatch, capsys):
    monkeypatch.setattr(sys, 'argv', ['routemind', 'stats', 'secret-name'])
    monkeypatch.setattr(cli, 'default_path', lambda: None)
    monkeypatch.setattr(cli, 'summarize_node', lambda *args: NodeSummary(7, 2, 5, 2, 3, 1000, None))
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '2/5' in output and '无成功样本' in output
    assert 'secret-name' not in output


def test_history_only_displays_id_prefix(monkeypatch, capsys):
    monkeypatch.setattr(sys, 'argv', ['routemind', 'history'])
    monkeypatch.setattr(cli, 'default_path', lambda: None)
    node_id = 'a' * 12 + 'b' * 52
    monkeypatch.setattr(cli, 'recent_runs', lambda path: [(1000, node_id, 1, 1, 0, 42)])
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
