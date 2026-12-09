"""Opt-in pseudonymous local summaries. Raw node names never enter SQL."""
import hashlib
import hmac
import os
import secrets
import sqlite3
import time
from contextlib import closing
from dataclasses import dataclass
from pathlib import Path

from routemind.probe.repeat import RepeatResult
from routemind.probe.targets import DEFAULT_TARGET, TARGET_IDS, TARGETS
from routemind.store.migrations import migrate

RETENTION_DAYS = 30
TARGET_ID = TARGET_IDS[DEFAULT_TARGET]
METHOD_VERSION = 1


class StoreError(Exception):
    pass


def default_path() -> Path:
    if os.name != 'nt' or not os.environ.get('LOCALAPPDATA'):
        raise StoreError('无法确定 Windows 本地应用数据目录。')
    return Path(os.environ['LOCALAPPDATA']) / 'RouteMind' / 'observations.sqlite3'


def _enable_wal(conn: sqlite3.Connection) -> None:
    # Switching journal mode may immediately return SQLITE_BUSY even with busy_timeout.
    deadline = time.monotonic() + 5
    while True:
        try:
            mode = conn.execute('PRAGMA journal_mode=WAL').fetchone()[0]
            if str(mode).lower() != 'wal':
                raise StoreError('无法启用 SQLite WAL 模式。')
            return
        except sqlite3.OperationalError as exc:
            code = getattr(exc, 'sqlite_errorcode', None)
            if code is None or (code & 0xff) not in (sqlite3.SQLITE_BUSY, sqlite3.SQLITE_LOCKED):
                raise
            remaining = deadline - time.monotonic()
            if remaining <= 0:
                raise
            time.sleep(min(0.05, remaining))


def save_run(path: Path, name: str, result: RepeatResult, *, now: int | None = None) -> None:
    """Write one completed run atomically and prune summaries older than 30 days.

    The database-specific key lives in this database: IDs are pseudonyms, not
    anonymisation against an attacker who can read the database and guess names.
    """
    if not name:
        raise StoreError('节点名不能为空。')
    target_key = next((key for key, value in TARGETS.items() if value == result.target), None)
    if target_key is None:
        raise StoreError('不支持保存此测试目标的结果。')
    if result.timeout_ms != 5000:
        raise StoreError('仅支持保存超时为 5000 毫秒的测量。')
    attempted = len(result.delays_ms) + result.failures
    if not 1 <= attempted <= 10 or result.failures < 0:
        raise StoreError('测量结果无效。')
    if any(isinstance(value, bool) or not isinstance(value, int) or value < 0
           for value in result.delays_ms):
        raise StoreError('测量结果无效。')
    timestamp = int(time.time()) if now is None else now
    if not isinstance(timestamp, int) or isinstance(timestamp, bool) or timestamp < 0:
        raise StoreError('时间戳无效。')
    observed = timestamp if result.completed_at is None else result.completed_at
    if (isinstance(observed, bool) or not isinstance(observed, int) or observed < 0
            or observed > timestamp or observed < timestamp - RETENTION_DAYS * 86400):
        raise StoreError('测量时间无效、超过保留期限或在未来；请检查系统时间并重新测量。')
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with closing(sqlite3.connect(path, timeout=5)) as conn:
            # Verify identity before changing journal mode on a pre-existing database.
            migrate(conn)
            _enable_wal(conn)
            with conn:
                conn.execute('INSERT OR IGNORE INTO metadata(key, value) VALUES (?, ?)',
                             ('node_id_key', secrets.token_bytes(32)))
                row = conn.execute('SELECT value FROM metadata WHERE key = ?',
                                   ('node_id_key',)).fetchone()
                if row is None or not isinstance(row[0], bytes) or len(row[0]) != 32:
                    raise StoreError('数据库节点标识密钥无效。')
                node_id = hmac.new(row[0], name.encode('utf-8'), hashlib.sha256).hexdigest()
                conn.execute('''INSERT INTO probe_runs
                    (observed_at, node_id, target_id, method_version, attempted, successes,
                     timeout_responses, median_ms) VALUES (?, ?, ?, ?, ?, ?, ?, ?)''',
                    (observed, node_id, TARGET_IDS[target_key], METHOD_VERSION, attempted,
                     len(result.delays_ms), result.failures, result.median_ms))
                conn.execute('DELETE FROM probe_runs WHERE observed_at < ?',
                             (timestamp - RETENTION_DAYS * 86400,))
    except (OSError, sqlite3.Error, RuntimeError, UnicodeError) as exc:
        raise StoreError('本地样本保存失败，未输出数据库或节点详情。') from exc


def recent_runs(path: Path, limit: int = 20) -> list[tuple[int, str, int, int, int, float | None, str]]:
    """Read existing summaries without creating or migrating a database."""
    from routemind.store.migrations import APPLICATION_ID, SCHEMA_VERSION

    if not 1 <= limit <= 100:
        raise StoreError('查询数量须在 1–100 之间。')
    if not path.is_file():
        raise StoreError('尚无本地样本数据库。')
    try:
        uri = path.resolve().as_uri() + '?mode=ro'
        with closing(sqlite3.connect(uri, uri=True, timeout=5)) as conn:
            version = conn.execute('PRAGMA user_version').fetchone()[0]
            app_id = conn.execute('PRAGMA application_id').fetchone()[0]
            if app_id != APPLICATION_ID or version != SCHEMA_VERSION:
                raise StoreError('数据库不属于 RouteMind 或版本不受支持。')
            rows = conn.execute('''SELECT observed_at, node_id, attempted, successes,
                                          timeout_responses, median_ms, target_id
                                   FROM probe_runs ORDER BY observed_at DESC, run_id DESC LIMIT ?''',
                                (limit,)).fetchall()
            return list(rows)
    except (OSError, sqlite3.Error, ValueError) as exc:
        raise StoreError('读取本地样本失败，未输出数据库详情。') from exc


@dataclass(frozen=True)
class RunSummary:
    observed_at: int
    attempts: int
    successes: int
    timeout_responses: int
    median_ms: float | None


@dataclass(frozen=True)
class NodeSummary:
    days: int
    runs: int
    attempts: int
    successes: int
    timeout_responses: int
    latest_at: int | None
    latest_median_ms: float | None
    recent: tuple[RunSummary, ...] = ()


def summarize_node(path: Path, name: str, days: int = 7, *,
                   target: str = DEFAULT_TARGET, now: int | None = None) -> NodeSummary:
    """Summarize matching runs, never combining targets or measurement versions."""
    from routemind.store.migrations import APPLICATION_ID, SCHEMA_VERSION

    if not name or isinstance(days, bool) or not isinstance(days, int) or not 1 <= days <= 30:
        raise StoreError('节点名不能为空，统计天数须在 1–30 之间。')
    if target not in TARGET_IDS:
        raise StoreError('仅支持内置测试目标。')
    timestamp = int(time.time()) if now is None else now
    if not isinstance(timestamp, int) or isinstance(timestamp, bool) or timestamp < 0:
        raise StoreError('时间戳无效。')
    if not path.is_file():
        raise StoreError('尚无本地样本数据库。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True,
                                     timeout=5)) as conn:
            conn.execute('BEGIN')  # consistent snapshot across metadata and aggregate reads
            if (conn.execute('PRAGMA application_id').fetchone()[0] != APPLICATION_ID or
                    conn.execute('PRAGMA user_version').fetchone()[0] != SCHEMA_VERSION):
                raise StoreError('数据库不属于 RouteMind 或版本不受支持。')
            key_row = conn.execute('SELECT value FROM metadata WHERE key = ?', ('node_id_key',)).fetchone()
            if key_row is None or not isinstance(key_row[0], bytes) or len(key_row[0]) != 32:
                raise StoreError('数据库节点标识密钥无效。')
            node_id = hmac.new(key_row[0], name.encode('utf-8'), hashlib.sha256).hexdigest()
            row = conn.execute('''
                SELECT COUNT(*), COALESCE(SUM(attempted), 0), COALESCE(SUM(successes), 0),
                       COALESCE(SUM(timeout_responses), 0),
                       MAX(CASE WHEN rn=1 THEN observed_at END),
                       MAX(CASE WHEN rn=1 THEN median_ms END)
                FROM (
                    SELECT attempted, successes, timeout_responses, observed_at, median_ms,
                           ROW_NUMBER() OVER (ORDER BY observed_at DESC, run_id DESC) AS rn
                    FROM probe_runs
                    WHERE node_id = ? AND target_id = ? AND method_version = ?
                          AND observed_at >= ? AND observed_at <= ?
                )
            ''', (node_id, TARGET_IDS[target], METHOD_VERSION, timestamp - days * 86400, timestamp)).fetchone()
            # Read the aggregate and displayed groups from one SQLite snapshot.
            recent_rows = conn.execute('''
                SELECT observed_at, attempted, successes, timeout_responses, median_ms
                FROM probe_runs
                WHERE node_id = ? AND target_id = ? AND method_version = ?
                      AND observed_at >= ? AND observed_at <= ?
                ORDER BY observed_at DESC, run_id DESC LIMIT 3
            ''', (node_id, TARGET_IDS[target], METHOD_VERSION, timestamp - days * 86400, timestamp)).fetchall()
            return NodeSummary(days, row[0], row[1], row[2], row[3], row[4], row[5],
                               tuple(RunSummary(*r) for r in recent_rows))
    except (OSError, sqlite3.Error, UnicodeError, ValueError) as exc:
        raise StoreError('读取本地统计失败，未输出数据库或节点详情。') from exc


def clear_history(path: Path) -> int:
    """Logically delete all saved runs, preserving metadata and the pseudonym key.

    Does not create or migrate a database, securely erase old pages, delete backups,
    or prevent another process from writing future data.
    """
    from routemind.store.migrations import APPLICATION_ID, SCHEMA_VERSION

    if not path.is_file():
        raise StoreError('尚无本地样本数据库。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=rw', uri=True,
                                     timeout=5)) as conn:
            conn.execute('BEGIN IMMEDIATE')
            try:
                app_id = conn.execute('PRAGMA application_id').fetchone()[0]
                version = conn.execute('PRAGMA user_version').fetchone()[0]
                if app_id != APPLICATION_ID or version != SCHEMA_VERSION:
                    raise StoreError('数据库不属于 RouteMind 或版本不受支持。')
                cursor = conn.execute('DELETE FROM probe_runs')
                count = cursor.rowcount
                conn.commit()
                return count
            except BaseException:
                conn.rollback()
                raise
    except (OSError, sqlite3.Error, ValueError) as exc:
        raise StoreError('清空本地历史失败，未输出数据库详情。') from exc


@dataclass(frozen=True)
class TargetHistory:
    target_key: str
    runs: int
    attempts: int
    successes: int
    timeout_responses: int
    latest_at: int | None
    latest_median_ms: float | None


def summarize_targets(path: Path, name: str, days: int = 7, *,
                      now: int | None = None) -> tuple[TargetHistory, ...]:
    """Read one node's target-specific histories from a single SQLite snapshot.

    The returned groups are separate; no comparison or cross-target rank is inferred.
    No database is created, migrated, or modified.
    """
    from routemind.store.migrations import APPLICATION_ID, SCHEMA_VERSION

    if not name or isinstance(days, bool) or not isinstance(days, int) or not 1 <= days <= 30:
        raise StoreError('节点名不能为空，统计天数须在 1–30 之间。')
    timestamp = int(time.time()) if now is None else now
    if not isinstance(timestamp, int) or isinstance(timestamp, bool) or timestamp < 0:
        raise StoreError('时间戳无效。')
    if not path.is_file():
        raise StoreError('尚无本地样本数据库。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True,
                                     timeout=5)) as conn:
            conn.execute('BEGIN')
            if (conn.execute('PRAGMA application_id').fetchone()[0] != APPLICATION_ID or
                    conn.execute('PRAGMA user_version').fetchone()[0] != SCHEMA_VERSION):
                raise StoreError('数据库不属于 RouteMind 或版本不受支持。')
            key_row = conn.execute('SELECT value FROM metadata WHERE key = ?', ('node_id_key',)).fetchone()
            if key_row is None or not isinstance(key_row[0], bytes) or len(key_row[0]) != 32:
                raise StoreError('数据库节点标识密钥无效。')
            node_id = hmac.new(key_row[0], name.encode('utf-8'), hashlib.sha256).hexdigest()
            target_ids = tuple(TARGET_IDS.values())
            placeholders = ','.join('?' for _ in target_ids)
            rows = conn.execute(f'''
                SELECT target_id, COUNT(*), COALESCE(SUM(attempted), 0),
                       COALESCE(SUM(successes), 0), COALESCE(SUM(timeout_responses), 0),
                       MAX(CASE WHEN rn=1 THEN observed_at END),
                       MAX(CASE WHEN rn=1 THEN median_ms END)
                FROM (
                    SELECT target_id, attempted, successes, timeout_responses, observed_at, median_ms,
                           ROW_NUMBER() OVER (PARTITION BY target_id
                               ORDER BY observed_at DESC, run_id DESC) AS rn
                    FROM probe_runs
                    WHERE node_id = ? AND target_id IN ({placeholders}) AND method_version = ?
                          AND observed_at >= ? AND observed_at <= ?
                ) GROUP BY target_id
            ''', (node_id, *target_ids, METHOD_VERSION, timestamp - days * 86400, timestamp)).fetchall()
            by_id = {row[0]: row[1:] for row in rows}
            return tuple(TargetHistory(key, *by_id.get(target_id, (0, 0, 0, 0, None, None)))
                         for key, target_id in TARGET_IDS.items())
    except (OSError, sqlite3.Error, UnicodeError, ValueError) as exc:
        raise StoreError('读取本地统计失败，未输出数据库或节点详情。') from exc


@dataclass(frozen=True)
class HistoryPair:
    a: NodeSummary
    b: NodeSummary


def summarize_pair(path: Path, name_a: str, name_b: str, days: int = 7, *,
                   target: str = DEFAULT_TARGET, now: int | None = None) -> HistoryPair:
    """Read two independent histories in one snapshot, never pairing or ranking runs."""
    from routemind.store.migrations import APPLICATION_ID, SCHEMA_VERSION

    if not name_a or not name_b or name_a == name_b:
        raise StoreError('请选择两个不同的节点。')
    if isinstance(days, bool) or not isinstance(days, int) or not 1 <= days <= 30:
        raise StoreError('统计天数须在 1–30 之间。')
    if target not in TARGET_IDS:
        raise StoreError('仅支持内置测试目标。')
    timestamp = int(time.time()) if now is None else now
    if isinstance(timestamp, bool) or not isinstance(timestamp, int) or timestamp < 0:
        raise StoreError('时间戳无效。')
    if not path.is_file():
        raise StoreError('尚无本地样本数据库。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True,
                                     timeout=5)) as conn:
            conn.execute('BEGIN')
            if (conn.execute('PRAGMA application_id').fetchone()[0] != APPLICATION_ID or
                    conn.execute('PRAGMA user_version').fetchone()[0] != SCHEMA_VERSION):
                raise StoreError('数据库不属于 RouteMind 或版本不受支持。')
            key_row = conn.execute('SELECT value FROM metadata WHERE key = ?', ('node_id_key',)).fetchone()
            if key_row is None or not isinstance(key_row[0], bytes) or len(key_row[0]) != 32:
                raise StoreError('数据库节点标识密钥无效。')
            ids = tuple(hmac.new(key_row[0], name.encode('utf-8'), hashlib.sha256).hexdigest()
                        for name in (name_a, name_b))
            rows = conn.execute('''
                SELECT node_id, COUNT(*), COALESCE(SUM(attempted), 0),
                       COALESCE(SUM(successes), 0), COALESCE(SUM(timeout_responses), 0),
                       MAX(CASE WHEN rn = 1 THEN observed_at END),
                       MAX(CASE WHEN rn = 1 THEN median_ms END)
                FROM (
                    SELECT node_id, attempted, successes, timeout_responses, observed_at, median_ms,
                           ROW_NUMBER() OVER (PARTITION BY node_id
                               ORDER BY observed_at DESC, run_id DESC) AS rn
                    FROM probe_runs
                    WHERE node_id IN (?, ?) AND target_id = ? AND method_version = ?
                          AND observed_at >= ? AND observed_at <= ?
                ) GROUP BY node_id
            ''', (*ids, TARGET_IDS[target], METHOD_VERSION, timestamp - days * 86400, timestamp)).fetchall()
            by_id = {row[0]: row[1:] for row in rows}
            summaries = [NodeSummary(days, *by_id.get(node_id, (0, 0, 0, 0, None, None)))
                         for node_id in ids]
            return HistoryPair(summaries[0], summaries[1])
    except (OSError, sqlite3.Error, UnicodeError, ValueError) as exc:
        raise StoreError('读取本地统计失败，未输出数据库或节点详情。') from exc


@dataclass(frozen=True)
class DailyCoverage:
    """A UTC day of saved completed runs, not an availability estimate."""
    day_start: int
    runs: int
    attempts: int
    successes: int
    timeout_responses: int


def summarize_daily(path: Path, name: str, days: int = 7, *,
                    target: str = DEFAULT_TARGET, now: int | None = None) -> tuple[DailyCoverage, ...]:
    """Read saved batches for UTC calendar days, including explicit empty days.

    Today is partial; future rows are excluded. No probes, database creation,
    migration, ranking, or missing-data imputation occurs.
    """
    from routemind.store.migrations import APPLICATION_ID, SCHEMA_VERSION

    if not name or isinstance(days, bool) or not isinstance(days, int) or not 1 <= days <= 30:
        raise StoreError('节点名不能为空，统计天数须在 1–30 之间。')
    if target not in TARGET_IDS:
        raise StoreError('仅支持内置测试目标。')
    timestamp = int(time.time()) if now is None else now
    if isinstance(timestamp, bool) or not isinstance(timestamp, int) or not 0 <= timestamp <= 253402300799:
        raise StoreError('时间戳无效。')
    today = timestamp // 86400 * 86400
    start = today - (days - 1) * 86400
    if start < 0:
        raise StoreError('时间窗口早于支持的范围。')
    if not path.is_file():
        raise StoreError('尚无本地样本数据库。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True, timeout=5)) as conn:
            conn.execute('BEGIN')
            if (conn.execute('PRAGMA application_id').fetchone()[0] != APPLICATION_ID or
                    conn.execute('PRAGMA user_version').fetchone()[0] != SCHEMA_VERSION):
                raise StoreError('数据库不属于 RouteMind 或版本不受支持。')
            key_row = conn.execute('SELECT value FROM metadata WHERE key = ?', ('node_id_key',)).fetchone()
            if key_row is None or not isinstance(key_row[0], bytes) or len(key_row[0]) != 32:
                raise StoreError('数据库节点标识密钥无效。')
            node_id = hmac.new(key_row[0], name.encode('utf-8'), hashlib.sha256).hexdigest()
            rows = conn.execute('''
                SELECT (observed_at / 86400) * 86400 AS day_start, COUNT(*),
                       SUM(attempted), SUM(successes), SUM(timeout_responses)
                FROM probe_runs
                WHERE node_id = ? AND target_id = ? AND method_version = ?
                      AND observed_at >= ? AND observed_at <= ?
                GROUP BY day_start
            ''', (node_id, TARGET_IDS[target], METHOD_VERSION, start, timestamp)).fetchall()
            by_day = {row[0]: row[1:] for row in rows}
            return tuple(DailyCoverage(day, *by_day.get(day, (0, 0, 0, 0)))
                         for day in range(today, start - 1, -86400))
    except (OSError, sqlite3.Error, UnicodeError, ValueError) as exc:
        raise StoreError('读取本地每日记录失败，未输出数据库或节点详情。') from exc
