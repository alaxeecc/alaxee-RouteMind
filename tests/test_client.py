import json
from urllib.parse import parse_qs, unquote, urlsplit

import pytest

from routemind.adapter.client import ApiError, MihomoClient
from routemind.adapter.pipe import PipeError, parse_response
from routemind.cli import TARGET


def test_delay_encodes_name_and_target():
    calls = []
    def transport(path, timeout):
        calls.append((path, timeout))
        return 200, b'{"delay": 486}'
    client = MihomoClient(transport)
    assert client.delay('节点 /?#', TARGET) == 486
    path = urlsplit(calls[0][0])
    assert unquote(path.path.removeprefix('/proxies/').removesuffix('/delay')) == '节点 /?#'
    assert parse_qs(path.query) == {'url': [TARGET], 'timeout': ['5000']}
    assert calls[0][1] == 10


def test_delay_validation_and_no_write():
    def transport(path, timeout):
        raise AssertionError('must not call transport')
    c = MihomoClient(transport)
    with pytest.raises(ValueError):
        c.delay('x', 'http://localhost/')
    with pytest.raises(ValueError):
        c.delay('x', TARGET, 1)


def test_api_errors_do_not_leak_body():
    client = MihomoClient(lambda p, t: (500, b'secret-node'))
    with pytest.raises(ApiError, match='HTTP 500') as error:
        client.proxies()
    assert 'secret-node' not in str(error.value)


def test_bad_delay_response():
    client = MihomoClient(lambda p, t: (200, json.dumps({'delay': True}).encode()))
    with pytest.raises(ApiError):
        client.delay('x', TARGET)


def test_http_content_length_and_chunked():
    assert parse_response(b'HTTP/1.0 200 OK\r\nContent-Length: 2\r\n\r\n{}') == (200, b'{}')
    assert parse_response(b'HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\n\r\n2\r\n{}\r\n0\r\n\r\n') == (200, b'{}')
    with pytest.raises(PipeError):
        parse_response(b'HTTP/1.0 200 OK\r\nContent-Length: 20\r\n\r\n{}')


def test_proxy_response_requires_mapping():
    client = MihomoClient(lambda p, t: (200, b'{"proxies": []}'))
    with pytest.raises(ApiError):
        client.proxies()


def test_migration_does_not_create_tables():
    import sqlite3

    from routemind.store.migrations import migrate

    conn = sqlite3.connect(':memory:')
    migrate(conn)
    assert conn.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall() == []
    conn.execute('PRAGMA user_version=1')
    with pytest.raises(RuntimeError):
        migrate(conn)


def test_pipe_name_pattern():
    from routemind.adapter.pipe import PIPE_PATTERN

    assert PIPE_PATTERN.fullmatch(r'MihomoParty\mihomo-user-Console-1234')
    assert PIPE_PATTERN.fullmatch(r'MihomoParty\mihomo-admin-user-name-345')
    assert not PIPE_PATTERN.fullmatch(r'MihomoParty\mihomo-other-Console-1234')
    assert not PIPE_PATTERN.fullmatch(r'MihomoParty\mihomo-user-Console-notpid')
