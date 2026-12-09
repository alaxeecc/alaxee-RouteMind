"""Experimental delay-only advice must fail closed and never control routing."""
import sys
from contextlib import nullcontext
from dataclasses import replace
from unittest.mock import Mock

import pytest

from routemind import cli
from routemind.policy.manual_advice import evaluate, format_advice
from routemind.probe.compare import Comparison, ComparisonAttempt, ComparisonRound, compare_nodes
from routemind.probe.repeat import RepeatResult
from routemind.probe.targets import TARGETS

TARGET = TARGETS['gstatic-http']


def batch(a, b):
    rounds = tuple(ComparisonRound('A' if i % 2 == 0 else 'B', ComparisonAttempt(x), ComparisonAttempt(y))
                   for i, (x, y) in enumerate(zip(a, b, strict=True)))
    return Comparison(RepeatResult(tuple(a), 0, TARGET), RepeatResult(tuple(b), 0, TARGET), rounds)


def test_advice_symmetric_and_no_routing_effect():
    result = batch([100, 110, 120, 130], [400, 410, 420, 430])
    advice = evaluate(result)
    assert advice.candidate == 'A' and advice.wins_a == 4
    assert advice.median_difference_ms == 300
    reverse = evaluate(batch([400, 410, 420, 430], [100, 110, 120, 130]))
    assert reverse.candidate == 'B' and reverse.median_difference_ms == -300
    output = format_advice(advice)
    assert '阈值尚未校准' in output and '没有读取当前组或自动切换' in output
    assert '不代表网页、视频或下载体验' in output


@pytest.mark.parametrize('a,b', [
    ([100, 100], [400, 400]),  # too few
    ([100, 100, 100, 100], [150, 150, 150, 150]),  # absolute gap too small
    ([1000, 1000, 1000, 1000], [1150, 1150, 1150, 1150]),  # relative gap too small
    ([100, 400, 100, 400], [400, 100, 400, 100]),  # unstable direction
    ([100, 100, 100, 100], [100, 100, 100, 100]),  # ties
])
def test_inadequate_or_inconsistent_evidence_abstains(a, b):
    assert evaluate(batch(a, b)).candidate is None


def test_requires_valid_balanced_complete_pairwise_data():
    good = batch([100] * 4, [400] * 4)
    invalid = [
        replace(good, rounds=()),
        replace(good, a=replace(good.a, target=TARGETS['gstatic-https'])),
        replace(good, b=replace(good.b, timeout_ms=3000)),
        replace(good, a=replace(good.a, failures=1)),
        replace(good, a=replace(good.a, delays_ms=(1, 2, 3, 4))),
        replace(good, rounds=(replace(good.rounds[0], first='B'), *good.rounds[1:])),
        replace(good, rounds=(replace(good.rounds[0], a=ComparisonAttempt(None, 504)), *good.rounds[1:])),
        replace(good, rounds=(replace(good.rounds[0], a=ComparisonAttempt(True)), *good.rounds[1:])),
    ]
    for item in invalid:
        assert evaluate(item).candidate is None


def test_three_agree_but_gap_must_hold_for_pairwise_median():
    assert evaluate(batch([100, 100, 100, 700], [400, 400, 400, 100])).candidate == 'A'
    assert evaluate(batch([100, 100, 100, 700], [101, 101, 800, 100])).candidate is None


def test_compare_advice_runs_only_when_explicit_and_uses_existing_budget(monkeypatch, capsys):
    client = Mock()
    client.proxies.return_value = {'one': {'type': 'Vless'}, 'two': {'type': 'Vless'}}
    client.delay.side_effect = [100, 400, 400, 100, 100, 400, 400, 100]
    observed = compare_nodes(client, 'one', 'two', TARGET, rounds=4, wait=Mock())
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    compare = Mock(return_value=observed)
    monkeypatch.setattr(cli, 'compare_nodes', compare)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'one', 'two', '--rounds', '4', '--advice'])
    assert cli.main() == 0
    text = capsys.readouterr().out
    assert '试验建议：节点 A' in text and 'one' not in text and 'two' not in text
    assert compare.call_count == 1 and compare.call_args.kwargs['rounds'] == 4
    assert client.delay.call_count == 8  # no additional probes during evaluation
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare', 'one', 'two', '--advice'])
    assert cli.main() == 1
    assert '未发起测速' in capsys.readouterr().err
    assert compare.call_count == 1
