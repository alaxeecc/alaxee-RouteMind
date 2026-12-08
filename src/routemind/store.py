"""SQLite Observation Store with WAL mode, schema migrations, and privacy boundaries (ADR-005).

Guarantees:
- Enforces `PRAGMA journal_mode = WAL`, `PRAGMA foreign_keys = ON`, and `busy_timeout`.
- Never stores node credentials, server addresses, or raw visited URLs.
- Keeps `loss_ratio` strictly nullable so unmeasured packet loss is never faked as `0.0`.
"""

from __future__ import annotations

import sqlite3
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path

from routemind.identity import NodeIdentity

SCHEMA_VERSION = 1

_DDL_V1 = """
CREATE TABLE IF NOT EXISTS schema_migrations (
    version INTEGER PRIMARY KEY,
    applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS network_contexts (
    network_context_id TEXT PRIMARY KEY,
    mihomo_mode TEXT NOT NULL,
    tun_enabled INTEGER NOT NULL CHECK (tun_enabled IN (0, 1)),
    first_seen_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS nodes (
    node_id TEXT PRIMARY KEY,
    lineage_id TEXT NOT NULL,
    display_name_local TEXT,
    proxy_type TEXT NOT NULL,
    provider_tag TEXT,
    first_seen_at TEXT NOT NULL,
    last_seen_at TEXT NOT NULL,
    is_enabled INTEGER NOT NULL DEFAULT 1 CHECK (is_enabled IN (0, 1))
);

CREATE INDEX IF NOT EXISTS idx_nodes_lineage ON nodes(lineage_id);

CREATE TABLE IF NOT EXISTS probe_targets (
    target_id TEXT PRIMARY KEY,
    label TEXT NOT NULL,
    url_template TEXT NOT NULL,
    target_group TEXT NOT NULL,
    max_payload_bytes INTEGER NOT NULL DEFAULT 0,
    enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1))
);

CREATE TABLE IF NOT EXISTS probe_samples (
    sample_id INTEGER PRIMARY KEY AUTOINCREMENT,
    observed_at TEXT NOT NULL,
    network_context_id TEXT NOT NULL REFERENCES network_contexts(network_context_id),
    node_id TEXT NOT NULL REFERENCES nodes(node_id),
    target_id TEXT NOT NULL REFERENCES probe_targets(target_id),
    scenario TEXT NOT NULL,
    probe_kind TEXT NOT NULL,
    success INTEGER NOT NULL CHECK (success IN (0, 1)),
    failure_code TEXT,
    connect_ms REAL,
    tls_ms REAL,
    ttfb_ms REAL,
    rtt_ms REAL,
    jitter_ms REAL,
    loss_ratio REAL CHECK (loss_ratio IS NULL OR (loss_ratio >= 0.0 AND loss_ratio <= 1.0)),
    bytes_received INTEGER,
    duration_ms REAL,
    throughput_mbps REAL,
    method_version TEXT NOT NULL
);

CREATE INDEX IF NOT EXISTS idx_samples_node_time
    ON probe_samples(node_id, observed_at DESC);
CREATE INDEX IF NOT EXISTS idx_samples_ctx_scenario_time
    ON probe_samples(network_context_id, scenario, observed_at DESC);

CREATE TABLE IF NOT EXISTS route_decisions (
    decision_id INTEGER PRIMARY KEY AUTOINCREMENT,
    decided_at TEXT NOT NULL,
    network_context_id TEXT NOT NULL REFERENCES network_contexts(network_context_id),
    scenario TEXT NOT NULL,
    current_node_id TEXT,
    recommended_node_id TEXT,
    smart_core_node_id TEXT,
    reason_json TEXT NOT NULL,
    confidence REAL NOT NULL CHECK (confidence >= 0.0 AND confidence <= 1.0),
    policy_version TEXT NOT NULL,
    executed INTEGER NOT NULL DEFAULT 0 CHECK (executed IN (0, 1)),
    execution_result TEXT,
    rollback_state TEXT
);

CREATE TABLE IF NOT EXISTS model_runs (
    model_version TEXT PRIMARY KEY,
    trained_at TEXT NOT NULL,
    train_window_start TEXT NOT NULL,
    train_window_end TEXT NOT NULL,
    feature_schema_version TEXT NOT NULL,
    artifact_sha256 TEXT,
    metrics_json TEXT NOT NULL,
    status TEXT NOT NULL
);
"""


def utc_now_iso() -> str:
    """Return current UTC timestamp in ISO-8601 format."""
    return datetime.now(timezone.utc).isoformat(timespec="milliseconds")


@dataclass(frozen=True, slots=True)
class ProbeSampleRecord:
    """Validated observation sample ready for SQLite persistence."""

    network_context_id: str
    node_id: str
    target_id: str
    scenario: str
    probe_kind: str
    success: bool
    method_version: str = "v1"
    observed_at: str | None = None
    failure_code: str | None = None
    connect_ms: float | None = None
    tls_ms: float | None = None
    ttfb_ms: float | None = None
    rtt_ms: float | None = None
    jitter_ms: float | None = None
    loss_ratio: float | None = None
    bytes_received: int | None = None
    duration_ms: float | None = None
    throughput_mbps: float | None = None


class ObservationStore:
    """Local SQLite store for anonymized network measurements and shadow decisions."""

    def __init__(self, db_path: Path | str) -> None:
        self._db_path = Path(db_path) if db_path != ":memory:" else None
        if self._db_path is not None:
            self._db_path.parent.mkdir(parents=True, exist_ok=True)
        target = ":memory:" if self._db_path is None else str(self._db_path)
        self._conn = sqlite3.connect(target, timeout=10.0)
        self._conn.row_factory = sqlite3.Row
        self._configure_pragmas()
        self._migrate()

    def _configure_pragmas(self) -> None:
        self._conn.execute("PRAGMA foreign_keys = ON;")
        self._conn.execute("PRAGMA busy_timeout = 5000;")
        if self._db_path is not None:
            self._conn.execute("PRAGMA journal_mode = WAL;")
            self._conn.execute("PRAGMA synchronous = NORMAL;")

    def _migrate(self) -> None:
        with self._conn:
            self._conn.executescript(_DDL_V1)
            row = self._conn.execute(
                "SELECT MAX(version) AS v FROM schema_migrations;"
            ).fetchone()
            current = int(row["v"]) if row and row["v"] is not None else 0
            if current < SCHEMA_VERSION:
                self._conn.execute(
                    "INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?);",
                    (SCHEMA_VERSION, utc_now_iso()),
                )

    def journal_mode(self) -> str:
        row = self._conn.execute("PRAGMA journal_mode;").fetchone()
        return str(row[0]).lower() if row else ""

    def upsert_network_context(
        self,
        network_context_id: str,
        *,
        mihomo_mode: str,
        tun_enabled: bool,
        seen_at: str | None = None,
    ) -> None:
        ts = seen_at or utc_now_iso()
        with self._conn:
            self._conn.execute(
                """
                INSERT INTO network_contexts (
                    network_context_id, mihomo_mode, tun_enabled, first_seen_at, last_seen_at
                ) VALUES (?, ?, ?, ?, ?)
                ON CONFLICT(network_context_id) DO UPDATE SET
                    mihomo_mode = excluded.mihomo_mode,
                    tun_enabled = excluded.tun_enabled,
                    last_seen_at = excluded.last_seen_at;
                """,
                (network_context_id, mihomo_mode, int(tun_enabled), ts, ts),
            )

    def upsert_node(
        self,
        identity: NodeIdentity,
        *,
        display_name_local: str | None = None,
        provider_tag: str | None = None,
        is_enabled: bool = True,
        seen_at: str | None = None,
    ) -> None:
        ts = seen_at or utc_now_iso()
        with self._conn:
            self._conn.execute(
                """
                INSERT INTO nodes (
                    node_id, lineage_id, display_name_local, proxy_type,
                    provider_tag, first_seen_at, last_seen_at, is_enabled
                ) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
                ON CONFLICT(node_id) DO UPDATE SET
                    lineage_id = excluded.lineage_id,
                    display_name_local = COALESCE(excluded.display_name_local, nodes.display_name_local),
                    proxy_type = excluded.proxy_type,
                    provider_tag = COALESCE(excluded.provider_tag, nodes.provider_tag),
                    last_seen_at = excluded.last_seen_at,
                    is_enabled = excluded.is_enabled;
                """,
                (
                    identity.exact_id,
                    identity.lineage_id,
                    display_name_local,
                    identity.proxy_type,
                    provider_tag,
                    ts,
                    ts,
                    int(is_enabled),
                ),
            )

    def upsert_target(
        self,
        target_id: str,
        *,
        label: str,
        url_template: str,
        target_group: str,
        max_payload_bytes: int = 0,
        enabled: bool = True,
    ) -> None:
        if "@" in url_template:
            raise ValueError("Target URL template must not embed user credentials.")
        with self._conn:
            self._conn.execute(
                """
                INSERT INTO probe_targets (
                    target_id, label, url_template, target_group, max_payload_bytes, enabled
                ) VALUES (?, ?, ?, ?, ?, ?)
                ON CONFLICT(target_id) DO UPDATE SET
                    label = excluded.label,
                    url_template = excluded.url_template,
                    target_group = excluded.target_group,
                    max_payload_bytes = excluded.max_payload_bytes,
                    enabled = excluded.enabled;
                """,
                (target_id, label, url_template, target_group, max_payload_bytes, int(enabled)),
            )

    def insert_sample(self, sample: ProbeSampleRecord) -> int:
        ts = sample.observed_at or utc_now_iso()
        with self._conn:
            cur = self._conn.execute(
                """
                INSERT INTO probe_samples (
                    observed_at, network_context_id, node_id, target_id,
                    scenario, probe_kind, success, failure_code,
                    connect_ms, tls_ms, ttfb_ms, rtt_ms, jitter_ms, loss_ratio,
                    bytes_received, duration_ms, throughput_mbps, method_version
                ) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);
                """,
                (
                    ts,
                    sample.network_context_id,
                    sample.node_id,
                    sample.target_id,
                    sample.scenario,
                    sample.probe_kind,
                    int(sample.success),
                    sample.failure_code,
                    sample.connect_ms,
                    sample.tls_ms,
                    sample.ttfb_ms,
                    sample.rtt_ms,
                    sample.jitter_ms,
                    sample.loss_ratio,
                    sample.bytes_received,
                    sample.duration_ms,
                    sample.throughput_mbps,
                    sample.method_version,
                ),
            )
            return int(cur.lastrowid or 0)

    def purge_older_than(self, cutoff_iso: str) -> int:
        """Delete samples older than `cutoff_iso` to enforce data retention bounds."""
        with self._conn:
            cur = self._conn.execute(
                "DELETE FROM probe_samples WHERE observed_at < ?;",
                (cutoff_iso,),
            )
            return int(cur.rowcount)

    def summarize_recent_samples(self, limit_nodes: int = 20) -> list[dict[str, object]]:
        """Aggregate sample counts, success rate, and median/max RTT or throughput per node."""
        rows = self._conn.execute(
            """
            SELECT
                n.node_id,
                n.lineage_id,
                n.proxy_type,
                COUNT(s.sample_id) AS total_samples,
                SUM(s.success) AS ok_samples,
                ROUND(AVG(CASE WHEN s.success = 1 THEN s.rtt_ms END), 2) AS avg_rtt_ms,
                ROUND(MIN(CASE WHEN s.success = 1 THEN s.rtt_ms END), 2) AS min_rtt_ms,
                ROUND(MAX(s.throughput_mbps), 3) AS max_observed_mbps,
                MAX(s.observed_at) AS last_observed_at
            FROM nodes n
            JOIN probe_samples s ON s.node_id = n.node_id
            GROUP BY n.node_id
            ORDER BY ok_samples DESC, avg_rtt_ms ASC
            LIMIT ?;
            """,
            (limit_nodes,),
        ).fetchall()
        return [dict(r) for r in rows]

    def count_samples(self) -> int:
        row = self._conn.execute("SELECT COUNT(*) FROM probe_samples;").fetchone()
        return int(row[0]) if row else 0

    def close(self) -> None:
        self._conn.close()
