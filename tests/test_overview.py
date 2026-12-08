from unittest.mock import Mock

from routemind.adapter.client import MihomoClient
from routemind.adapter.overview import Overview, format_overview, get_overview


def test_overview_only_exposes_aggregate_fields():
    client = Mock()
    client.connections.return_value = {
        'uploadTotal': 2 * 1024 * 1024, 'downloadTotal': 4 * 1024 * 1024, 'memory': 1024 * 1024,
        'connections': [{'metadata': {'host': 'private.example', 'processPath': 'C:/secret/file.exe'},
                         'rulePayload': 'private-rule'}],
    }
    overview = get_overview(client)
    assert overview == Overview(1, 2 * 1024 * 1024, 4 * 1024 * 1024, 1024 * 1024)
    output = format_overview(overview) + repr(overview)
    assert 'private.example' not in output and 'secret' not in output and 'private-rule' not in output
    assert '2.00 MiB' in output and '4.00 MiB' in output


def test_missing_null_and_malformed_are_unknown_not_zero():
    client = Mock()
    client.connections.return_value = {'connections': [None], 'uploadTotal': True,
                                       'downloadTotal': -1, 'memory': 2**65}
    overview = get_overview(client)
    assert overview == Overview(None, None, None, None)
    assert format_overview(overview).count('不可用') == 4
    client.connections.return_value = {'connections': [], 'uploadTotal': 0}
    assert get_overview(client) == Overview(0, 0, None, None)


def test_connections_is_get_only():
    calls = []
    client = MihomoClient(lambda p, t: (calls.append(p) or (200, b'{"connections": []}')))
    overview = get_overview(client)
    assert overview.active_count == 0
    assert calls == ['/connections']


def test_cli_overview_never_shows_raw_values(monkeypatch, capsys):
    import sys

    from routemind import cli

    monkeypatch.setattr(sys, 'argv', ['routemind', 'overview'])
    client = Mock()
    client.connections.return_value = {'connections': [{'metadata': {'host': 'private.invalid'}}]}
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '当前连接数：1' in output
    assert 'private.invalid' not in output
