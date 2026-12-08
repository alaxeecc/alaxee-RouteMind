"""Phase 0 Read-Only Environment Diagnosis for Clash Party / Mihomo Smart Core.

Acceptance guarantees (from `docs/ROADMAP.md` Phase 0):
- Strictly read-only: performs ONLY `GET` API queries and optional local file metadata checks (`os.stat`).
- Never modifies Mihomo / Clash Party configs, never switches proxy groups, never flushes caches.
- Automatically anonymizes proxy names, node credentials, secrets, and local OS usernames.
"""

from __future__ import annotations

import os
import platform
import sys
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from routemind.identity import LocalSaltManager, redact_sensitive_path
from routemind.mihomo import (
    ControllerEndpoint,
    MihomoReadOnlyClient,
    MihomoTransportError,
    discover_clash_party_ipc_candidates,
)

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
_BUILTIN_OUTBOUNDS = {"direct", "reject", "reject-drop", "pass", "compatible"}


@dataclass(frozen=True, slots=True)
class ClashPartyWorkdirInspection:
    """Metadata-only inspection of Clash Party local data directory (never reads secrets)."""

    found: bool
    redacted_path: str
    has_smart_override_script: bool
    has_lightgbm_model_bin: bool
    lightgbm_model_size_bytes: int | None
    has_smart_collector_csv: bool
    smart_collector_csv_size_bytes: int | None


def inspect_clash_party_workdir(custom_dir: Path | None = None) -> ClashPartyWorkdirInspection:
    """Check file existence & sizes in Clash Party userData without reading YAML/CSV contents."""
    candidates: list[Path] = []
    if custom_dir is not None:
        candidates.append(custom_dir)
    elif sys.platform == "win32":
        appdata = os.environ.get("APPDATA")
        if appdata:
            candidates.extend(
                [
                    Path(appdata) / "mihomo-party",
                    Path(appdata) / "clash-party",
                ]
            )
    elif sys.platform == "darwin":
        home = Path.home()
        candidates.append(home / "Library" / "Application Support" / "mihomo-party")
    else:
        config_home = Path(os.environ.get("XDG_CONFIG_HOME", Path.home() / ".config"))
        candidates.append(config_home / "mihomo-party")

    target_dir = next((p for p in candidates if p.is_dir()), None)
    if target_dir is None:
        return ClashPartyWorkdirInspection(
            found=False,
            redacted_path="",
            has_smart_override_script=False,
            has_lightgbm_model_bin=False,
            lightgbm_model_size_bytes=None,
            has_smart_collector_csv=False,
            smart_collector_csv_size_bytes=None,
        )

    override_js = target_dir / "override" / "smart-core-override.js"
    work_dir = target_dir / "work"

    model_candidates = [work_dir / "Model.bin", target_dir / "Model.bin"]
    if work_dir.is_dir():
        for sub in work_dir.iterdir():
            if sub.is_dir():
                model_candidates.append(sub / "Model.bin")

    csv_candidates = [
        work_dir / "smart_weight_data.csv",
        target_dir / "smart_weight_data.csv",
    ]
    if work_dir.is_dir():
        for sub in work_dir.iterdir():
            if sub.is_dir():
                csv_candidates.append(sub / "smart_weight_data.csv")

    model_file = next((m for m in model_candidates if m.is_file()), None)
    csv_file = next((c for c in csv_candidates if c.is_file()), None)

    return ClashPartyWorkdirInspection(
        found=True,
        redacted_path=redact_sensitive_path(str(target_dir)),
        has_smart_override_script=override_js.is_file(),
        has_lightgbm_model_bin=model_file is not None,
        lightgbm_model_size_bytes=model_file.stat().st_size if model_file else None,
        has_smart_collector_csv=csv_file is not None,
        smart_collector_csv_size_bytes=csv_file.stat().st_size if csv_file else None,
    )


def summarize_mihomo_inventory(
    proxies_map: dict[str, Any],
    rules_list: list[dict[str, Any]],
    connections_snapshot: dict[str, Any],
    salt_mgr: LocalSaltManager,
) -> dict[str, Any]:
    """Summarize proxy nodes, groups, Smart Core usage, and active traffic without leaking names."""
    protocol_counts: dict[str, int] = {}
    group_type_counts: dict[str, int] = {}
    smart_group_names: list[str] = []
    smart_group_summaries: list[dict[str, Any]] = []
    unique_exact_ids: set[str] = set()
    unique_lineage_ids: set[str] = set()
    has_probe_bypass_group = False

    for name, entry in proxies_map.items():
        if not isinstance(entry, dict):
            continue
        raw_type = str(entry.get("type") or "unknown")
        norm_type = raw_type.strip().lower()

        if name == "__routemind_probe":
            has_probe_bypass_group = True

        if "all" in entry or norm_type in _GROUP_TYPES:
            group_type_counts[norm_type] = group_type_counts.get(norm_type, 0) + 1
            if norm_type == "smart":
                smart_group_names.append(name)
                members = entry.get("all")
                now_sel = str(entry.get("now") or "")
                now_anon = (
                    salt_mgr.identify_node("unknown", now_sel).exact_id
                    if now_sel
                    else None
                )
                smart_group_summaries.append(
                    {
                        "group_anon_id": salt_mgr.hmac_id("grp", name, length=12),
                        "has_smart_override_suffix": "(Smart Group)" in name,
                        "member_count": len(members) if isinstance(members, list) else 0,
                        "current_selected_anon_id": now_anon,
                    }
                )
        elif norm_type not in _BUILTIN_OUTBOUNDS:
            protocol_counts[norm_type] = protocol_counts.get(norm_type, 0) + 1
            ident = salt_mgr.identify_node(norm_type, name)
            unique_exact_ids.add(ident.exact_id)
            unique_lineage_ids.add(ident.lineage_id)

    smart_name_set = set(smart_group_names)
    rules_targeting_smart = sum(
        1
        for r in rules_list
        if isinstance(r, dict) and str(r.get("proxy") or "") in smart_name_set
    )

    active_conns = connections_snapshot.get("connections")
    conn_list = active_conns if isinstance(active_conns, list) else []
    conns_via_smart = 0
    conns_with_rate_telemetry = 0
    for conn in conn_list:
        if not isinstance(conn, dict):
            continue
        chains = conn.get("chains")
        if isinstance(chains, list) and any(c in smart_name_set for c in chains):
            conns_via_smart += 1
        if "maxDownloadRate" in conn or "maxUploadRate" in conn:
            conns_with_rate_telemetry += 1

    return {
        "leaf_node_count": len(unique_exact_ids),
        "distinct_lineage_count": len(unique_lineage_ids),
        "protocol_distribution": dict(sorted(protocol_counts.items())),
        "group_type_distribution": dict(sorted(group_type_counts.items())),
        "smart_groups": {
            "count": len(smart_group_names),
            "groups": smart_group_summaries,
            "rules_pointing_to_smart_groups": rules_targeting_smart,
            "active_connections_routed_via_smart": conns_via_smart,
        },
        "active_connections": {
            "total": len(conn_list),
            "exposes_sliding_window_max_rate": conns_with_rate_telemetry > 0,
        },
        "tier_b_probe_bypass_group_present": has_probe_bypass_group,
        "_internal_smart_group_names": smart_group_names,
    }


def resolve_controller_client(
    explicit_url: str | None = None,
    explicit_pipe: str | None = None,
    secret: str = "",
    timeout_sec: float = 5.0,
) -> MihomoReadOnlyClient:
    """Resolve and verify a reachable local Mihomo Controller endpoint."""
    candidates: list[ControllerEndpoint] = []
    if explicit_pipe:
        kind = "named_pipe" if explicit_pipe.startswith("\\\\") else "unix_socket"
        candidates.append(ControllerEndpoint(kind=kind, target=explicit_pipe, secret=secret))
    elif explicit_url:
        candidates.append(
            ControllerEndpoint(kind="http_loopback", target=explicit_url, secret=secret)
        )
    else:
        candidates.extend(discover_clash_party_ipc_candidates())
        candidates.append(
            ControllerEndpoint(
                kind="http_loopback", target="http://127.0.0.1:9090", secret=secret
            )
        )

    errors: list[str] = []
    for candidate in candidates:
        client = MihomoReadOnlyClient(candidate, timeout_sec=timeout_sec)
        try:
            client.get_version()
            return client
        except Exception as exc:
            redacted = redact_sensitive_path(candidate.target)
            errors.append(f"{candidate.kind}({redacted}): {exc}")

    joined = "; ".join(errors) if errors else "no local endpoints discovered"
    raise MihomoTransportError(
        f"Could not connect to any local Clash Party / Mihomo Controller ({joined})."
    )


def run_phase0_diagnosis(
    *,
    explicit_url: str | None = None,
    explicit_pipe: str | None = None,
    secret: str = "",
    clash_party_dir: Path | None = None,
) -> dict[str, Any]:
    """Execute a complete Phase 0 read-only diagnosis and return a sanitized report dict."""
    salt_mgr = LocalSaltManager.ephemeral()
    workdir_info = inspect_clash_party_workdir(clash_party_dir)

    report: dict[str, Any] = {
        "schema": "alaxee.routemind.phase0_diagnosis.v1",
        "generated_at_utc": datetime.now(timezone.utc).isoformat(timespec="seconds"),
        "mode": "read_only_strict",
        "mutations_performed": False,
        "host_environment": {
            "os": platform.system(),
            "os_release": platform.release(),
            "python_version": platform.python_version(),
        },
        "clash_party_workdir": {
            "found": workdir_info.found,
            "path_redacted": workdir_info.redacted_path,
            "smart_override_script_present": workdir_info.has_smart_override_script,
            "lightgbm_model_bin_present": workdir_info.has_lightgbm_model_bin,
            "lightgbm_model_size_bytes": workdir_info.lightgbm_model_size_bytes,
            "smart_collector_csv_present": workdir_info.has_smart_collector_csv,
            "smart_collector_csv_size_bytes": workdir_info.smart_collector_csv_size_bytes,
        },
    }

    try:
        client = resolve_controller_client(
            explicit_url=explicit_url,
            explicit_pipe=explicit_pipe,
            secret=secret,
        )
    except Exception as exc:
        report["controller"] = {
            "reachable": False,
            "error": str(exc),
        }
        report["recommended_next_step"] = (
            "Ensure Clash Party / Mihomo is running on this machine, or specify "
            "--pipe / --controller-url if using a custom IPC or loopback port."
        )
        return report

    version_data = client.get_version()
    configs_data = client.get_configs()
    proxies_map = client.get_proxies()
    rules_list = client.get_rules_summary()
    connections_snap = client.get_connections_snapshot()

    inventory = summarize_mihomo_inventory(
        proxies_map=proxies_map,
        rules_list=rules_list,
        connections_snapshot=connections_snap,
        salt_mgr=salt_mgr,
    )
    smart_names = inventory.pop("_internal_smart_group_names")
    smart_api = client.probe_smart_weights_capability(smart_names)

    tun_cfg = configs_data.get("tun")
    tun_enabled = bool(tun_cfg.get("enable")) if isinstance(tun_cfg, dict) else False

    report["controller"] = {
        "reachable": True,
        "transport_kind": client.endpoint.kind,
        "endpoint_redacted": redact_sensitive_path(client.endpoint.target),
        "authenticated": bool(client.endpoint.secret),
    }
    report["core"] = {
        "version": version_data.get("version"),
        "meta": version_data.get("meta"),
        "premium": version_data.get("premium"),
        "mode": configs_data.get("mode"),
        "unified_delay": configs_data.get("unified-delay"),
        "tcp_concurrent": configs_data.get("tcp-concurrent"),
        "find_process_mode": configs_data.get("find-process-mode"),
        "tun_enabled": tun_enabled,
        "mixed_port": configs_data.get("mixed-port"),
        "lgbm_auto_update": configs_data.get("lgbm-auto-update"),
    }
    report["inventory"] = inventory
    report["smart_core_api"] = smart_api
    return report
