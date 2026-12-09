from unittest.mock import Mock, call

import pytest

from routemind.adapter.client import HTTPStatusError
from routemind.probe.activity import ActivityError
from routemind.probe.matrix import check_targets
from routemind.probe.targets import TARGETS


def client_with_node():
    client = Mock()
    client.proxies.return_value = {'private': {'type': 'Vless'},
                                   'group': {'type': 'Selector', 'all': []}}
    return client


def test_matrix_balances_order_bounds_and_keeps_targets_separate():
    client = client_with_node()
    client.delay.side_effect = [10, 20, HTTPStatusError(504), 80, 40, 30]
    gate, wait = Mock(), Mock()
    result = check_targets(client, 'private', wait=wait, before_each=gate)
    expected = ['gstatic-http', 'gstatic-https', 'cloudflare-https',
                'cloudflare-https', 'gstatic-https', 'gstatic-http']
    assert client.delay.call_args_list == [call('private', TARGETS[key], 5000) for key in expected]
    assert gate.call_count == 6 and wait.call_args_list == [call(5)] * 5
    rows = {entry.target_key: entry.result for entry in result.results}
    assert rows['gstatic-http'].delays_ms == (10, 30)
    assert rows['gstatic-https'].delays_ms == (20, 40)
    assert rows['cloudflare-https'].delays_ms == (80,)
    assert rows['cloudflare-https'].failures == 1
    assert all(result.target == TARGETS[key] for key, result in rows.items())


def test_matrix_rejects_group_without_active_probes():
    client = client_with_node()
    with pytest.raises(ValueError):
        check_targets(client, 'group', wait=Mock())
    client.delay.assert_not_called()


def test_matrix_busy_aborts_without_partial_results():
    client = client_with_node()
    client.delay.return_value = 30
    gate = Mock(side_effect=[None, None, ActivityError('busy')])
    with pytest.raises(ActivityError):
        check_targets(client, 'private', wait=Mock(), before_each=gate)
    assert client.delay.call_count == 2


def test_matrix_format_no_node_names_or_cross_target_rank():
    from routemind.desktop.tasks import format_matrix

    client = client_with_node()
    client.delay.return_value = 50
    text = format_matrix(check_targets(client, 'private', wait=Mock()))
    assert all(label in text for label in ['Google HTTP', 'Google HTTPS', 'Cloudflare HTTPS'])
    assert 'private' not in text and '不可混成统一分数' in text


def test_matrix_displays_actual_order_and_timeout_without_names():
    from routemind.desktop.tasks import format_matrix
    from routemind.probe.matrix import TargetMatrix
    from routemind.reporting import format_matrix_attempts

    client = client_with_node()
    client.delay.side_effect = [10, HTTPStatusError(408), 30, HTTPStatusError(504), 50, 60]
    matrix = check_targets(client, 'private', wait=Mock())
    text = format_matrix(matrix)
    assert [item.target_key for item in matrix.attempts] == [
        'gstatic-http', 'gstatic-https', 'cloudflare-https',
        'cloudflare-https', 'gstatic-https', 'gstatic-http',
    ]
    for line in ('第 1 次：Google HTTP，10 毫秒', '第 2 次：Google HTTPS，HTTP 408',
                 '第 4 次：Cloudflare HTTPS，HTTP 504', '第 6 次：Google HTTP，60 毫秒'):
        assert line in text
    assert 'private' not in text and '本次多目标检查不保存' in text
    assert format_matrix_attempts(TargetMatrix(matrix.results)) == ''
