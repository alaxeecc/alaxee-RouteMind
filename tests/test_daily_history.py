"""Daily coverage is read-only, UTC based and never treats missing data as failure."""
import sqlite3
from contextlib import nullcontext
from datetime import UTC, datetime
from unittest.mock import Mock

import pytest

from routemind import cli
from routemind.probe.repeat import RepeatResult
from routemind.probe.targets import TARGETS
from routemind.reporting import format_daily_coverage
from routemind.store.local import StoreError, save_run, summarize_daily


def test_daily_coverage_filters_and_utc_boundaries(tmp_path):
    path = tmp_path / 'data.sqlite3'
    midnight = int(datetime(2026, 12, 9, tzinfo=UTC).timestamp())
    now = midnight + 60
    save_run(path, 'a', RepeatResult((10,), 0), now=midnight - 1)
    save_run(path, 'a', RepeatResult((), 1), now=midnight)
    save_run(path, 'a', RepeatResult((20,), 0), now=now + 1)
    save_run(path, 'b', RepeatResult((30,), 0), now=midnight)
    save_run(path, 'a', RepeatResult((40,), 0, TARGETS['gstatic-https']), now=midnight)
    save_run(path, 'a', RepeatResult((50,), 0), now=midnight)
    with sqlite3.connect(path) as conn:
        conn.execute('UPDATE probe_runs SET method_version = 99 WHERE median_ms = 50')
    days = summarize_daily(path, 'a', 3, now=now)
    assert [(x.day_start, x.runs, x.successes, x.attempts, x.timeout_responses) for x in days] == [
        (midnight, 1, 0, 1, 1), (midnight - 86400, 1, 1, 1, 0),
        (midnight - 2 * 86400, 0, 0, 0, 0),
    ]
    text = format_daily_coverage(days, 'Google HTTP')
    assert '2026-12-09：1 组，成功 0/1' in text
    assert '2026-12-07：无已保存记录（不代表失败）' in text
    assert '今天尚未结束' in text and '不代表全天可用性' in text
    assert '旧记录可能使用保存时间' in text
    assert '节点名称' not in text


def test_coverage_read_only_and_rejects_invalid_input(tmp_path):
    path = tmp_path / 'missing.sqlite3'
    with pytest.raises(StoreError):
        summarize_daily(path, 'a', now=7 * 86400)
    assert not path.exists()
    save_run(path, 'a', RepeatResult((5,), 0), now=7 * 86400)
    for kwargs in ({'days': 0}, {'days': 31}, {'days': True}, {'target': 'unknown'},
                   {'now': True}, {'now': -1}, {'now': 253402300800}, {'now': 1}):
        with pytest.raises(StoreError):
            summarize_daily(path, 'a', **kwargs)
    with sqlite3.connect(path) as conn:
        before = conn.execute('SELECT count(*) FROM probe_runs').fetchone()
    assert len(summarize_daily(path, 'a', 7, now=7 * 86400)) == 7
    with sqlite3.connect(path) as conn:
        after = conn.execute('SELECT count(*) FROM probe_runs').fetchone()
    assert before == after


def test_daily_cli_does_not_probe(monkeypatch, capsys, tmp_path):
    import sys

    path = tmp_path / 'data.sqlite3'
    now = int(datetime.now(UTC).timestamp())
    save_run(path, 'secret', RepeatResult((4,), 0), now=now)
    client = Mock()
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'active_probe', nullcontext)
    monkeypatch.setattr(cli, 'default_path', lambda: path)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'daily-history', 'secret'])
    assert cli.main() == 0
    assert '不代表全天可用性' in capsys.readouterr().out
    client.assert_not_called()
    client.delay.assert_not_called()
