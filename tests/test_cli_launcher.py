from unittest.mock import Mock

from routemind import cli_launcher


def test_launcher_configures_redirected_streams_before_command(monkeypatch):
    out, err = Mock(), Mock()
    monkeypatch.setattr(cli_launcher.sys, 'stdout', out)
    monkeypatch.setattr(cli_launcher.sys, 'stderr', err)
    main = Mock(return_value=0)
    monkeypatch.setattr(cli_launcher, 'main', main)
    assert cli_launcher.launch() == 0
    out.reconfigure.assert_called_once_with(encoding='utf-8', errors='backslashreplace')
    err.reconfigure.assert_called_once_with(encoding='utf-8', errors='backslashreplace')
    main.assert_called_once_with()


def test_launcher_accepts_unavailable_or_nonconfigurable_stream():
    cli_launcher._configure_stream(None)
    cli_launcher._configure_stream(object())
    stream = Mock()
    stream.reconfigure.side_effect = OSError('cannot reconfigure')
    cli_launcher._configure_stream(stream)
