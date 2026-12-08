from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from routemind.probe import guard


class FakeWinError(Exception):
    pass


def api_fixture(monkeypatch, status=0):
    handle = Mock()
    api = SimpleNamespace(CreateMutex=Mock(return_value=handle), WaitForSingleObject=Mock(return_value=status),
                          ReleaseMutex=Mock(), WAIT_TIMEOUT=258, WAIT_ABANDONED=128, WAIT_OBJECT_0=0)
    monkeypatch.setattr(guard, '_windows_api', lambda: (SimpleNamespace(error=FakeWinError), api))
    return api, handle


def test_guard_acquires_and_releases_even_on_error(monkeypatch):
    api, handle = api_fixture(monkeypatch)
    with pytest.raises(ValueError), guard.active_probe():
        raise ValueError('failure')
    api.WaitForSingleObject.assert_called_once_with(handle, 0)
    api.ReleaseMutex.assert_called_once_with(handle)
    handle.Close.assert_called_once()


def test_busy_guard_does_not_run_probe(monkeypatch):
    api, handle = api_fixture(monkeypatch, 258)
    with pytest.raises(guard.ProbeGuardError, match='正在运行'), guard.active_probe():
        pytest.fail('must not run')
    api.ReleaseMutex.assert_not_called()
    handle.Close.assert_called_once()


def test_abandoned_guard_fails_closed(monkeypatch):
    api, handle = api_fixture(monkeypatch, 128)
    with pytest.raises(guard.ProbeGuardError, match='异常中断'), guard.active_probe():
        pytest.fail('must not run')
    api.ReleaseMutex.assert_called_once_with(handle)
    handle.Close.assert_called_once()


def test_guard_access_failure_does_not_leak_details(monkeypatch):
    api, _ = api_fixture(monkeypatch)
    api.CreateMutex.side_effect = FakeWinError('private details')
    with pytest.raises(guard.ProbeGuardError) as exc, guard.active_probe():
        pytest.fail('must not run')
    assert 'private details' not in str(exc.value)


@pytest.mark.parametrize('arguments', [
    ['delay', 'secret'],
    ['sample', 'secret'],
    ['compare', 'secret-a', 'secret-b'],
])
def test_cli_busy_guard_never_contacts_core(monkeypatch, capsys, arguments):
    import sys
    from contextlib import contextmanager

    from routemind import cli

    client = Mock()
    monkeypatch.setattr(sys, 'argv', ['routemind', *arguments])
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    @contextmanager
    def busy():
        raise guard.ProbeGuardError('正在运行')
        yield
    monkeypatch.setattr(cli, 'active_probe', busy)
    assert cli.main() == 1
    assert '正在运行' in capsys.readouterr().err
    client.delay.assert_not_called()
    client.proxies.assert_not_called()


def test_release_error_is_sanitized_and_handle_closed(monkeypatch):
    api, handle = api_fixture(monkeypatch)
    api.ReleaseMutex.side_effect = FakeWinError('private details')
    with pytest.raises(guard.ProbeGuardError) as exc, guard.active_probe():
        pass
    assert 'private details' not in str(exc.value)
    handle.Close.assert_called_once()


@pytest.mark.parametrize('action', ['delay', 'sample'])
def test_cli_refuses_to_probe_groups_or_local_entries(monkeypatch, action):
    import sys
    from contextlib import nullcontext

    from routemind import cli

    client = Mock()
    client.proxies.return_value = {'hidden-group': {'type': 'Selector', 'all': []}}
    monkeypatch.setattr(sys, 'argv', ['routemind', action, 'hidden-group'])
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    assert cli.main() == 1
    client.delay.assert_not_called()


def test_cli_custom_timeout_save_is_rejected_before_probing(monkeypatch, capsys):
    import sys

    from routemind import cli

    client = Mock()
    monkeypatch.setattr(sys, 'argv', ['routemind', 'sample', '--save', '--timeout', '1000', 'node'])
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    assert cli.main() == 1
    assert '5000' in capsys.readouterr().err
    client.delay.assert_not_called()
    client.proxies.assert_not_called()
