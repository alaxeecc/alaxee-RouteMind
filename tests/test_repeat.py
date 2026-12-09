from unittest.mock import Mock

import pytest

from routemind.adapter.client import HTTPStatusError
from routemind.adapter.pipe import PipeError
from routemind.cli import TARGET
from routemind.probe.repeat import repeat_delay


def test_repeat_sequential_and_median():
    client = Mock()
    client.delay.side_effect = [100, HTTPStatusError(504), 300, 200]
    wait = Mock()
    result = repeat_delay(client, 'private', TARGET, count=4, interval=2, wait=wait)
    assert result.delays_ms == (100, 300, 200)
    assert result.failures == 1 and result.median_ms == 200
    assert wait.call_count == 3
    assert client.delay.call_count == 4


def test_all_timeouts_no_median():
    client = Mock()
    client.delay.side_effect = HTTPStatusError(504)
    result = repeat_delay(client, 'private', TARGET, count=2, wait=lambda _: None)
    assert result.failures == 2 and result.median_ms is None


@pytest.mark.parametrize('error', [HTTPStatusError(401), HTTPStatusError(500), PipeError('offline')])
def test_controller_errors_abort_without_further_traffic(error):
    client = Mock()
    client.delay.side_effect = error
    wait = Mock()
    with pytest.raises(type(error)):
        repeat_delay(client, 'private', TARGET, count=3, wait=wait)
    assert client.delay.call_count == 1
    wait.assert_not_called()


@pytest.mark.parametrize('kwargs', [{'count': 11}, {'count': 0}, {'interval': 1},
                                    {'interval': float('nan')}, {'timeout_ms': 0}])
def test_invalid_limits_never_probe(kwargs):
    client = Mock()
    with pytest.raises(ValueError):
        repeat_delay(client, 'private', TARGET, **kwargs)
    client.delay.assert_not_called()


def test_ordered_attempts_display_without_persisted_detail():
    from routemind.desktop.tasks import format_sample
    from routemind.probe.repeat import RepeatAttempt, RepeatResult
    from routemind.reporting import format_sample_attempts

    client = Mock()
    client.delay.side_effect = [100, HTTPStatusError(408), 300, HTTPStatusError(504)]
    result = repeat_delay(client, 'private', TARGET, count=4, interval=2, wait=lambda _: None)
    assert result.attempts == (RepeatAttempt(100), RepeatAttempt(None, 408),
                               RepeatAttempt(300), RepeatAttempt(None, 504))
    text = format_sample(result)
    assert '第 1 次：100 毫秒\n第 2 次：HTTP 408\n第 3 次：300 毫秒\n第 4 次：HTTP 504' in text
    assert '保存仅包含汇总' in text
    assert 'private' not in text
    assert format_sample_attempts(RepeatResult((100,), 1)) == ''


def test_repeat_records_completion_after_final_response(monkeypatch):
    from routemind.probe import repeat

    clock = Mock(return_value=1234.9)
    monkeypatch.setattr(repeat, 'time', clock)
    client = Mock()
    client.delay.return_value = 20
    result = repeat_delay(client, 'node', TARGET, count=1)
    assert result.completed_at == 1234
    clock.assert_called_once_with()
