"""Explicitly saved, pseudonymous paired experiments in a separate local database."""
import hashlib
import hmac
import json
import os
import re
import secrets
import sqlite3
import time
from contextlib import closing
from dataclasses import dataclass
from pathlib import Path

from routemind.policy.manual_advice import evaluate
from routemind.policy.shadow import ShadowResult
from routemind.probe.compare import Comparison, ComparisonAttempt, ComparisonRound
from routemind.probe.repeat import RepeatResult
from routemind.probe.targets import TARGETS
from routemind.store.local import StoreError

APPLICATION_ID = 0x524D5348  # RMSH, intentionally not the single-node database.
SCHEMA_VERSION = 1
METHOD_VERSION = 1
RETENTION_SECONDS = 30 * 86400


def default_shadow_path() -> Path:
    if os.name != 'nt' or not os.environ.get('LOCALAPPDATA'):
        raise StoreError('无法确定 Windows 本地应用数据目录。')
    return Path(os.environ['LOCALAPPDATA']) / 'RouteMind' / 'shadow-evidence.sqlite3'


def _identity(conn: sqlite3.Connection, *, initialize: bool) -> bytes:
    app_id = conn.execute('PRAGMA application_id').fetchone()[0]
    version = conn.execute('PRAGMA user_version').fetchone()[0]
    if app_id == version == 0 and initialize:
        if conn.execute("SELECT 1 FROM sqlite_master WHERE name NOT LIKE 'sqlite_%' LIMIT 1").fetchone():
            raise StoreError('拒绝初始化已有数据的文件。')
        conn.execute('CREATE TABLE metadata (key TEXT PRIMARY KEY, value BLOB NOT NULL)')
        conn.execute('''CREATE TABLE batches (
            batch_id INTEGER PRIMARY KEY, run_id TEXT NOT NULL UNIQUE, observed_at INTEGER NOT NULL,
            group_id TEXT NOT NULL, current_id TEXT NOT NULL, alternate_id TEXT NOT NULL,
            target TEXT NOT NULL, method INTEGER NOT NULL, rounds TEXT NOT NULL
        )''')
        conn.execute('CREATE INDEX batches_group_time ON batches(group_id, observed_at)')
        conn.execute('INSERT INTO metadata VALUES (?, ?)', ('key', secrets.token_bytes(32)))
        conn.execute(f'PRAGMA application_id = {APPLICATION_ID}')
        conn.execute(f'PRAGMA user_version = {SCHEMA_VERSION}')
    elif app_id != APPLICATION_ID or version != SCHEMA_VERSION:
        raise StoreError('影子实验库不属于 RouteMind 或版本不受支持。')
    key = conn.execute('SELECT value FROM metadata WHERE key = ?', ('key',)).fetchone()
    if key is None or not isinstance(key[0], bytes) or len(key[0]) != 32:
        raise StoreError('影子实验库标识密钥无效。')
    return key[0]


def _id(key: bytes, domain: str, name: str) -> str:
    return hmac.new(key, (domain + '\x00' + name).encode('utf-8'), hashlib.sha256).hexdigest()


def _encode(comparison: Comparison) -> str:
    if (comparison.a.target != comparison.b.target or comparison.a.target not in TARGETS.values()
            or comparison.a.timeout_ms != 5000 or comparison.b.timeout_ms != 5000
            or len(comparison.rounds) != 4
            or [item.first for item in comparison.rounds] != ['A', 'B', 'A', 'B']):
        raise StoreError('实验条件或轮次无效，不保存。')
    rows = []
    for row in comparison.rounds:
        values = []
        for item in (row.a, row.b):
            delay, status = item.delay_ms, item.timeout_status
            if (isinstance(delay, int) and not isinstance(delay, bool) and 0 <= delay <= 2**31 - 1
                    and status is None):
                values.append([delay, None])
            elif delay is None and isinstance(status, int) and not isinstance(status, bool) and status in (408, 504):
                values.append([None, status])
            else:
                raise StoreError('实验数据无效，不保存。')
        rows.append([row.first, *values])
    decoded = _decode(json.dumps(rows), comparison.a.target)
    if (decoded.a.delays_ms != comparison.a.delays_ms or decoded.a.failures != comparison.a.failures
            or decoded.b.delays_ms != comparison.b.delays_ms or decoded.b.failures != comparison.b.failures):
        raise StoreError('逐轮实验数据与汇总不一致，不保存。')
    return json.dumps(rows, separators=(',', ':'))


def _decode(raw: str, target: str) -> Comparison:
    """Validate even local data before it reaches the policy."""
    try:
        if not isinstance(raw, str) or len(raw) > 4096:
            raise ValueError
        data = json.loads(raw)
        if not isinstance(data, list) or len(data) != 4 or target not in TARGETS.values():
            raise ValueError
        rounds = []
        delays: list[list[int]] = [[], []]
        failures = [0, 0]
        for index, row in enumerate(data):
            if (not isinstance(row, list) or len(row) != 3
                    or row[0] != ('A' if index % 2 == 0 else 'B')):
                raise ValueError
            attempts = []
            for i, item in enumerate(row[1:]):
                if not isinstance(item, list) or len(item) != 2:
                    raise ValueError
                delay, status = item
                if (isinstance(delay, int) and not isinstance(delay, bool) and 0 <= delay <= 2**31 - 1
                        and status is None):
                    delays[i].append(delay)
                elif delay is None and isinstance(status, int) and not isinstance(status, bool) and status in (408, 504):
                    failures[i] += 1
                else:
                    raise ValueError
                attempts.append(ComparisonAttempt(delay, status))
            rounds.append(ComparisonRound(row[0], attempts[0], attempts[1]))
        return Comparison(RepeatResult(tuple(delays[0]), failures[0], target),
                          RepeatResult(tuple(delays[1]), failures[1], target), tuple(rounds))
    except (TypeError, ValueError, IndexError) as exc:
        raise StoreError('影子实验记录无效，已停止读取。') from exc


def save_shadow(path: Path, group: str, result: ShadowResult, *, now: int | None = None) -> None:
    if not group or not result.current or not result.alternate or result.current == result.alternate:
        raise StoreError('实验对象无效，不保存。')
    if not isinstance(result.run_id, str) or re.fullmatch(r'[0-9a-f]{32}', result.run_id) is None:
        raise StoreError('实验标识无效，不保存。')
    encoded = _encode(result.comparison)
    target = next(key for key, value in TARGETS.items() if value == result.comparison.a.target)
    timestamp = int(time.time()) if now is None else now
    completed = result.completed_at
    if (isinstance(timestamp, bool) or not isinstance(timestamp, int) or timestamp < 0
            or isinstance(completed, bool) or not isinstance(completed, int)
            or not 0 <= completed <= timestamp or completed < timestamp - RETENTION_SECONDS):
        raise StoreError('实验时间无效或已过保留期，不保存。')
    try:
        path.parent.mkdir(parents=True, exist_ok=True)
        with closing(sqlite3.connect(path, timeout=5)) as conn:
            conn.execute('BEGIN IMMEDIATE')
            try:
                key = _identity(conn, initialize=True)
                conn.execute('''INSERT INTO batches (run_id, observed_at, group_id, current_id, alternate_id, target,
                                method, rounds) VALUES (?, ?, ?, ?, ?, ?, ?, ?)''',
                             (result.run_id, completed, _id(key, 'group', group), _id(key, 'node', result.current),
                              _id(key, 'node', result.alternate), target, METHOD_VERSION, encoded))
                conn.execute('DELETE FROM batches WHERE observed_at < ?', (timestamp - RETENTION_SECONDS,))
                conn.commit()
            except BaseException:
                conn.rollback()
                raise
    except (OSError, sqlite3.Error, UnicodeError, OverflowError) as exc:
        raise StoreError('影子实验保存失败，未输出名称或数据库详情。') from exc


@dataclass(frozen=True)
class SavedBatch:
    observed_at: int
    current_id: str
    alternate_id: str
    target: str
    candidate: str | None


def read_shadow(path: Path, group: str, *, now: int | None = None, days: int = 7) -> tuple[SavedBatch, ...]:
    if not group or isinstance(days, bool) or not isinstance(days, int) or not 1 <= days <= 30:
        raise StoreError('代理组或统计天数无效。')
    timestamp = int(time.time()) if now is None else now
    if isinstance(timestamp, bool) or not isinstance(timestamp, int) or timestamp < 0:
        raise StoreError('时间戳无效。')
    if not path.is_file():
        raise StoreError('尚无已保存的影子实验记录。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True, timeout=5)) as conn:
            conn.execute('BEGIN')
            key = _identity(conn, initialize=False)
            rows = conn.execute('''SELECT observed_at, current_id, alternate_id, target, rounds FROM batches
                    WHERE group_id = ? AND method = ? AND observed_at BETWEEN ? AND ?
                    ORDER BY observed_at DESC, batch_id DESC LIMIT 1000''',
                                (_id(key, 'group', group), METHOD_VERSION, timestamp - days * 86400,
                                 timestamp)).fetchall()
            return tuple(_saved_batch(row) for row in rows)
    except (OSError, sqlite3.Error, UnicodeError, OverflowError) as exc:
        raise StoreError('影子实验读取失败，未输出名称或数据库详情。') from exc


def _saved_batch(row: tuple) -> SavedBatch:
    observed, current, alternate, target, encoded = row
    if (not isinstance(observed, int) or observed < 0 or observed > 253402300799
            or not isinstance(current, str) or re.fullmatch(r'[0-9a-f]{64}', current) is None
            or not isinstance(alternate, str) or re.fullmatch(r'[0-9a-f]{64}', alternate) is None
            or not isinstance(target, str) or target not in TARGETS or not isinstance(encoded, str)):
        raise StoreError('影子实验记录无效，已停止读取。')
    advice = evaluate(_decode(encoded, TARGETS[target]))
    return SavedBatch(observed, current, alternate, target, advice.candidate)


def read_pair(path: Path, group: str, current: str, alternate: str, target: str, *,
              now: int | None = None) -> tuple[SavedBatch, ...]:
    """Read one exact ordered pair, target and method, within 24 hours, from a single snapshot."""
    if not group or not current or not alternate or current == alternate or target not in TARGETS:
        raise StoreError('影子实验对象或目标无效。')
    timestamp = int(time.time()) if now is None else now
    if isinstance(timestamp, bool) or not isinstance(timestamp, int) or timestamp < 0:
        raise StoreError('时间戳无效。')
    if not path.is_file():
        raise StoreError('尚无已保存的影子实验记录。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=ro', uri=True, timeout=5)) as conn:
            conn.execute('BEGIN')
            key = _identity(conn, initialize=False)
            rows = conn.execute('''SELECT observed_at, current_id, alternate_id, target, rounds FROM batches
                WHERE group_id = ? AND current_id = ? AND alternate_id = ? AND target = ? AND method = ?
                      AND observed_at >= ? ORDER BY observed_at DESC, batch_id DESC LIMIT 1001''',
                (_id(key, 'group', group), _id(key, 'node', current), _id(key, 'node', alternate),
                 target, METHOD_VERSION, timestamp - 86400)).fetchall()
            if len(rows) > 1000:
                raise StoreError('实验记录过多，无法完整核对；不生成线索。')
            batches = tuple(_saved_batch(row) for row in rows)
            if any(batch.observed_at > timestamp for batch in batches):
                raise StoreError('记录时间位于未来，请检查系统时间；不生成线索。')
            return batches
    except (OSError, sqlite3.Error, UnicodeError, OverflowError) as exc:
        raise StoreError('影子实验读取失败，未输出名称或数据库详情。') from exc


def clear_shadow(path: Path) -> int:
    if not path.is_file():
        raise StoreError('尚无已保存的影子实验记录。')
    try:
        with closing(sqlite3.connect(path.resolve().as_uri() + '?mode=rw', uri=True, timeout=5)) as conn:
            conn.execute('BEGIN IMMEDIATE')
            try:
                _identity(conn, initialize=False)
                count = conn.execute('DELETE FROM batches').rowcount
                conn.commit()
                return count
            except BaseException:
                conn.rollback()
                raise
    except (OSError, sqlite3.Error, ValueError) as exc:
        raise StoreError('清空影子实验失败，未输出数据库详情。') from exc
