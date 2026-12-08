from unittest.mock import Mock

import pytest

from routemind.adapter.overview import Overview
from routemind.probe.activity import ActivityError, ActivityGate
from routemind.probe.compare import compare_nodes
from routemind.probe.repeat import repeat_delay


def snapshot(upload, download):
    return Overview(active_count=None, upload_bytes=upload, download_bytes=download, memory_bytes=None)


def gate_fixture(monkeypatch, samples, times):
    from routemind.probe import activity
    read = Mock(side_effect=samples)
    wait = Mock()
    monkeypatch.setattr(activity, 'get_overview', read)
    return ActivityGate(Mock(), wait=wait, clock=Mock(side_effect=times)), read, wait


def test_activity_allows_low_load_without_exposing_connection_data(monkeypatch):
    gate, read, wait = gate_fixture(monkeypatch, [snapshot(100, 100), snapshot(200, 300)], [9.9, 10, 11, 11.1])
    assert gate.check() is None
    assert read.call_count == 2
    wait.assert_called_once_with(1.0)


@pytest.mark.parametrize('first,second', [
    (snapshot(0, 0), snapshot(0, 1024 * 1024)),
    (snapshot(0, 0), snapshot(512 * 1024, 0)),
])
def test_activity_rejects_high_traffic(monkeypatch, first, second):
    gate, _, _ = gate_fixture(monkeypatch, [first, second], [9.9, 10, 11, 11.1])
    with pytest.raises(ActivityError, match='较高'):
        gate.check()


def test_activity_rejects_missing_first_counter_without_wait(monkeypatch):
    gate, read, wait = gate_fixture(monkeypatch, [snapshot(None, 1)], [9.9, 10])
    with pytest.raises(ActivityError, match='无法判断'):
        gate.check()
    assert read.call_count == 1
    wait.assert_not_called()


@pytest.mark.parametrize('first,second,times', [
    (snapshot(1, 1), snapshot(0, 1), [9.9, 10, 11, 11.1]),
    (snapshot(1, 1), snapshot(1, 0), [9.9, 10, 11, 11.1]),
    (snapshot(1, 1), snapshot(1, None), [9.9, 10, 11, 11.1]),
    (snapshot(1, 1), snapshot(1, 2), [9.9, 10, 10, 10.1]),
    (snapshot(1, 1), snapshot(1, 2), [9.9, 10, float('nan'), 11.1]),
])
def test_activity_fails_closed_for_reset_missing_or_bad_clock(monkeypatch, first, second, times):
    gate, _, _ = gate_fixture(monkeypatch, [first, second], times)
    with pytest.raises(ActivityError):
        gate.check()


def test_repeat_aborts_if_activity_increases_mid_run():
    client = Mock()
    client.delay.return_value = 30
    before = Mock(side_effect=[None, ActivityError('busy')])
    with pytest.raises(ActivityError):
        repeat_delay(client, 'node', 'target', count=3, wait=Mock(), before_each=before)
    assert client.delay.call_count == 1


def test_compare_aborts_without_partial_results_when_busy():
    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}, 'b': {'type': 'Vless'}}
    client.delay.return_value = 30
    before = Mock(side_effect=[None, ActivityError('busy')])
    with pytest.raises(ActivityError):
        compare_nodes(client, 'a', 'b', 'target', wait=Mock(), before_each=before)
    assert client.delay.call_count == 1


@pytest.mark.parametrize('action', ['delay', 'sample', 'compare', 'check-targets'])
def test_cli_traffic_gate_blocks_active_probe(monkeypatch, capsys, action):
    import sys
    from contextlib import nullcontext

    from routemind import cli

    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}, 'b': {'type': 'VMess'}}
    argv = ['routemind', action, 'a'] + (['b'] if action == 'compare' else [])
    monkeypatch.setattr(sys, 'argv', argv)
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    gate = Mock()
    gate.check.side_effect = ActivityError('检测到较高的内核流量')
    monkeypatch.setattr(cli, 'ActivityGate', lambda client: gate)
    assert cli.main() == 1
    client.delay.assert_not_called()
    assert '较高' in capsys.readouterr().err


def test_cli_sampling_never_saves_partial_run_when_traffic_rises(monkeypatch):
    import sys
    from contextlib import nullcontext

    from routemind import cli

    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}}
    client.delay.return_value = 30
    gate = Mock()
    gate.check.side_effect = [None, ActivityError('busy')]
    save = Mock()
    monkeypatch.setattr(sys, 'argv', ['routemind', 'sample', '--save', '--count', '2',
                                     '--interval', '2', 'a'])
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'ActivityGate', lambda client: gate)
    monkeypatch.setattr(cli, 'save_run', save)
    # Avoid waiting in this unit test while leaving the actual flow intact.
    real_repeat = cli.repeat_delay
    monkeypatch.setattr(cli, 'repeat_delay', lambda *args, **kw: real_repeat(*args, **kw, wait=lambda _: None))
    assert cli.main() == 1
    assert client.delay.call_count == 1
    save.assert_not_called()


@pytest.mark.parametrize('times', [
    [0, 2.1, 3.1, 3.2],  # stale first response
    [0, 0.1, 1.1, 3.2],  # stale second response
    [0, 0.1, 2.2, 2.3],  # suspended/delayed sampling
    [0, 0.1, 0.9, 1.0],  # short or faulty wait
    [0, -0.1, 0.9, 1.0], # clock moved backwards
])
def test_activity_rejects_stale_or_invalid_timing(monkeypatch, times):
    gate, _, _ = gate_fixture(monkeypatch, [snapshot(0, 0), snapshot(0, 1)], times)
    with pytest.raises(ActivityError):
        gate.check()


def test_activity_slow_response_cannot_hide_busy_rate(monkeypatch):
    gate, _, _ = gate_fixture(monkeypatch,
                              [snapshot(0, 0), snapshot(0, 1024 * 1024)],
                              [0, 0.1, 1.1, 2.9])
    with pytest.raises(ActivityError, match='较高'):
        gate.check()


def test_stale_second_snapshot_aborts_batch_before_delay(monkeypatch):
    from routemind.probe import activity

    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}}
    monkeypatch.setattr(activity, 'get_overview', Mock(side_effect=[snapshot(0, 0), snapshot(0, 0)]))
    gate = ActivityGate(client, wait=Mock(), clock=Mock(side_effect=[0, 0.1, 1.1, 3.2]))
    with pytest.raises(ActivityError, match='耗时异常'):
        repeat_delay(client, 'a', 'target', count=2, wait=Mock(), before_each=gate.check)
    client.delay.assert_not_called()
