import sqlite3

import pytest

from routemind.probe.repeat import RepeatResult
from routemind.probe.targets import TARGETS
from routemind.reporting import format_target_history
from routemind.store.local import StoreError, save_run, summarize_targets


def test_history_is_scoped_to_node_target_version_and_window(tmp_path):
    path = tmp_path / 'data.sqlite3'
    now = 20_000_000
    save_run(path, 'private-node', RepeatResult((10, 20), 0), now=now - 1)
    save_run(path, 'private-node', RepeatResult((200,), 1, TARGETS['gstatic-https']), now=now)
    save_run(path, 'other-node', RepeatResult((999,), 0), now=now)
    save_run(path, 'private-node', RepeatResult((888,), 0), now=now + 1)
    with sqlite3.connect(path) as conn:
        node_id = conn.execute('SELECT node_id FROM probe_runs WHERE observed_at=?', (now - 1,)).fetchone()[0]
        conn.execute('''INSERT INTO probe_runs(observed_at,node_id,target_id,method_version,
                        attempted,successes,timeout_responses,median_ms)
                        VALUES (?, ?, 'unknown-target', 1, 1, 1, 0, 500)''', (now, node_id))
        conn.execute('''INSERT INTO probe_runs(observed_at,node_id,target_id,method_version,
                        attempted,successes,timeout_responses,median_ms)
                        VALUES (?, ?, 'gstatic-204-http-v1', 2, 1, 1, 0, 500)''', (now, node_id))
    history = summarize_targets(path, 'private-node', now=now)
    assert [r.target_key for r in history] == list(TARGETS)
    assert [(r.runs, r.attempts, r.successes, r.timeout_responses, r.latest_median_ms)
            for r in history] == [(1, 2, 2, 0, 15), (1, 2, 1, 1, 200), (0, 0, 0, 0, None)]
    text = format_target_history(history, 7)
    assert 'private-node' not in text and node_id not in text
    assert 'Google HTTP' in text and 'Cloudflare HTTPS：没有已保存测量' in text
    assert '不可混合排名' in text and '500' not in text
    assert all(row.runs == 0 for row in summarize_targets(path, 'private-node', now=now + 8 * 86400))


def test_target_history_missing_db_no_side_effect(tmp_path):
    path = tmp_path / 'missing.db'
    with pytest.raises(StoreError):
        summarize_targets(path, 'node')
    with pytest.raises(StoreError):
        summarize_targets(path, 'node', days=31)
    assert not path.exists()


def test_cli_target_history_does_not_probe_or_reveal_name(monkeypatch, capsys):
    import sys
    from unittest.mock import Mock

    from routemind import cli
    from routemind.store.local import TargetHistory

    client = Mock()
    monkeypatch.setattr(sys, 'argv', ['routemind', 'target-history', '--days', '3', 'private'])
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'default_path', lambda: 'local-db')
    loader = Mock(return_value=(TargetHistory('gstatic-http', 1, 1, 1, 0, 1000, 5),))
    monkeypatch.setattr(cli, 'summarize_targets', loader)
    assert cli.main() == 0
    loader.assert_called_once_with('local-db', 'private', 3)
    client.proxies.assert_not_called()
    client.delay.assert_not_called()
    assert 'private' not in capsys.readouterr().out
