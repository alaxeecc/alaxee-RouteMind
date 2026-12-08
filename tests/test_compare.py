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
