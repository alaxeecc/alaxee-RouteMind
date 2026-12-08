"""Command-line entry point for ALAXEE RouteMind."""

from __future__ import annotations

import argparse
import dataclasses
import json
import os
import sys
import time
from pathlib import Path

from routemind import __version__
from routemind.bypass_template import (
    DEFAULT_PROBE_GROUP_NAME,
    DEFAULT_PROBE_LISTENER_NAME,
    DEFAULT_PROBE_LOOPBACK_PORT,
    generate_clash_party_bypass_js,
)
from routemind.diagnose import resolve_controller_client, run_phase0_diagnosis
from routemind.identity import LocalSaltManager
from routemind.scheduler import ProbeBudgetPolicy, TierAProbeScheduler
from routemind.store import ObservationStore


def _add_controller_args(parser: argparse.ArgumentParser) -> None:
    parser.add_argument(
        "--controller-url",
        default=os.environ.get("ROUTEMIND_CONTROLLER_URL"),
        help="Optional loopback HTTP Controller URL (e.g. http://127.0.0.1:9090).",
    )
    parser.add_argument(
        "--pipe",
        default=os.environ.get("ROUTEMIND_CONTROLLER_PIPE"),
        help=r"Optional Windows Named Pipe (\\.\pipe\MihomoParty\...) or Unix socket path.",
    )
    parser.add_argument(
        "--secret-env",
        default="ROUTEMIND_CONTROLLER_SECRET",
        help="Environment variable name holding Controller Bearer secret (never pass secrets on CLI).",
    )


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(
        prog="routemind",
        description=(
            "ALAXEE RouteMind — Personal Adaptive Network Measurement & Guarded Routing "
            "(Read-Only-First)"
        ),
    )
    parser.add_argument("--version", action="version", version=f"routemind {__version__}")

    subparsers = parser.add_subparsers(dest="command", required=True)

    # 1. Phase 0: `diagnose`
    diag = subparsers.add_parser(
        "diagnose",
        help="Run Phase 0 strictly read-only Clash Party / Mihomo environment diagnosis.",
    )
    _add_controller_args(diag)
    diag.add_argument(
        "--clash-party-dir",
        type=Path,
        default=None,
        help="Optional custom Clash Party userData directory for metadata-only inspection.",
    )
    diag.add_argument(
        "--output",
        type=Path,
        default=None,
        help="Optional file path to save the sanitized JSON report (gitignored under reports/).",
    )

    # 2. Phase 1: `sample` (Tier A read-only probing + passive telemetry into SQLite)
    sample = subparsers.add_parser(
        "sample",
        help="Run Phase 1 Tier A read-only delay probing & passive telemetry into local SQLite.",
    )
    _add_controller_args(sample)
    sample.add_argument(
        "--db",
        type=Path,
        default=Path("data/routemind.db"),
        help="Local SQLite database path (default: data/routemind.db, gitignored).",
    )
    sample.add_argument(
        "--salt-file",
        type=Path,
        default=Path("data/local_salt.key"),
        help="Local persistent HMAC salt file (default: data/local_salt.key, gitignored).",
    )
    sample.add_argument(
        "--cycles",
        type=int,
        default=1,
        help="Number of observation cycles to run (default: 1).",
    )
    sample.add_argument(
        "--interval-sec",
        type=float,
        default=60.0,
        help="Sleep interval between cycles when --cycles > 1 (default: 60s).",
    )
    sample.add_argument(
        "--max-concurrency",
        type=int,
        default=4,
        help="Maximum concurrent URLTest probes (default: 4).",
    )
    sample.add_argument(
        "--max-nodes",
        type=int,
        default=30,
        help="Maximum candidate nodes probed per cycle (default: 30).",
    )
    sample.add_argument(
        "--passive-only",
        action="store_true",
        help="Collect only passive /connections telemetry without active /delay probes.",
    )

    # 3. Phase 2 helper: `render-bypass` (Tier B opt-in override script generator)
    bypass = subparsers.add_parser(
        "render-bypass",
        help="Print or save the opt-in Clash Party JavaScript override for Tier B loopback probing.",
    )
    bypass.add_argument(
        "--port",
        type=int,
        default=DEFAULT_PROBE_LOOPBACK_PORT,
        help=f"Loopback TCP port on 127.0.0.1 (default: {DEFAULT_PROBE_LOOPBACK_PORT}).",
    )
    bypass.add_argument(
        "--group-name",
        default=DEFAULT_PROBE_GROUP_NAME,
        help=f"Hidden probe selector group name (default: {DEFAULT_PROBE_GROUP_NAME}).",
    )
    bypass.add_argument(
        "--listener-name",
        default=DEFAULT_PROBE_LISTENER_NAME,
        help=f"Loopback listener name (default: {DEFAULT_PROBE_LISTENER_NAME}).",
    )
    bypass.add_argument(
        "--output",
        type=Path,
        default=None,
        help="Optional path to write the generated JavaScript override file.",
    )

    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)

    if args.command == "diagnose":
        secret = os.environ.get(args.secret_env, "")
        report = run_phase0_diagnosis(
            explicit_url=args.controller_url,
            explicit_pipe=args.pipe,
            secret=secret,
            clash_party_dir=args.clash_party_dir,
        )
        formatted = json.dumps(report, ensure_ascii=False, indent=2)
        if args.output is not None:
            args.output.parent.mkdir(parents=True, exist_ok=True)
            args.output.write_text(formatted + "\n", encoding="utf-8")
        print(formatted)
        return 0 if report.get("controller", {}).get("reachable") else 2

    if args.command == "sample":
        secret = os.environ.get(args.secret_env, "")
        client = resolve_controller_client(
            explicit_url=args.controller_url,
            explicit_pipe=args.pipe,
            secret=secret,
        )
        salt_mgr = LocalSaltManager.from_file(args.salt_file)
        store = ObservationStore(args.db)
        try:
            policy = ProbeBudgetPolicy(
                max_concurrency=max(1, args.max_concurrency),
                max_nodes_per_cycle=max(1, args.max_nodes),
            )
            scheduler = TierAProbeScheduler(
                client=client,
                store=store,
                salt_mgr=salt_mgr,
                policy=policy,
            )
            cycles = max(1, args.cycles)
            summaries = []
            for idx in range(cycles):
                cycle_res = scheduler.run_cycle(
                    include_passive=True,
                    include_active_delay=not args.passive_only,
                )
                summaries.append(dataclasses.asdict(cycle_res))
                if idx + 1 < cycles:
                    time.sleep(max(1.0, args.interval_sec))

            output_payload = {
                "cycles_completed": len(summaries),
                "total_samples_in_db": store.count_samples(),
                "last_cycle": summaries[-1],
                "node_leaderboard_preview": store.summarize_recent_samples(limit_nodes=10),
            }
            print(json.dumps(output_payload, ensure_ascii=False, indent=2))
            return 0
        finally:
            store.close()

    if args.command == "render-bypass":
        js_code = generate_clash_party_bypass_js(
            listen_port=args.port,
            probe_group_name=args.group_name,
            listener_name=args.listener_name,
        )
        if args.output is not None:
            args.output.parent.mkdir(parents=True, exist_ok=True)
            args.output.write_text(js_code, encoding="utf-8")
        print(js_code, end="")
        return 0

    return 1


if __name__ == "__main__":
    sys.exit(main())
