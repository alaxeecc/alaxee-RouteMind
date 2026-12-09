from unittest.mock import Mock

import pytest

from routemind.adapter import pipe


def test_pinned_transport_passes_initial_name_to_each_request(monkeypatch):
    discover = Mock(return_value='sensitive-pipe')
    get = Mock(return_value=(200, b'{}'))
    monkeypatch.setattr(pipe, 'discover_pipe', discover)
    monkeypatch.setattr(pipe, 'get', get)
    transport = pipe.pinned_transport()
    assert transport('/version', 2.0) == (200, b'{}')
    assert transport('/proxies', 4.0) == (200, b'{}')
    discover.assert_called_once_with()
    assert get.call_args_list[0].kwargs == {'expected_pipe': 'sensitive-pipe'}
    assert get.call_args_list[1].kwargs == {'expected_pipe': 'sensitive-pipe'}


def test_pipe_change_fails_before_platform_io_without_exposing_names(monkeypatch):
    monkeypatch.setattr(pipe, 'discover_pipe', lambda: 'new-private-pipe')
    with pytest.raises(pipe.PipeError, match='管道变化') as exc:
        pipe.get('/proxies', expected_pipe='old-private-pipe')
    assert 'new-private-pipe' not in str(exc.value)
    assert 'old-private-pipe' not in str(exc.value)


def test_pinning_discovery_failure_stops_without_transport(monkeypatch):
    monkeypatch.setattr(pipe, 'discover_pipe', Mock(side_effect=pipe.PipeError('unavailable')))
    with pytest.raises(pipe.PipeError):
        pipe.pinned_transport()
