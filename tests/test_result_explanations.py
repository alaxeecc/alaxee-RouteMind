import sys
from contextlib import nullcontext
from unittest.mock import Mock

import pytest

from routemind import cli
from routemind.desktop import tasks
from routemind.probe.compare import Comparison
from routemind.probe.matrix import TargetMatrix, TargetResult
from routemind.probe.repeat import RepeatResult
from routemind.probe.targets import TARGETS


@pytest.mark.parametrize('result', [RepeatResult((20,), 1), RepeatResult((), 2), RepeatResult((10, 20), 0)])
def test_desktop_measurement_explains_success_median_and_timeouts(result):
    sample = tasks.format_sample(result)
    compared = tasks.format_comparison(Comparison(result, result))
    matrix = tasks.format_matrix(TargetMatrix((TargetResult('gstatic-http', result),)))
    for text in (sample, compared, matrix):
        assert '成功样本中位数' in text
        assert '中位数只包含成功请求' in text
        assert 'HTTP 408/504 不等于节点故障' in text
        if not result.delays_ms:
            assert '无成功样本' in text


@pytest.mark.parametrize('command', ['sample', 'compare', 'check-targets'])
def test_cli_measurements_explain_partial_success(monkeypatch, capsys, command):
    result = RepeatResult((42,), 1, TARGETS['gstatic-http'])
    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}, 'b': {'type': 'Vless'}}
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'repeat_delay', lambda *a, **kw: result)
    monkeypatch.setattr(cli, 'compare_nodes', lambda *a, **kw: Comparison(result, result))
    monkeypatch.setattr(cli, 'check_targets', lambda *a, **kw: TargetMatrix((TargetResult('gstatic-http', result),)))
    monkeypatch.setattr(sys, 'argv', ['routemind', command, 'a'] + (['b'] if command == 'compare' else []))
    assert cli.main() == 0
    text = capsys.readouterr().out
    assert '42 ms' in text
    assert '成功样本' in text and '中位数只包含成功请求' in text
    assert 'HTTP 408/504 不等于节点故障' in text
