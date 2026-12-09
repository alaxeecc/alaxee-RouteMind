import sqlite3
from concurrent.futures import ThreadPoolExecutor

import pytest

from routemind.probe.repeat import RepeatResult
from routemind.store.local import RETENTION_DAYS, StoreError, save_run
from routemind.store.migrations import APPLICATION_ID, SCHEMA_VERSION, migrate


def test_migrate_idempotent_and_versions():
    with sqlite3.connect(':memory:') as conn:
        migrate(conn)
        migrate(conn)
        assert conn.execute('PRAGMA user_version').fetchone()[0] == SCHEMA_VERSION
        assert conn.execute('PRAGMA application_id').fetchone()[0] == APPLICATION_ID
        conn.execute('PRAGMA user_version=999')
        with pytest.raises(RuntimeError):
            migrate(conn)


def test_refuse_existing_unrelated_database(tmp_path):
    path = tmp_path / 'other.db'
    with sqlite3.connect(path) as conn:
        conn.execute('CREATE TABLE existing (value TEXT)')
        conn.execute("INSERT INTO existing VALUES ('untouched')")
    with pytest.raises(StoreError):
        save_run(path, 'private', RepeatResult((1,), 0))
    with sqlite3.connect(path) as conn:
        assert conn.execute('SELECT value FROM existing').fetchone() == ('untouched',)
        assert conn.execute('PRAGMA application_id').fetchone()[0] == 0


def test_save_identity_privacy_retention_and_wal(tmp_path):
    path = tmp_path / 'local.sqlite3'
    name = 'secret-node-name-🚀'
    sample = RepeatResult((100, 200), 1)
    now = 5_000_000
    save_run(path, name, sample, now=now - (RETENTION_DAYS + 1) * 86400)
    save_run(path, name, sample, now=now)
    save_run(path, name, sample, now=now + 1)
    with sqlite3.connect(path) as conn:
        assert conn.execute('PRAGMA journal_mode').fetchone()[0] == 'wal'
        rows = conn.execute('SELECT node_id, attempted, successes, timeout_responses, median_ms '
                            'FROM probe_runs').fetchall()
    assert len(rows) == 2 and rows[0][0] == rows[1][0]
    assert rows[0][1:] == (3, 2, 1, 150.0)
    for file in tmp_path.iterdir():
        assert name.encode('utf-8') not in file.read_bytes()


def test_pseudonym_differs_between_databases(tmp_path):
    ids = []
    for path in [tmp_path / 'one.db', tmp_path / 'two.db']:
        save_run(path, 'node', RepeatResult((5,), 0), now=1)
        with sqlite3.connect(path) as conn:
            ids.append(conn.execute('SELECT node_id FROM probe_runs').fetchone()[0])
    assert ids[0] != ids[1]


def test_invalid_sample_does_not_create_database(tmp_path):
    path = tmp_path / 'data.db'
    with pytest.raises(StoreError):
        save_run(path, 'node', RepeatResult((-1,), 0))
    assert not path.exists()


def test_concurrent_first_runs(tmp_path):
    path = tmp_path / 'data.db'
    def write(_):
        save_run(path, 'node', RepeatResult((3,), 0), now=1)
    with ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(write, range(4)))
    with sqlite3.connect(path) as conn:
        assert conn.execute('SELECT count(*), count(DISTINCT node_id) FROM probe_runs').fetchone() == (4, 1)


def test_history_is_read_only_and_orders_runs(tmp_path):
    from routemind.store.local import recent_runs

    path = tmp_path / 'missing.db'
    with pytest.raises(StoreError):
        recent_runs(path)
    assert not path.exists()
    save_run(path, 'private', RepeatResult((12,), 0), now=10)
    save_run(path, 'private', RepeatResult((), 1), now=11)
    rows = recent_runs(path, limit=1)
    assert len(rows) == 1
    assert rows[0][0] == 11 and rows[0][2:] == (1, 0, 1, None, 'gstatic-204-http-v1')
    assert 'private' not in repr(rows)


def test_schema_migration_is_atomic_on_error():
    with sqlite3.connect(':memory:') as conn:
        def authorizer(action, arg1, arg2, db, trigger):
            return sqlite3.SQLITE_DENY if action == sqlite3.SQLITE_CREATE_INDEX else sqlite3.SQLITE_OK
        conn.set_authorizer(authorizer)
        with pytest.raises(sqlite3.DatabaseError):
            migrate(conn)
        conn.set_authorizer(None)
        assert conn.execute("SELECT name FROM sqlite_master WHERE type='table'").fetchall() == []
        assert conn.execute('PRAGMA user_version').fetchone()[0] == 0


def test_summary_separates_node_target_version_and_time(tmp_path):
    from routemind.store.local import summarize_node

    path = tmp_path / 'data.db'
    now = 20_000_000
    save_run(path, 'A', RepeatResult((10, 30), 1), now=now - 60)
    save_run(path, 'A', RepeatResult((), 2), now=now)
    save_run(path, 'B', RepeatResult((999,), 0), now=now)
    save_run(path, 'A', RepeatResult((99,), 0), now=now + 100)
    with sqlite3.connect(path) as conn:
        node_id = conn.execute('SELECT node_id FROM probe_runs WHERE observed_at=?', (now,)).fetchone()[0]
        conn.execute('''INSERT INTO probe_runs(observed_at,node_id,target_id,method_version,
                        attempted,successes,timeout_responses,median_ms)
                        VALUES (?, ?, 'other', 1, 1, 1, 0, 500)''', (now, node_id))
        conn.execute('''INSERT INTO probe_runs(observed_at,node_id,target_id,method_version,
                        attempted,successes,timeout_responses,median_ms)
                        VALUES (?, ?, 'gstatic-204-http-v1', 2, 1, 1, 0, 500)''', (now, node_id))
    result = summarize_node(path, 'A', now=now)
    assert (result.runs, result.attempts, result.successes, result.timeout_responses) == (2, 5, 2, 3)
    assert result.latest_at == now and result.latest_median_ms is None
    assert summarize_node(path, 'unknown', now=now).attempts == 0
    assert summarize_node(path, 'A', now=now + 8 * 86400).attempts == 0


def test_summary_missing_db_and_input_validation(tmp_path):
    from routemind.store.local import summarize_node

    path = tmp_path / 'missing.db'
    with pytest.raises(StoreError):
        summarize_node(path, 'node')
    with pytest.raises(StoreError):
        summarize_node(path, 'node', days=31)
    assert not path.exists()


def test_wal_switch_retries_busy_but_not_other_errors(monkeypatch):
    from unittest.mock import Mock

    from routemind.store.local import _enable_wal

    busy = sqlite3.OperationalError('busy')
    busy.sqlite_errorcode = sqlite3.SQLITE_BUSY
    conn = Mock()
    conn.execute.side_effect = [busy, Mock(fetchone=lambda: ('wal',))]
    monkeypatch.setattr('routemind.store.local.time.sleep', lambda _: None)
    _enable_wal(conn)
    assert conn.execute.call_count == 2
    other = sqlite3.OperationalError('other')
    other.sqlite_errorcode = sqlite3.SQLITE_ERROR
    conn.execute.side_effect = other
    with pytest.raises(sqlite3.OperationalError):
        _enable_wal(conn)


def test_reject_unknown_target_before_creating_database(tmp_path):
    path = tmp_path / 'data.db'
    result = RepeatResult((10,), 0, 'http://unknown.invalid/')
    with pytest.raises(StoreError, match='不支持'):
        save_run(path, 'node', result)
    assert not path.exists()


def test_recent_groups_are_scoped_ordered_and_limited(tmp_path):
    from routemind.store.local import summarize_node

    path = tmp_path / 'recent.db'
    now = 20_000_000
    for i in range(5):
        save_run(path, 'a', RepeatResult((10 + i,), 0), now=now - i * 60)
    save_run(path, 'b', RepeatResult((999,), 0), now=now)
    summary = summarize_node(path, 'a', now=now)
    assert summary.runs == 5 and summary.attempts == 5
    assert [r.observed_at for r in summary.recent] == [now, now - 60, now - 120]
    assert [r.median_ms for r in summary.recent] == [10, 11, 12]


def test_multi_target_storage_preserves_existing_default_history(tmp_path):
    from routemind.probe.targets import TARGET_IDS, TARGETS
    from routemind.store.local import recent_runs, summarize_node

    path = tmp_path / 'existing.db'
    now = 20_000_000
    save_run(path, 'private-name', RepeatResult((100,), 0), now=now - 2)
    save_run(path, 'private-name', RepeatResult((999, 1001), 0,
                                              TARGETS['cloudflare-https']), now=now - 1)
    save_run(path, 'private-name', RepeatResult((55,), 0,
                                              TARGETS['gstatic-https']), now=now)
    default = summarize_node(path, 'private-name', now=now)
    cloud = summarize_node(path, 'private-name', target='cloudflare-https', now=now)
    https = summarize_node(path, 'private-name', target='gstatic-https', now=now)
    assert (default.runs, default.attempts, default.latest_median_ms) == (1, 1, 100)
    assert (cloud.runs, cloud.attempts, cloud.latest_median_ms) == (1, 2, 1000)
    assert (https.runs, https.attempts, https.latest_median_ms) == (1, 1, 55)
    assert [row[-1] for row in recent_runs(path)] == [TARGET_IDS['gstatic-https'],
                                                     TARGET_IDS['cloudflare-https'],
                                                     TARGET_IDS['gstatic-http']]
    for file in tmp_path.iterdir():
        assert b'private-name' not in file.read_bytes()


def test_summary_unknown_target_rejected_without_creating_database(tmp_path):
    from routemind.store.local import summarize_node

    path = tmp_path / 'missing.db'
    with pytest.raises(StoreError, match='内置'):
        summarize_node(path, 'private', target='http://localhost/')
    assert not path.exists()


def test_saving_custom_timeout_is_rejected_before_database_creation(tmp_path):
    from routemind.probe.targets import TARGETS

    path = tmp_path / 'never-created.db'
    result = RepeatResult((10,), 0, TARGETS['gstatic-http'], timeout_ms=200)
    with pytest.raises(StoreError, match='5000'):
        save_run(path, 'private', result)
    assert not path.exists()


def test_clear_history_deletes_all_runs_but_preserves_pseudonym_key(tmp_path):
    from routemind.probe.targets import TARGETS
    from routemind.store.local import clear_history, recent_runs, summarize_node

    path = tmp_path / 'data.db'
    save_run(path, 'one', RepeatResult((3,), 0), now=100)
    save_run(path, 'two', RepeatResult((4,), 0, TARGETS['cloudflare-https']), now=101)
    with sqlite3.connect(path) as conn:
        key = conn.execute('SELECT value FROM metadata WHERE key = ?', ('node_id_key',)).fetchone()[0]
        original_id = conn.execute('SELECT node_id FROM probe_runs WHERE observed_at=100').fetchone()[0]
    assert clear_history(path) == 2
    assert recent_runs(path) == []
    assert summarize_node(path, 'one', now=102).attempts == 0
    with sqlite3.connect(path) as conn:
        assert conn.execute('SELECT value FROM metadata WHERE key = ?', ('node_id_key',)).fetchone()[0] == key
    save_run(path, 'one', RepeatResult((5,), 0), now=103)
    with sqlite3.connect(path) as conn:
        assert conn.execute('SELECT node_id FROM probe_runs').fetchone()[0] == original_id


def test_clear_history_never_creates_or_deletes_foreign_database(tmp_path):
    from routemind.store.local import clear_history

    missing = tmp_path / 'missing.sqlite3'
    with pytest.raises(StoreError):
        clear_history(missing)
    assert not missing.exists()
    foreign = tmp_path / 'foreign.sqlite3'
    with sqlite3.connect(foreign) as conn:
        conn.execute('CREATE TABLE things (value TEXT)')
        conn.execute("INSERT INTO things VALUES ('safe')")
    with pytest.raises(StoreError):
        clear_history(foreign)
    with sqlite3.connect(foreign) as conn:
        assert conn.execute('SELECT value FROM things').fetchone() == ('safe',)


def test_delayed_save_uses_completion_time_and_retention_uses_save_time(tmp_path):
    from routemind.store.local import summarize_node

    path = tmp_path / 'history.sqlite3'
    result = RepeatResult((25,), 0, completed_at=1000)
    save_run(path, 'node', result, now=2000)
    summary = summarize_node(path, 'node', now=2000)
    assert summary.latest_at == 1000
    assert summary.recent[0].observed_at == 1000
    old = RepeatResult((30,), 0, completed_at=2001)
    now = 2001 + RETENTION_DAYS * 86400 + 1
    save_run(path, 'node', RepeatResult((35,), 0, completed_at=now), now=now)
    assert summarize_node(path, 'node', now=now).runs == 1
    with pytest.raises(StoreError, match='保留期限'):
        save_run(path, 'node', old, now=now)


@pytest.mark.parametrize('completed', [-1, True, 1001, 1.5])
def test_invalid_completion_time_does_not_create_database(tmp_path, completed):
    path = tmp_path / 'history.sqlite3'
    with pytest.raises(StoreError, match='测量时间无效'):
        save_run(path, 'node', RepeatResult((10,), 0, completed_at=completed), now=1000)
    assert not path.exists()
