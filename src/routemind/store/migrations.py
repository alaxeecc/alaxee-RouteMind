"""Versioned SQLite migrations for local probe summaries."""
import sqlite3

APPLICATION_ID = 0x524D4E44  # RMND
SCHEMA_VERSION = 1


def migrate(connection: sqlite3.Connection) -> None:
    # Acquire a write lock before checking, so concurrent first runs cannot race.
    connection.execute('BEGIN IMMEDIATE')
    try:
        version = connection.execute('PRAGMA user_version').fetchone()[0]
        app_id = connection.execute('PRAGMA application_id').fetchone()[0]
        if version == SCHEMA_VERSION and app_id == APPLICATION_ID:
            connection.commit()
            return
        if version != 0 or app_id != 0:
            raise RuntimeError('数据库不属于 RouteMind 或版本不受支持。')
        exists = connection.execute(
            "SELECT 1 FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' LIMIT 1"
        ).fetchone()
        if exists:
            raise RuntimeError('拒绝初始化包含已有对象的数据库。')
        connection.execute('CREATE TABLE metadata (key TEXT PRIMARY KEY, value BLOB NOT NULL)')
        connection.execute('''
            CREATE TABLE probe_runs (
                run_id INTEGER PRIMARY KEY,
                observed_at INTEGER NOT NULL,
                node_id TEXT NOT NULL,
                target_id TEXT NOT NULL,
                method_version INTEGER NOT NULL,
                attempted INTEGER NOT NULL CHECK (attempted BETWEEN 1 AND 10),
                successes INTEGER NOT NULL CHECK (successes BETWEEN 0 AND attempted),
                timeout_responses INTEGER NOT NULL CHECK (timeout_responses = attempted - successes),
                median_ms REAL,
                CHECK ((successes = 0 AND median_ms IS NULL) OR
                       (successes > 0 AND median_ms IS NOT NULL AND median_ms >= 0))
            )
        ''')
        connection.execute('CREATE INDEX probe_runs_node_time ON probe_runs(node_id, observed_at)')
        connection.execute('CREATE INDEX probe_runs_target_time ON probe_runs(target_id, observed_at)')
        connection.execute(f'PRAGMA application_id = {APPLICATION_ID}')
        connection.execute(f'PRAGMA user_version = {SCHEMA_VERSION}')
        connection.commit()
    except BaseException:
        connection.rollback()
        raise
