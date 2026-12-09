from contextlib import nullcontext
from threading import Event
from unittest.mock import Mock

import pytest

from routemind.adapter.pipe import PipeError
from routemind.probe.preflight import check_before_probe

GOOD = {'a': {'type': 'Vless'}, 'b': {'type': 'VMess'}}
CHANGED = {'a': {'type': 'Selector', 'all': ['b']}, 'b': {'type': 'VMess'}}


def test_preflight_checks_fresh_inventory_after_gate():
    client, gate = Mock(), Mock()
    events = []
    gate.check.side_effect = lambda: events.append('gate')
    client.proxies.side_effect = lambda: (events.append('inventory') or GOOD)
    check_before_probe(client, gate, 'a', 'b')
    assert events == ['gate', 'inventory']
    assert client.proxies.call_count == 1


def test_preflight_fails_closed_if_inventory_unavailable():
    client, gate = Mock(), Mock()
    client.proxies.side_effect = PipeError('offline')
    with pytest.raises(PipeError):
        check_before_probe(client, gate, 'a')
    client.delay.assert_not_called()


@pytest.mark.parametrize('command', ['delay', 'sample', 'compare', 'check-targets'])
def test_cli_stops_if_selected_candidate_changes(monkeypatch, capsys, command):
    import sys

    from routemind import cli

    client, gate, save = Mock(), Mock(), Mock()
    # For delay, change before the first request; other operations change after one.
    inventory = [GOOD, CHANGED] if command == 'delay' else [GOOD, GOOD, CHANGED]
    client.proxies.side_effect = inventory
    client.delay.return_value = 10
    args = ['routemind', command, 'a']
    if command == 'compare':
        args.append('b')
    if command == 'sample':
        args.append('--save')
    monkeypatch.setattr(sys, 'argv', args)
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'ActivityGate', lambda client: gate)
    monkeypatch.setattr(cli, 'save_run', save)
    for key in ('repeat_delay', 'compare_nodes', 'check_targets'):
        original = getattr(cli, key)
        monkeypatch.setattr(cli, key, lambda *a, _f=original, **kw: _f(*a, wait=lambda _: None, **kw))
    assert cli.main() == 1
    assert client.delay.call_count == (0 if command == 'delay' else 1)
    save.assert_not_called()
    assert '节点不存在或类型未列入候选' in capsys.readouterr().err


@pytest.mark.parametrize('operation', ['sample', 'compare', 'matrix'])
def test_desktop_task_stops_if_candidate_changes(monkeypatch, operation):
    from routemind.desktop import tasks

    client = Mock()
    client.proxies.side_effect = [GOOD, GOOD, CHANGED]
    client.delay.return_value = 10
    monkeypatch.setattr(tasks, 'ActivityGate', lambda *args, **kwargs: Mock())
    monkeypatch.setattr(tasks, '_wait', lambda *args: None)
    fn = getattr(tasks, operation)
    args = (client, 'a', 'b', Event()) if operation == 'compare' else (client, 'a', Event())
    with pytest.raises(ValueError, match='节点不存在或类型未列入候选'):
        fn(*args)
    assert client.delay.call_count == 1


@pytest.mark.parametrize('times', [[0, 2.1], [1, 0], [0, float('nan')]])
def test_preflight_rejects_stale_inventory(monkeypatch, times):
    from routemind.probe.activity import ActivityError

    client, gate = Mock(), Mock()
    client.proxies.return_value = GOOD
    with pytest.raises(ActivityError, match='可能已过时'):
        check_before_probe(client, gate, 'a', clock=Mock(side_effect=times))
    client.delay.assert_not_called()


def test_preflight_reuses_inventory_for_additional_group_check():
    client, gate, validation = Mock(), Mock(), Mock()
    client.proxies.return_value = GOOD
    check_before_probe(client, gate, 'a', 'b', validate_inventory=validation)
    validation.assert_called_once_with(GOOD)
    client.proxies.assert_called_once_with()


def test_preflight_does_not_run_group_check_on_invalid_candidate():
    client, gate, validation = Mock(), Mock(), Mock()
    client.proxies.return_value = CHANGED
    with pytest.raises(ValueError):
        check_before_probe(client, gate, 'a', validate_inventory=validation)
    validation.assert_not_called()
