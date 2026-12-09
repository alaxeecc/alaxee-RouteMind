from unittest.mock import Mock

from routemind.adapter.baseline import MAX_GROUPS, format_baseline, get_baseline


def test_snapshot_reports_only_groups_and_does_not_infer_effective_path():
    client = Mock()
    client.proxies.return_value = {
        'g1': {'type': 'Selector', 'now': 'nested'},
        'nested': {'type': 'Smart', 'all': ['secret'], 'now': 'secret'},
        'broken': {'type': 'Future', 'all': [], 'now': {'bad': 1}},
        'secret': {'type': 'Vless'},
    }
    snapshot = get_baseline(client)
    assert snapshot.total_groups == 3
    text = format_baseline(snapshot, show_names=True)
    assert 'g1（Selector）：内核上报当前项 nested' in text
    assert 'nested（Smart）：内核上报当前项 secret' in text
    assert '未提供或无效' in text
    assert '不证明实际流量经过' in text and '不证明由哪个程序控制' in text
    assert 'secret' not in format_baseline(snapshot)
    client.proxies.assert_called_once_with()
    client.delay.assert_not_called()


def test_external_names_are_sanitized_and_bounded():
    client = Mock()
    client.proxies.return_value = {f'g{i:03}': {'type': 'Selector', 'now': 'x\n\x1b' + 'y' * 300}
                                   for i in range(MAX_GROUPS + 2)}
    result = get_baseline(client)
    text = format_baseline(result, show_names=True)
    assert result.total_groups == MAX_GROUPS + 2 and len(result.groups) == MAX_GROUPS
    assert '仅显示前 80 个' in text
    assert '\\u000a\\u001b' in text and '\x1b' not in text
    assert 'y' * 300 not in text


def test_missing_or_empty_groups_do_not_create_baseline():
    client = Mock()
    client.proxies.return_value = {'x': {'type': 'Vless'}, 'bad': None}
    result = get_baseline(client)
    assert result.total_groups == 0 and not result.groups
    assert '内核返回 0 个代理组' in format_baseline(result, show_names=True)


def test_baseline_cli_is_read_only_and_names_are_opt_in(monkeypatch, capsys):
    import sys

    from routemind import cli

    client = Mock()
    client.proxies.return_value = {'secret-group': {'type': 'Selector', 'now': 'secret-node'}}
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'routing-baseline'])
    assert cli.main() == 0
    text = capsys.readouterr().out
    assert 'secret-group' not in text and 'secret-node' not in text
    monkeypatch.setattr(sys, 'argv', ['routemind', 'routing-baseline', '--show-names'])
    assert cli.main() == 0
    assert 'secret-group' in capsys.readouterr().out
    assert client.proxies.call_count == 2
    client.delay.assert_not_called()
    client.connections.assert_not_called()
