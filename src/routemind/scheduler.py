"""Phase 1 Tier A Probe Scheduler — Read-Only Delay Baseline & Passive Connection Telemetry.

Capabilities (ADR-002 Tier A & ADR-004):
1. Discovers leaf proxy nodes + `DIRECT` baseline without reading credentials or mutating groups.
2. Executes bounded-concurrency, cooldown-protected, failure-backed-off URLTest probes
   against multiple independent targets (`GET /proxies/{name}/delay`).
3. Freezes node penalization/probing escalation if `DIRECT` baseline fails (local ISP/Wi-Fi issue).
4. Captures passive real-traffic connection telemetry from `/connections` (`chains`, duration,
   downloaded bytes, sliding-window `maxDownloadRate`) with anonymized target group labels
   (never storing raw visited URLs or full domain histories).
"""

from __future__ import annotations

import concurrent.futures
import socket
import threading
import time
from dataclasses import dataclass, field
from datetime import datetime, timezone
from typing import Any

from routemind.identity import LocalSaltManager, NodeIdentity
from routemind.mihomo import MihomoReadOnlyClient
from routemind.store import ObservationStore, ProbeSampleRecord, utc_now_iso

_GROUP_TYPES = {
    "selector",
    "urltest",
    "url-test",
    "fallback",
    "loadbalance",
    "load-balance",
    "relay",
    "smart",
}
_SKIP_TYPES = {"reject", "reject-drop", "pass", "compatible"}


@dataclass(frozen=True, slots=True)
class ProbeTargetSpec:
    """Safe, credential-free probe target specification."""

    target_id: str
    label: str
    url: str
    target_group: str
    scenario: str = "web"
    timeout_ms: int = 5000


DEFAULT_TIER_A_TARGETS: tuple[ProbeTargetSpec, ...] = (
    ProbeTargetSpec(
        target_id="cloudflare_204",
        label="Cloudflare Edge 204",
        url="https://cp.cloudflare.com/generate_204",
        target_group="anycast_cloudflare",
        scenario="web",
        timeout_ms=5000,
    ),
    ProbeTargetSpec(
        target_id="gstatic_204",
        label="Google GStatic 204",
        url="https://www.gstatic.com/generate_204",
        target_group="google_edge",
        scenario="web",
        timeout_ms=5000,
    ),
    ProbeTargetSpec(
        target_id="github_head",
        label="GitHub Reachability",
        url="https://github.com/robots.txt",
        target_group="github_fastly",
        scenario="web",
        timeout_ms=6000,
    ),
)


@dataclass(slots=True)
class ProbeBudgetPolicy:
    """Concurrency, cooldown, backoff, and node-cap guardrails for Tier A probing."""

    max_concurrency: int = 4
    max_nodes_per_cycle: int = 30
    min_node_cooldown_sec: float = 60.0
    max_backoff_sec: float = 900.0
    paused: bool = False


@dataclass(slots=True)
class _NodeRuntimeState:
    last_probed_monotonic: float = -1e9
    consecutive_failures: int = 0

    def next_eligible_monotonic(self, policy: ProbeBudgetPolicy) -> float:
        if self.consecutive_failures <= 0:
            return self.last_probed_monotonic + policy.min_node_cooldown_sec
        backoff = min(
            policy.max_backoff_sec,
            policy.min_node_cooldown_sec * (2 ** min(self.consecutive_failures, 5)),
        )
        return self.last_probed_monotonic + backoff


@dataclass(frozen=True, slots=True)
class CycleSummary:
    """Result summary of a single Tier A probe + passive telemetry cycle."""

    network_context_id: str
    direct_baseline_ok: bool
    direct_rtt_ms: float | None
    local_network_degraded: bool
    probed_nodes: int
    active_samples_written: int
    passive_samples_written: int
    skipped_by_cooldown_or_budget: int
    paused: bool


def detect_local_egress_hint() -> str:
    """Obtain a privacy-safe local interface/address hint without external packets."""
    # UDP connect on a loopback/RFC5737 documentation IP never sends a packet on the wire
    # yet reveals the OS routing table's preferred local source IPv4 address.
    try:
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as sock:
            sock.connect(("192.0.2.1", 80))
            local_ip = str(sock.getsockname()[0])
    except OSError:
        local_ip = "unknown_local_ip"
    return f"{socket.gethostname().lower()}:{local_ip}"


@dataclass(slots=True)
class TierAProbeScheduler:
    """Bounded, read-only Tier A probe scheduler & passive connection sampler."""

    client: MihomoReadOnlyClient
    store: ObservationStore
    salt_mgr: LocalSaltManager
    policy: ProbeBudgetPolicy = field(default_factory=ProbeBudgetPolicy)
    targets: tuple[ProbeTargetSpec, ...] = DEFAULT_TIER_A_TARGETS
    store_local_display_names: bool = False
    _node_states: dict[str, _NodeRuntimeState] = field(default_factory=dict, init=False)
    _seen_conn_watermarks: dict[str, int] = field(default_factory=dict, init=False)
    _lock: threading.Lock = field(default_factory=threading.Lock, init=False)

    def register_targets(self) -> None:
        """Persist configured probe targets + passive telemetry virtual target into SQLite."""
        for spec in self.targets:
            self.store.upsert_target(
                spec.target_id,
                label=spec.label,
                url_template=spec.url,
                target_group=spec.target_group,
                max_payload_bytes=0,
                enabled=True,
            )
        self.store.upsert_target(
            "passive_live_traffic",
            label="Passive Mihomo /connections Telemetry",
            url_template="mihomo://connections/snapshot",
            target_group="passive_real_traffic",
            max_payload_bytes=0,
            enabled=True,
        )

    def run_cycle(
        self,
        *,
        include_passive: bool = True,
        include_active_delay: bool = True,
        egress_hint_override: str | None = None,
    ) -> CycleSummary:
        """Execute one controlled Tier A observation cycle."""
        self.register_targets()

        configs = self.client.get_configs()
        mode = str(configs.get("mode") or "rule")
        tun_cfg = configs.get("tun")
        tun_enabled = bool(tun_cfg.get("enable")) if isinstance(tun_cfg, dict) else False

        egress_hint = egress_hint_override or detect_local_egress_hint()
        ctx_id = self.salt_mgr.identify_network_context(
            egress_hint=egress_hint,
            mihomo_mode=mode,
            tun_enabled=tun_enabled,
        )
        self.store.upsert_network_context(ctx_id, mihomo_mode=mode, tun_enabled=tun_enabled)

        if self.policy.paused:
            return CycleSummary(
                network_context_id=ctx_id,
                direct_baseline_ok=False,
                direct_rtt_ms=None,
                local_network_degraded=False,
                probed_nodes=0,
                active_samples_written=0,
                passive_samples_written=0,
                skipped_by_cooldown_or_budget=0,
                paused=True,
            )

        proxies_map = self.client.get_proxies()
        leaf_nodes, name_to_identity = self._sync_inventory(proxies_map)

        passive_written = 0
        if include_passive:
            conn_snap = self.client.get_connections_snapshot()
            passive_written = self._collect_passive_connections(
                conn_snap, ctx_id=ctx_id, name_to_identity=name_to_identity
            )

        if not include_active_delay or not self.targets:
            return CycleSummary(
                network_context_id=ctx_id,
                direct_baseline_ok=True,
                direct_rtt_ms=None,
                local_network_degraded=False,
                probed_nodes=0,
                active_samples_written=0,
                passive_samples_written=passive_written,
                skipped_by_cooldown_or_budget=len(leaf_nodes),
                paused=False,
            )

        # Step 1: Always check `DIRECT` baseline first (ADR-004 local bottleneck guard)
        primary_target = self.targets[0]
        direct_ident = self.salt_mgr.identify_node("direct", "DIRECT")
        self.store.upsert_node(direct_ident, display_name_local="DIRECT")
        direct_ok, direct_rtt, direct_err = self.client.measure_proxy_delay(
            "DIRECT",
            test_url=primary_target.url,
            timeout_ms=primary_target.timeout_ms,
        )
        active_written = 1
        self.store.insert_sample(
            ProbeSampleRecord(
                network_context_id=ctx_id,
                node_id=direct_ident.exact_id,
                target_id=primary_target.target_id,
                scenario="general",
                probe_kind="delay_urltest",
                success=direct_ok,
                failure_code=direct_err,
                rtt_ms=direct_rtt,
                method_version="tier_a_v1",
            )
        )

        # Step 2: Select eligible candidate leaf nodes respecting cooldown, backoff & budget
        now_mono = time.monotonic()
        eligible: list[tuple[str, NodeIdentity]] = []
        skipped = 0
        for raw_name, ident in leaf_nodes:
            state = self._node_states.setdefault(ident.exact_id, _NodeRuntimeState())
            if now_mono < state.next_eligible_monotonic(self.policy):
                skipped += 1
                continue
            if len(eligible) >= self.policy.max_nodes_per_cycle:
                skipped += 1
                continue
            eligible.append((raw_name, ident))

        # Step 3: Execute bounded-concurrency URLTest probes
        local_degraded = not direct_ok
        probe_tasks: list[tuple[str, NodeIdentity, ProbeTargetSpec]] = [
            (raw_name, ident, spec)
            for raw_name, ident in eligible
            for spec in self.targets
        ]

        results: list[tuple[NodeIdentity, ProbeTargetSpec, bool, float | None, str | None]] = []
        max_workers = max(1, min(self.policy.max_concurrency, len(probe_tasks) or 1))
        with concurrent.futures.ThreadPoolExecutor(max_workers=max_workers) as pool:
            future_map = {
                pool.submit(
                    self.client.measure_proxy_delay,
                    raw_name,
                    test_url=spec.url,
                    timeout_ms=spec.timeout_ms,
                ): (ident, spec)
                for raw_name, ident, spec in probe_tasks
            }
            for fut in concurrent.futures.as_completed(future_map):
                ident, spec = future_map[fut]
                ok, delay_ms, err_code = fut.result()
                results.append((ident, spec, ok, delay_ms, err_code))

        # Step 4: Persist samples & update per-node backoff state (frozen if local network degraded)
        node_any_ok: dict[str, bool] = {}
        observed_ts = utc_now_iso()
        for ident, spec, ok, delay_ms, err_code in results:
            node_any_ok[ident.exact_id] = node_any_ok.get(ident.exact_id, False) or ok
            self.store.insert_sample(
                ProbeSampleRecord(
                    observed_at=observed_ts,
                    network_context_id=ctx_id,
                    node_id=ident.exact_id,
                    target_id=spec.target_id,
                    scenario=spec.scenario,
                    probe_kind="delay_urltest",
                    success=ok,
                    failure_code=err_code,
                    rtt_ms=delay_ms,
                    method_version="tier_a_v1",
                )
            )
            active_written += 1

        finish_mono = time.monotonic()
        with self._lock:
            for _, ident in eligible:
                st = self._node_states.setdefault(ident.exact_id, _NodeRuntimeState())
                st.last_probed_monotonic = finish_mono
                if node_any_ok.get(ident.exact_id, False):
                    st.consecutive_failures = 0
                elif not local_degraded:
                    # Only penalize node backoff when DIRECT baseline succeeded!
                    st.consecutive_failures += 1

        return CycleSummary(
            network_context_id=ctx_id,
            direct_baseline_ok=direct_ok,
            direct_rtt_ms=direct_rtt,
            local_network_degraded=local_degraded,
            probed_nodes=len(eligible),
            active_samples_written=active_written,
            passive_samples_written=passive_written,
            skipped_by_cooldown_or_budget=skipped,
            paused=False,
        )

    def _sync_inventory(
        self, proxies_map: dict[str, Any]
    ) -> tuple[list[tuple[str, NodeIdentity]], dict[str, NodeIdentity]]:
        leaf_nodes: list[tuple[str, NodeIdentity]] = []
        name_to_identity: dict[str, NodeIdentity] = {}

        for raw_name, entry in sorted(proxies_map.items()):
            if not isinstance(entry, dict):
                continue
            raw_type = str(entry.get("type") or "unknown").strip().lower()
            if "all" in entry or raw_type in _GROUP_TYPES or raw_type in _SKIP_TYPES:
                continue
            ident = self.salt_mgr.identify_node(raw_type, raw_name)
            name_to_identity[raw_name] = ident
            if raw_name.upper() == "DIRECT":
                self.store.upsert_node(ident, display_name_local="DIRECT")
                continue

            local_label = raw_name if self.store_local_display_names else None
            self.store.upsert_node(ident, display_name_local=local_label)
            leaf_nodes.append((raw_name, ident))

        return leaf_nodes, name_to_identity

    def _collect_passive_connections(
        self,
        snapshot: dict[str, Any],
        *,
        ctx_id: str,
        name_to_identity: dict[str, NodeIdentity],
    ) -> int:
        """Extract throughput & stability telemetry from active connections without logging URLs."""
        conns = snapshot.get("connections")
        if not isinstance(conns, list):
            return 0

        written = 0
        now_dt = datetime.now(timezone.utc)
        active_ids: set[str] = set()

        for conn in conns:
            if not isinstance(conn, dict):
                continue
            conn_id = str(conn.get("id") or "")
            chains = conn.get("chains")
            if not conn_id or not isinstance(chains, list) or not chains:
                continue
            active_ids.add(conn_id)

            # In Mihomo `chains`, index 0 is the leaf outbound proxy that actually carried traffic.
            leaf_name = str(chains[0])
            ident = name_to_identity.get(leaf_name)
            if ident is None:
                continue

            download_bytes = int(conn.get("download") or 0)
            max_down_rate_bps = int(conn.get("maxDownloadRate") or 0)

            # Deduplicate unchanged snapshots: only record once meaningful traffic has flowed (>32 KiB)
            prev_bytes = self._seen_conn_watermarks.get(conn_id, 0)
            if download_bytes < 32768 or (download_bytes - prev_bytes) < 32768:
                continue
            self._seen_conn_watermarks[conn_id] = download_bytes

            duration_ms = self._parse_duration_ms(conn.get("start"), now_dt)
            if max_down_rate_bps > 0:
                throughput_mbps = round((max_down_rate_bps * 8.0) / 1_000_000.0, 4)
            elif duration_ms and duration_ms > 100:
                throughput_mbps = round(
                    (download_bytes * 8.0) / (duration_ms / 1000.0) / 1_000_000.0, 4
                )
            else:
                throughput_mbps = None

            scenario = self._infer_passive_scenario(download_bytes, duration_ms)
            self.store.insert_sample(
                ProbeSampleRecord(
                    network_context_id=ctx_id,
                    node_id=ident.exact_id,
                    target_id="passive_live_traffic",
                    scenario=scenario,
                    probe_kind="passive_conn",
                    success=True,
                    bytes_received=download_bytes,
                    duration_ms=duration_ms,
                    throughput_mbps=throughput_mbps,
                    method_version="tier_a_passive_v1",
                )
            )
            written += 1

        # Garbage-collect closed connection watermarks
        if len(self._seen_conn_watermarks) > 2048:
            self._seen_conn_watermarks = {
                cid: b for cid, b in self._seen_conn_watermarks.items() if cid in active_ids
            }
        return written

    @staticmethod
    def _parse_duration_ms(raw_start: Any, now_dt: datetime) -> float | None:
        if not isinstance(raw_start, str) or not raw_start:
            return None
        try:
            # Mihomo emits RFC3339 timestamps (sometimes with nanosecond fractional digits)
            normalized = raw_start.replace("Z", "+00:00")
            if "." in normalized:
                head, tail = normalized.split(".", 1)
                tz_idx = max(tail.find("+"), tail.find("-"))
                if tz_idx != -1:
                    frac, tz_part = tail[:tz_idx], tail[tz_idx:]
                    normalized = f"{head}.{frac[:6]}{tz_part}"
            started = datetime.fromisoformat(normalized)
            delta_ms = (now_dt - started).total_seconds() * 1000.0
            return round(max(1.0, delta_ms), 2)
        except ValueError:
            return None

    @staticmethod
    def _infer_passive_scenario(download_bytes: int, duration_ms: float | None) -> str:
        if download_bytes >= 10 * 1024 * 1024:
            return "download"
        if download_bytes >= 1 * 1024 * 1024 and (duration_ms or 0) >= 5000:
            return "video"
        return "web"
