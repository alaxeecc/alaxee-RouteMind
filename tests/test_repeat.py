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
