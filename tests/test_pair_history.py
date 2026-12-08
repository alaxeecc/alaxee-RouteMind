import sqlite3
import sys
from unittest.mock import Mock

import pytest

from routemind.probe.repeat import RepeatResult
from routemind.probe.targets import TARGETS
from routemind.reporting import format_history_pair
from routemind.store.local import StoreError, save_run, summarize_pair


def test_pair_history_filters_nodes_target_version_and_time(tmp_path):
    path = tmp_path / 'data.db'
    now = 20_000_000
    save_run(path, 'private-A', RepeatResult((10, 20), 0), now=now - 2)
    save_run(path, 'private-A', RepeatResult((), 1), now=now - 1)
    save_run(path, 'private-B', RepeatResult((30,), 1), now=now)
    save_run(path, 'private-B', RepeatResult((999,), 0, TARGETS['gstatic-https']), now=now)
    save_run(path, 'private-B', RepeatResult((999,), 0), now=now + 1)
    save_run(path, 'private-B', RepeatResult((999,), 0), now=now - 8 * 86400)
    with sqlite3.connect(path) as conn:
        node_id = conn.execute('SELECT node_id FROM probe_runs WHERE observed_at=?', (now - 2,)).fetchone()[0]
        conn.execute('''INSERT INTO probe_runs(observed_at,node_id,target_id,method_version,
                        attempted,successes,timeout_responses,median_ms)
                        VALUES (?, ?, 'gstatic-204-http-v1', 2, 1, 1, 0, 999)''', (now, node_id))
    pair = summarize_pair(path, 'private-A', 'private-B', now=now)
    assert (pair.a.runs, pair.a.successes, pair.a.attempts, pair.a.timeout_responses) == (2, 2, 3, 1)
    assert pair.a.latest_at == now - 1 and pair.a.latest_median_ms is None
    assert (pair.b.runs, pair.b.successes, pair.b.attempts, pair.b.latest_median_ms) == (1, 1, 2, 30)
    report = format_history_pair(pair, 'Google HTTP')
    assert '节点 A：2 组' in report and '节点 B：1 组' in report
    assert '无成功样本' in report and '并非配对实验' in report and '不作排名' in report
    assert 'private-A' not in report and 'private-B' not in report and node_id not in report
    assert '999' not in report
    other = summarize_pair(path, 'private-A', 'private-B', now=now, target='gstatic-https')
    assert other.a.runs == 0 and other.b.runs == 1 and other.b.latest_median_ms == 999
    assert '节点 A：没有已保存测量' in format_history_pair(other, 'Google HTTPS')


@pytest.mark.parametrize('args,kwargs', [
    (('a', 'a'), {}), (('', 'b'), {}), (('a', 'b'), {'days': 0}),
    (('a', 'b'), {'days': True}), (('a', 'b'), {'target': 'unknown'}),
    (('a', 'b'), {'now': -1}),
])
def test_pair_history_rejects_invalid_input_without_creating_database(tmp_path, args, kwargs):
    path = tmp_path / 'missing.db'
    with pytest.raises(StoreError):
        summarize_pair(path, *args, **kwargs)
    assert not path.exists()


def test_pair_cli_does_not_contact_core_or_reveal_names(monkeypatch, capsys, tmp_path):
    from routemind import cli

    path = tmp_path / 'data.db'
    save_run(path, 'private-A', RepeatResult((10,), 0))
    client = Mock()
    monkeypatch.setattr(cli, 'MihomoClient', lambda: client)
    monkeypatch.setattr(cli, 'default_path', lambda: path)
    monkeypatch.setattr(sys, 'argv', ['routemind', 'compare-history', '--target', 'gstatic-http',
                                     'private-A', 'private-B'])
    assert cli.main() == 0
    output = capsys.readouterr().out
    assert '节点 A：1 组' in output and '节点 B：没有已保存测量' in output
    assert 'private' not in output and '并非配对实验' in output
    client.proxies.assert_not_called()
    client.delay.assert_not_called()
    client.connections.assert_not_called()
