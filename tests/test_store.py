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
    assert rows[0][0] == 11 and rows[0][2:] == (1, 0, 1, None)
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
