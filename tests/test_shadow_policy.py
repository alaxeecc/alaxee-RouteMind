"""Current-node baseline experiment: bounded, no writes, fail closed."""
import json
import sys
from contextlib import nullcontext
from unittest.mock import Mock
from urllib.parse import unquote, urlsplit

import pytest

from routemind import cli
from routemind.adapter.client import MihomoClient
from routemind.policy.group_baseline import BaselineError
from routemind.policy.shadow import run_shadow


def inventory(current='current', kind='Selector', members=None):
    return {
        'group': {'type': kind, 'now': current,
                  'all': members if members is not None else ['current', 'alternative', 'nested', 'local']},
        'current': {'type': 'Vless'}, 'alternative': {'type': 'Trojan'},
        'nested': {'type': 'Selector', 'all': ['current'], 'now': 'current'},
        'local': {'type': 'Http'},
    }


def test_one_bounded_shadow_experiment_is_read_only():
    paths = []
    data = inventory()

    def transport(path, timeout):
        paths.append(path)
        if path == '/proxies':
            return 200, json.dumps({'proxies': data}).encode()
        name = unquote(urlsplit(path).path.split('/')[2])
        return 200, json.dumps({'delay': 500 if name == 'current' else 100}).encode()

    gate = Mock()
    result = run_shadow(MihomoClient(transport), 'group', 'gstatic-http', gate=gate,
                        wait=lambda _: None, choose=lambda options: options[0])
    assert (result.current, result.alternate, result.advice.candidate) == ('current', 'alternative', 'B')
    assert 'current' not in repr(result) and 'alternative' not in repr(result)
    assert gate.check.call_count == 8
    assert paths.count('/proxies') == 11
    assert len(paths) == 19 and sum('/delay?' in path for path in paths) == 8


@pytest.mark.parametrize('data', [
    inventory(kind='Smart'), inventory(current='nested'),
    inventory(members=['current', 'local', 'nested']),
    inventory(members=['current', 'alternative', 'alternative']),
    inventory(members=['current', 1]), {},
])
def test_invalid_or_no_direct_alternative_stops_before_active_probe(data):
    client, gate = Mock(), Mock()
    client.proxies.return_value = data
    with pytest.raises(BaselineError):
        run_shadow(client, 'group', 'gstatic-http', gate=gate, wait=Mock())
    client.delay.assert_not_called()
    gate.check.assert_not_called()


def test_group_change_during_experiment_stops_without_recommendation():
    client, gate = Mock(), Mock()
    client.proxies.side_effect = [inventory(), inventory(), inventory(), inventory(current='alternative')]
    client.delay.return_value = 100
    with pytest.raises(BaselineError, match='已停止'):
        run_shadow(client, 'group', 'gstatic-http', gate=gate, wait=lambda _: None,
                   choose=lambda options: options[0])
    assert client.delay.call_count == 1


def test_shadow_cli_defaults_to_no_names_no_control(monkeypatch, capsys):
    client, gate = Mock(), Mock()
    client.proxies.return_value = inventory()
    client.delay.side_effect = [500, 100, 100, 500, 500, 100, 100, 500]
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, '_shadow_client', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'ActivityGate', lambda _: gate)
    monkeypatch.setattr(cli, 'run_shadow', lambda *a, **kw: run_shadow(*a, wait=lambda _: None, **kw))
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow', 'group'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '试验建议：节点 B' in output and '与当前项不同' in output
    assert '不代表已找到组内最佳节点' in output
    assert 'current' not in output and 'alternative' not in output
    assert client.delay.call_count == 8
    assert {call[0] for call in client.method_calls} <= {'proxies', 'delay'}


def test_random_selection_rejects_invalid_choice_before_probe():
    client = Mock()
    client.proxies.return_value = inventory()
    with pytest.raises(BaselineError):
        run_shadow(client, 'group', 'gstatic-http', gate=Mock(), choose=lambda _: 'unknown')
    client.delay.assert_not_called()


def test_timeout_abstains_instead_of_guessing():
    from routemind.adapter.client import HTTPStatusError

    client = Mock()
    client.proxies.return_value = inventory()
    client.delay.side_effect = [HTTPStatusError(504), 100, 100, 500, 500, 100, 100, 500]
    result = run_shadow(client, 'group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                        choose=lambda options: options[0])
    assert result.advice.candidate is None
    assert '超时' in result.advice.reason


def test_shadow_cli_only_shows_sanitized_names_on_request(monkeypatch, capsys):
    data = inventory(current='current\n')
    data['current\n'] = {'type': 'Vless'}
    data['group']['all'] = ['current\n', 'alternative']
    client = Mock()
    client.proxies.return_value = data
    client.delay.return_value = 100
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, '_shadow_client', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'ActivityGate', lambda _: Mock())
    monkeypatch.setattr(cli, 'run_shadow', lambda *a, **kw: run_shadow(*a, wait=lambda _: None, **kw))
    monkeypatch.setattr(sys, 'argv', ['routemind', 'shadow', 'group', '--show-names'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert 'A：current\\u000a' in output
    assert 'B：alternative' in output
    assert '节点名称可能敏感' in output


@pytest.mark.parametrize('times', [[100, 99], [0, float('nan')], [0, 120.1]])
def test_shadow_stale_or_invalid_clock_stops_before_active_requests(times):
    client, gate = Mock(), Mock()
    client.proxies.return_value = inventory()
    with pytest.raises(BaselineError, match='计时异常'):
        run_shadow(client, 'group', 'gstatic-http', gate=gate, wait=lambda _: None,
                   choose=lambda options: options[0], clock=Mock(side_effect=times))
    client.delay.assert_not_called()


def test_slow_preflight_expires_before_first_delay():
    client, gate = Mock(), Mock()
    client.proxies.return_value = inventory()
    with pytest.raises(BaselineError, match='用时过长'):
        run_shadow(client, 'group', 'gstatic-http', gate=gate, wait=lambda _: None,
                   choose=lambda options: options[0], clock=Mock(side_effect=[0, 119, 121]))
    client.delay.assert_not_called()
    gate.check.assert_called_once_with()


def test_final_slow_response_discards_entire_advice():
    client, gate = Mock(), Mock()
    client.proxies.return_value = inventory()
    client.delay.return_value = 100
    # One initial time + two checks per preflight; next check occurs after last response.
    clock = Mock(side_effect=[0] + [1] * 16 + [121])
    with pytest.raises(BaselineError, match='用时过长'):
        run_shadow(client, 'group', 'gstatic-http', gate=gate, wait=lambda _: None,
                   choose=lambda options: options[0], clock=clock)
    assert client.delay.call_count == 8
    assert client.proxies.call_count == 10  # No final snapshot or result returned.
