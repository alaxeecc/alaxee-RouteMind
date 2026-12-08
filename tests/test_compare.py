from unittest.mock import Mock, call

import pytest

from routemind.adapter.client import HTTPStatusError
from routemind.adapter.pipe import PipeError
from routemind.cli import TARGET
from routemind.probe.compare import compare_nodes


def client_with_candidates():
    client = Mock()
    client.proxies.return_value = {'A': {'type': 'Vless'}, 'B': {'type': 'VMess'},
                                   'group': {'type': 'Selector', 'all': ['A']},
                                   'local': {'type': 'Http'}}
    return client


def test_balanced_order_sequential_and_results():
    client = client_with_candidates()
    client.delay.side_effect = [10, 20, HTTPStatusError(504), 30]
    wait = Mock()
    result = compare_nodes(client, 'A', 'B', TARGET, wait=wait)
    assert client.delay.call_args_list == [call('A', TARGET, 5000), call('B', TARGET, 5000),
                                           call('B', TARGET, 5000), call('A', TARGET, 5000)]
    assert result.a.delays_ms == (10, 30) and result.a.median_ms == 20
    assert result.b.delays_ms == (20,) and result.b.failures == 1
    assert wait.call_args_list == [call(5)] * 3


@pytest.mark.parametrize('a,b', [('A', 'A'), ('A', 'group'), ('A', 'local'), ('A', 'missing')])
def test_rejects_non_nodes_and_duplicates(a, b):
    client = client_with_candidates()
    with pytest.raises(ValueError):
        compare_nodes(client, a, b, TARGET, wait=Mock())
    client.delay.assert_not_called()


@pytest.mark.parametrize('params', [{'rounds': 0}, {'rounds': 6}, {'interval': 4},
                                    {'interval': float('nan')}, {'timeout_ms': 0}])
def test_bad_budgets_rejected_before_inventory(params):
    client = client_with_candidates()
    with pytest.raises(ValueError):
        compare_nodes(client, 'A', 'B', TARGET, **params)
    client.proxies.assert_not_called()
    client.delay.assert_not_called()


def test_controller_failure_aborts_without_further_measurement():
    client = client_with_candidates()
    client.delay.side_effect = [1, PipeError('offline')]
    with pytest.raises(PipeError):
        compare_nodes(client, 'A', 'B', TARGET, wait=Mock())
    assert client.delay.call_count == 2


def test_cli_compare_does_not_print_node_names(monkeypatch, capsys):
    import sys

    from routemind import cli
    from routemind.probe.compare import Comparison
    from routemind.probe.repeat import RepeatResult

    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'secret-a', 'secret-b'])
    from contextlib import nullcontext
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'compare_nodes', lambda *a, **kw: Comparison(
        RepeatResult((10, 20), 0), RepeatResult((30,), 1)))
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert 'A: 成功 2/2' in output and 'B: 成功 1/2' in output
    assert 'secret-a' not in output and 'secret-b' not in output


def test_cli_compare_uses_selected_target(monkeypatch, capsys):
    import sys
    from contextlib import nullcontext

    from routemind import cli
    from routemind.probe.compare import Comparison
    from routemind.probe.repeat import RepeatResult
    from routemind.probe.targets import TARGETS

    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', '--target', 'cloudflare-https', 'A', 'B'])
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    compare_mock = Mock(return_value=Comparison(RepeatResult((1, 2), 0), RepeatResult((3, 4), 0)))
    monkeypatch.setattr(cli, 'compare_nodes', compare_mock)
    assert cli.main() == 0
    assert compare_mock.call_args.args[3] == TARGETS['cloudflare-https']
    assert 'cloudflare-https' in capsys.readouterr().out


def test_completed_rounds_preserve_sequence_and_timeout_status():
    from routemind.probe.compare import ComparisonAttempt, ComparisonRound
    from routemind.reporting import format_comparison_rounds

    client = client_with_candidates()
    client.delay.side_effect = [10, HTTPStatusError(504), HTTPStatusError(408), 30]
    comparison = compare_nodes(client, 'A', 'B', TARGET, wait=Mock())
    assert comparison.rounds == (
        ComparisonRound('A', ComparisonAttempt(10), ComparisonAttempt(None, 504)),
        ComparisonRound('B', ComparisonAttempt(30), ComparisonAttempt(None, 408)),
    )
    output = format_comparison_rounds(comparison)
    assert '第 1 轮（A → B）：A 10 毫秒；B HTTP 504' in output
    assert '第 2 轮（B → A）：A 30 毫秒；B HTTP 408' in output
    assert '并非同时' in output
    assert (comparison.a.delays_ms, comparison.b.delays_ms, comparison.b.failures) == ((10, 30), (), 2)


def test_three_rounds_alternate_and_no_partial_result_on_gate_failure():
    from routemind.probe.activity import ActivityError

    client = client_with_candidates()
    client.delay.side_effect = [10, 20, 30, 40, 50, 60]
    comparison = compare_nodes(client, 'A', 'B', TARGET, rounds=3, wait=Mock())
    assert [row.first for row in comparison.rounds] == ['A', 'B', 'A']
    assert [(row.a.delay_ms, row.b.delay_ms) for row in comparison.rounds] == [(10, 20), (40, 30), (50, 60)]
    client = client_with_candidates()
    client.delay.return_value = 10
    gate = Mock(side_effect=[None, None, None, ActivityError('busy')])
    with pytest.raises(ActivityError):
        compare_nodes(client, 'A', 'B', TARGET, wait=Mock(), before_each=gate)
    assert client.delay.call_count == 3


def test_comparison_rounds_appear_in_cli_and_desktop_without_names(monkeypatch, capsys):
    import sys
    from contextlib import nullcontext

    from routemind import cli
    from routemind.desktop.tasks import format_comparison

    client = client_with_candidates()
    client.delay.side_effect = [10, 20, HTTPStatusError(504), 40]
    comparison = compare_nodes(client, 'A', 'B', TARGET, wait=Mock())
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'private-a', 'private-b'])
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'compare_nodes', lambda *a, **kw: comparison)
    assert cli.main() == 0
    for text in (capsys.readouterr().out, format_comparison(comparison)):
        assert '第 1 轮（A → B）：A 10 毫秒；B 20 毫秒' in text
        assert '第 2 轮（B → A）：A 40 毫秒；B HTTP 504' in text
        assert 'private-a' not in text and 'private-b' not in text
        assert '并非同时' in text
