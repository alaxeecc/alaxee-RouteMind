from contextlib import contextmanager, nullcontext
from unittest.mock import Mock

from routemind.diagnostics.selftest import check_environment, format_report


def make_client():
    client = Mock()
    client.version.return_value = {'version': 'v1'}
    client.proxies.return_value = {'private-node': {'type': 'Vless'},
                                   'other-private': {'type': 'VMess'},
                                   'group': {'type': 'Selector', 'all': []}}
    client.connections.return_value = {
        'uploadTotal': 5, 'downloadTotal': 7,
        'connections': [{'metadata': {'host': 'private.invalid', 'processPath': 'C:/private.exe'}}],
    }
    return client


def test_diagnostics_no_probe_or_sensitive_output(tmp_path):
    client = make_client()
    path = tmp_path / 'does-not-exist.db'
    report = check_environment(client, store_path=lambda: path, probe_guard=nullcontext,
                               tk_present=lambda: True)
    assert not report.has_errors
    assert [check.state for check in report.checks] == ['ok'] * 6
    output = format_report(report)
    assert '2 个候选节点' in output
    assert all(secret not in output for secret in ['private-node', 'private.invalid', 'private.exe'])
    client.delay.assert_not_called()
    assert not path.exists()


def test_diagnostics_fail_closed_and_sanitize_errors(tmp_path):
    client = make_client()
    client.version.side_effect = RuntimeError('secret-version')
    client.proxies.side_effect = RuntimeError('secret-node')
    client.connections.return_value = {'uploadTotal': None, 'connections': None}
    @contextmanager
    def busy():
        raise RuntimeError('secret-lock')
        yield
    report = check_environment(client, store_path=lambda: tmp_path / 'absent',
                               probe_guard=busy, tk_present=lambda: False)
    assert report.has_errors
    assert [c.state for c in report.checks] == ['error', 'error', 'error', 'error', 'ok', 'warning']
    assert 'secret' not in format_report(report)
    client.delay.assert_not_called()


def test_diagnostics_treats_invalid_existing_db_as_warning(tmp_path):
    path = tmp_path / 'broken.db'
    path.write_text('not a database')
    report = check_environment(make_client(), store_path=lambda: path,
                               probe_guard=nullcontext, tk_present=lambda: True)
    assert not report.has_errors
    assert report.checks[4].state == 'warning'
    assert path.read_text() == 'not a database'
