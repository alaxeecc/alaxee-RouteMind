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


def test_cli_cross_target_displays_actual_sequence(monkeypatch, capsys):
    from routemind.probe.matrix import TargetAttempt
    from routemind.probe.repeat import RepeatAttempt

    result = RepeatResult((42,), 1, TARGETS['gstatic-http'])
    matrix = TargetMatrix((TargetResult('gstatic-http', result),), (
        TargetAttempt('gstatic-http', RepeatAttempt(42)),
        TargetAttempt('gstatic-https', RepeatAttempt(None, 504)),
    ))
    monkeypatch.setattr(cli, 'MihomoClient', Mock)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'check_targets', lambda *a, **kw: matrix)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'check-targets', 'private'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '第 1 次：Google HTTP，42 毫秒' in output
    assert '第 2 次：Google HTTPS，HTTP 504' in output
    assert 'private' not in output


@pytest.mark.parametrize('failures', [0, 1, 2])
def test_measurement_caveats_distinguish_controller_and_censored_samples(failures):
    from routemind.reporting import format_measurement_caveats

    text = format_measurement_caveats((RepeatResult((42,), failures),))
    assert '控制接口的响应状态' in text
    assert '不等同于目标网站的 HTTP 状态' in text
    assert '并非下载速度或对目标网页内容的独立验证' in text
    assert ('中位数排除了这些请求' in text) == (failures > 0)
    assert ('成功次数不同时不宜直接比较中位数' in text) == (failures > 0)


@pytest.mark.parametrize('command', ['sample', 'compare', 'check-targets'])
def test_caveats_shown_in_desktop_and_cli(monkeypatch, capsys, command):
    result = RepeatResult((42,), 1, TARGETS['gstatic-http'])
    comparison = Comparison(result, result)
    matrix = TargetMatrix((TargetResult('gstatic-http', result),))
    desktop = {'sample': lambda: tasks.format_sample(result),
               'compare': lambda: tasks.format_comparison(comparison),
               'check-targets': lambda: tasks.format_matrix(matrix)}[command]()
    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}}
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'repeat_delay', lambda *a, **kw: result)
    monkeypatch.setattr(cli, 'compare_nodes', lambda *a, **kw: comparison)
    monkeypatch.setattr(cli, 'check_targets', lambda *a, **kw: matrix)
    monkeypatch.setattr(sys, 'argv', ['routemind', command, 'a'] + (['b'] if command == 'compare' else []))
    assert cli.main() == 0
    for text in (desktop, capsys.readouterr().out):
        assert '控制接口的响应状态' in text
        assert '中位数排除了这些请求' in text
