"""End-to-end manual shadow flow through the actual read-only Mihomo client."""
import json
import sys
from contextlib import nullcontext
from unittest.mock import Mock
from urllib.parse import urlsplit

from routemind import cli
from routemind.adapter.client import MihomoClient
from routemind.probe.compare import compare_nodes


def test_shadow_from_fake_controller_to_advice_without_writes(monkeypatch, capsys):
    paths = []
    nodes = {
        'private-a': {'type': 'Vless'},
        'private-b': {'type': 'Vless'},
        'private-group': {'type': 'Selector', 'all': ['private-a', 'private-b'], 'now': 'private-a'},
    }

    def transport(path, timeout):
        paths.append(path)
        if path == '/proxies':
            return 200, json.dumps({'proxies': nodes}).encode()
        endpoint = urlsplit(path)
        if endpoint.path in ('/proxies/private-a/delay', '/proxies/private-b/delay'):
            value = 100 if endpoint.path.endswith('private-a/delay') else 400
            return 200, json.dumps({'delay': value}).encode()
        raise AssertionError('unexpected controller request')

    client = MihomoClient(transport)
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    gate = Mock()
    monkeypatch.setattr(cli, 'ActivityGate', lambda _: gate)
    monkeypatch.setattr(cli, 'compare_nodes', lambda *a, **kw: compare_nodes(*a, wait=lambda _: None, **kw))
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'private-a', 'private-b', '--rounds', '4',
                                    '--advice', '--group', 'private-group'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '试验建议：节点 A' in output
    assert '试验建议 A，与当前项一致' in output
    assert 'private-a' not in output and 'private-b' not in output and 'private-group' not in output
    assert gate.check.call_count == 8
    assert paths.count('/proxies') == 11  # baseline + inventory + eight preflights + final baseline
    delays = [urlsplit(path).path for path in paths if '/delay?' in path]
    assert delays == ['/proxies/private-a/delay', '/proxies/private-b/delay',
                      '/proxies/private-b/delay', '/proxies/private-a/delay'] * 2
    assert len(paths) == 19
