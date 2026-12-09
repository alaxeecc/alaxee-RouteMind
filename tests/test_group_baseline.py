import sys
from contextlib import nullcontext
from unittest.mock import Mock, call

import pytest

from routemind import cli
from routemind.policy.group_baseline import BaselineError, format_group_comparison, read_selector
from routemind.probe.compare import Comparison, ComparisonAttempt, ComparisonRound
from routemind.probe.repeat import RepeatResult


def group(now='node-a', members=None, kind='Selector'):
    return {'secret-group': {'type': kind, 'now': now,
                             'all': members if members is not None else ['node-a', 'node-b']}}


def valid_comparison():
    rows = tuple(ComparisonRound('A' if i % 2 == 0 else 'B', ComparisonAttempt(100), ComparisonAttempt(400))
                 for i in range(4))
    return Comparison(RepeatResult((100,) * 4, 0), RepeatResult((400,) * 4, 0), rows)


def test_selector_must_be_direct_valid_and_both_nodes_members():
    snapshot = read_selector(group(), 'secret-group', 'node-a', 'node-b')
    assert snapshot.selected == 'A'
    for raw in (group(now='nested'), group(kind='Smart'), group(members=['node-a']),
                group(members=['node-a', 'node-b', 'node-b']), group(members=['node-a', None]),
                {'secret-group': None}, {}):
        with pytest.raises(BaselineError) as exc:
            read_selector(raw, 'secret-group', 'node-a', 'node-b')
        assert 'secret-group' not in str(exc.value) and 'node-a' not in str(exc.value)


def test_stable_and_changed_selector_never_executes_a_switch():
    a = read_selector(group(), 'secret-group', 'node-a', 'node-b')
    b = read_selector(group(now='node-b'), 'secret-group', 'node-a', 'node-b')
    modified = read_selector(group(members=['node-a', 'node-b', 'other']), 'secret-group', 'node-a', 'node-b')
    assert '与当前项不同' in format_group_comparison(a, a, 'B')
    assert '与当前项一致' in format_group_comparison(a, a, 'A')
    assert '不作选择' in format_group_comparison(a, a, None)
    assert '不作选择' in format_group_comparison(a, b, 'B')
    assert '不作选择' in format_group_comparison(a, modified, 'B')


@pytest.mark.parametrize('after,expected', [
    (group(), '试验建议 A，与当前项一致'),
    (group(now='node-b'), '基线不可靠，本次不作选择'),
    (group(members=['node-a', 'node-b', 'other']), '基线不可靠，本次不作选择'),
])
def test_cli_shadow_uses_two_snapshots_and_never_switches(monkeypatch, capsys, after, expected):
    client = Mock()
    client.proxies.side_effect = [group(), after]
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'compare_nodes', Mock(return_value=valid_comparison()))
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'node-a', 'node-b', '--rounds', '4',
                                    '--advice', '--group', 'secret-group'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert expected in output
    assert 'secret-group' not in output and 'node-a' not in output and 'node-b' not in output
    assert client.proxies.call_count == 2
    assert client.method_calls == [call.proxies(), call.proxies()]
    if after != group():
        assert '试验建议：节点' not in output


def test_cli_rejects_bad_group_before_any_probe(monkeypatch, capsys):
    client = Mock()
    client.proxies.return_value = group(now='nested')
    compare = Mock()
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'compare_nodes', compare)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'node-a', 'node-b', '--rounds', '4',
                                    '--advice', '--group', 'secret-group'])
    assert cli.main() == 1
    compare.assert_not_called()
    err = capsys.readouterr().err
    assert '当前选择不是' in err and 'secret-group' not in err


def test_mid_run_group_change_stops_further_requests_and_gives_no_partial_advice(monkeypatch, capsys):
    from routemind.probe.compare import compare_nodes

    nodes = {'node-a': {'type': 'Vless'}, 'node-b': {'type': 'Vless'}}
    stable = {**group(), **nodes}
    switched = {**group(now='node-b'), **nodes}
    client = Mock()
    # Baseline, initial candidate validation, first preflight, then changed group.
    client.proxies.side_effect = [stable, stable, stable, switched]
    client.delay.return_value = 100
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'ActivityGate', lambda _: Mock())
    monkeypatch.setattr(cli, 'compare_nodes', lambda *a, **kw: compare_nodes(*a, wait=lambda _: None, **kw))
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'node-a', 'node-b', '--rounds', '4',
                                    '--advice', '--group', 'secret-group'])
    assert cli.main() == 1
    output = capsys.readouterr()
    assert '本次对照已停止' in output.err
    assert '试验建议' not in output.out and '第 1 轮' not in output.out
    assert 'secret-group' not in output.err and 'node-a' not in output.err
    assert client.delay.call_count == 1
