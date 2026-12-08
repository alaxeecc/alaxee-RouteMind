from unittest.mock import Mock

from routemind.desktop.tasks import candidate_names, format_comparison
from routemind.probe.compare import Comparison
from routemind.probe.repeat import RepeatResult


def test_candidates_only_realistic_known_types():
    client = Mock()
    client.proxies.return_value = {'Z': {'type': 'Vless'}, 'A': {'type': 'VMess'},
                                   'group': {'type': 'Selector', 'all': ['Z']},
                                   'local': {'type': 'Http'}}
    assert candidate_names(client) == ['A', 'Z']


def test_format_without_node_names_or_invented_speed():
    text = format_comparison(Comparison(RepeatResult((10, 20), 0), RepeatResult((), 2)))
    assert '节点 A：成功 2/2' in text
    assert '节点 B：成功 0/2' in text and '无成功样本' in text
    assert '不代表下载速度或长期排名' in text
