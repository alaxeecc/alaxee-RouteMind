import sys
from unittest.mock import Mock

import pytest

from routemind import cli
from routemind.terminal import safe_terminal_text


def test_terminal_escaping_preserves_ordinary_unicode_and_escapes_controls():
    assert safe_terminal_text('东京 🇯🇵') == '东京 🇯🇵'
    assert safe_terminal_text('a\x1b[2J\r\n\t\x9b\u202e\u2028\ud800\\') == (
        'a\\u001b[2J\\u000d\\u000a\\u0009\\u009b\\u202e\\u2028\\ud800\\\\')
    assert safe_terminal_text('\x1b') != safe_terminal_text('\\u001b')


@pytest.mark.parametrize('command', ['nodes', 'inventory'])
def test_opt_in_node_output_cannot_execute_terminal_controls(monkeypatch, capsys, command):
    client = Mock()
    client.proxies.return_value = {'秘密\x1b[2J\n\u202e': {'type': 'Vless'},
                                   'other': {'type': '\x1b[31m'}}
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(sys, 'argv', ['routemind', command, '--show-names'])
    assert cli.main() == 0
    out = capsys.readouterr().out
    assert '\x1b' not in out and '\u202e' not in out
    assert '秘密\\u001b[2J\\u000a\\u202e' in out
    if command == 'nodes':
        assert '\\u001b[31m' in out


def test_version_escapes_terminal_controls_and_rejects_non_strings(monkeypatch, capsys):
    client = Mock()
    client.version.side_effect = [{'version': 'v1\x1b[2J\n'}, {'version': {'secret': 'value'}}]
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'version'])
    assert cli.main() == 0
    assert capsys.readouterr().out == '版本: v1\\u001b[2J\\u000a\n'
    assert cli.main() == 0
    assert capsys.readouterr().out == '版本: 未知\n'


def test_nodes_without_opt_in_never_prints_name(monkeypatch, capsys):
    client = Mock()
    client.proxies.return_value = {'private\x1b[2J': {'type': 'Vless'}}
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'nodes'])
    assert cli.main() == 0
    assert capsys.readouterr().out == '条目数: 1\n'
