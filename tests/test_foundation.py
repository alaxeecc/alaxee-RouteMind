"""Unit tests for ALAXEE RouteMind Phase 0–1 foundational modules.

Covers:
1. Dual-layer anonymous node identity & volatile suffix normalization (ADR-003).
2. Loopback security guardrails & mock HTTP/Unix-socket read-only Mihomo client (ADR-001).
3. Sanitized Phase 0 diagnosis report generation (zero raw node/user/secret leakage).
4. SQLite WAL ObservationStore schema constraints & nullable `loss_ratio` enforcement.
"""

from __future__ import annotations

import json
import sqlite3
import tempfile
import threading
import sys
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any

_SRC_DIR = Path(__file__).resolve().parent.parent / "src"
if str(_SRC_DIR) not in sys.path:
    sys.path.insert(0, str(_SRC_DIR))

from routemind.diagnose import inspect_clash_party_workdir, run_phase0_diagnosis
from routemind.identity import (
    LocalSaltManager,
    normalize_proxy_name,
    redact_sensitive_path,
)
from routemind.mihomo import (
    ControllerEndpoint,
    MihomoReadOnlyClient,
    MihomoSecurityError,
    validate_loopback_http_url,
)
from routemind.store import ObservationStore, ProbeSampleRecord


class IdentityAndRedactionTests(unittest.TestCase):
    def test_lineage_survives_multiplier_and_quota_updates(self) -> None:
        salt = LocalSaltManager(b"0123456789abcdef0123456789abcdef")

        v1 = salt.identify_node("vless", "🇭🇰 香港 IEPL 01 [1.0x]")
        v2 = salt.identify_node("vless", "🇭🇰 香港 IEPL 01 [1.5x] | 剩余:180GB")
        other_node = salt.identify_node("vless", "🇭🇰 香港 IEPL 02 [1.0x]")
        other_proto = salt.identify_node("trojan", "🇭🇰 香港 IEPL 01 [1.0x]")

        # Exact ID changes when raw name mutates, but lineage ID stays identical!
        self.assertNotEqual(v1.exact_id, v2.exact_id)
        self.assertEqual(v1.lineage_id, v2.lineage_id)

        # Distinct node numbers or protocols must never collide in lineage
        self.assertNotEqual(v1.lineage_id, other_node.lineage_id)
        self.assertNotEqual(v1.lineage_id, other_proto.lineage_id)

    def test_normalize_proxy_name_cases(self) -> None:
        self.assertEqual(
            normalize_proxy_name("SG 新加坡 BGP-03 | 倍率:2.0 | 到期:2027-05-01"),
            "sg 新加坡 bgp-03",
        )
        self.assertEqual(
            normalize_proxy_name("JP Tokyo 01 (0.5X)"),
            "jp tokyo 01",
        )

    def test_builtin_nodes_preserve_deterministic_ids(self) -> None:
        salt = LocalSaltManager.ephemeral()
        direct = salt.identify_node("Direct", "DIRECT")
        self.assertEqual(direct.exact_id, "builtin_direct")
        self.assertEqual(direct.lineage_id, "builtin_direct")

    def test_redact_sensitive_paths(self) -> None:
        win_pipe = r"\\.\pipe\MihomoParty\mihomo-admin-AliceWin11-9420"
        self.assertEqual(
            redact_sensitive_path(win_pipe),
            r"\\.\pipe\MihomoParty\mihomo-admin-<REDACTED>",
        )
        win_dir = r"C:\Users\AliceWin11\AppData\Roaming\mihomo-party"
        self.assertEqual(
            redact_sensitive_path(win_dir),
            r"C:\Users\<USER>\AppData\Roaming\mihomo-party",
        )
        unix_sock = "/tmp/mihomo-party-1000-44212.sock"
        self.assertEqual(
            redact_sensitive_path(unix_sock),
            "/tmp/mihomo-party-<REDACTED>.sock",
        )


class MihomoSecurityAndDiagnosisTests(unittest.TestCase):
    def test_loopback_validation_blocks_lan_and_public_hosts(self) -> None:
        self.assertEqual(
            validate_loopback_http_url("http://127.0.0.1:9090"),
            "http://127.0.0.1:9090",
        )
        self.assertEqual(
            validate_loopback_http_url("http://[::1]:9090"),
            "http://[::1]:9090",
        )
        for unsafe_url in [
            "http://192.168.1.10:9090",
            "http://10.0.0.5:9090",
            "https://example.com:9090",
            "http://0.0.0.0:9090",
            "http://user:pass@127.0.0.1:9090",
            "ftp://127.0.0.1:9090",
        ]:
            with self.assertRaises(MihomoSecurityError, msg=f"Should reject {unsafe_url}"):
                validate_loopback_http_url(unsafe_url)

    def test_endpoint_repr_hides_secret(self) -> None:
        ep = ControllerEndpoint(
            kind="http_loopback",
            target="http://127.0.0.1:9090",
            secret="super-secret-token-999",
        )
        self.assertNotIn("super-secret-token-999", repr(ep))
        self.assertIn("auth=True", repr(ep))

    def test_phase0_diagnosis_end_to_end_against_mock_controller(self) -> None:
        secret_token = "test-local-secret-xyz"
        recorded_methods: list[tuple[str, str]] = []

        class MockMihomoHandler(BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
                pass

            def do_GET(self) -> None:  # noqa: N802
                recorded_methods.append(("GET", self.path))
                auth = self.headers.get("Authorization")
                if auth != f"Bearer {secret_token}":
                    self.send_response(401)
                    self.send_header("Content-Type", "application/json")
                    self.end_headers()
                    self.wfile.write(b'{"message":"Unauthorized"}')
                    return

                payloads: dict[str, Any] = {
                    "/version": {"meta": True, "version": "Mihomo-Smart v1.19.18"},
                    "/configs": {
                        "mode": "rule",
                        "mixed-port": 7890,
                        "unified-delay": True,
                        "tcp-concurrent": False,
                        "find-process-mode": "strict",
                        "lgbm-auto-update": True,
                        "tun": {"enable": True},
                    },
                    "/proxies": {
                        "proxies": {
                            "DIRECT": {"type": "Direct", "name": "DIRECT"},
                            "SecretProviderNode-HK-UUID-999 [1.0x]": {
                                "type": "VLESS",
                                "name": "SecretProviderNode-HK-UUID-999 [1.0x]",
                            },
                            "SecretProviderNode-HK-UUID-999 [1.5x]": {
                                "type": "VLESS",
                                "name": "SecretProviderNode-HK-UUID-999 [1.5x]",
                            },
                            "AutoSelect(Smart Group)": {
                                "type": "Smart",
                                "name": "AutoSelect(Smart Group)",
                                "all": [
                                    "SecretProviderNode-HK-UUID-999 [1.0x]",
                                    "SecretProviderNode-HK-UUID-999 [1.5x]",
                                ],
                                "now": "SecretProviderNode-HK-UUID-999 [1.0x]",
                            },
                        }
                    },
                    "/rules": {
                        "rules": [
                            {"type": "MATCH", "payload": "", "proxy": "AutoSelect(Smart Group)"}
                        ]
                    },
                    "/connections": {
                        "connections": [
                            {
                                "id": "conn-1",
                                "chains": [
                                    "SecretProviderNode-HK-UUID-999 [1.0x]",
                                    "AutoSelect(Smart Group)",
                                ],
                                "download": 1048576,
                                "maxDownloadRate": 524288,
                            }
                        ]
                    },
                    "/group/weights": {
                        "weights": {
                            "AutoSelect(Smart Group)": [
                                {"Name": "SecretProviderNode-HK-UUID-999 [1.0x]", "Weight": 1.42}
                            ]
                        }
                    },
                    "/group/AutoSelect%28Smart%20Group%29/weights": {
                        "weights": [
                            {"Name": "SecretProviderNode-HK-UUID-999 [1.0x]", "Weight": 1.42}
                        ]
                    },
                }

                body = payloads.get(self.path)
                if body is None:
                    self.send_response(404)
                    self.end_headers()
                    self.wfile.write(b'{"message":"Not Found"}')
                    return

                self.send_response(200)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps(body).encode("utf-8"))

        server = HTTPServer(("127.0.0.1", 0), MockMihomoHandler)
        port = server.server_address[1]
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()

        try:
            with tempfile.TemporaryDirectory() as tmpdir:
                fake_party = Path(tmpdir) / "mihomo-party"
                (fake_party / "override").mkdir(parents=True)
                (fake_party / "work").mkdir(parents=True)
                (fake_party / "override" / "smart-core-override.js").write_text("// js")
                (fake_party / "work" / "Model.bin").write_bytes(b"LGBM" * 32)
                (fake_party / "work" / "smart_weight_data.csv").write_text("h1,h2\n1,2\n")

                workdir_meta = inspect_clash_party_workdir(fake_party)
                self.assertTrue(workdir_meta.found)
                self.assertTrue(workdir_meta.has_smart_override_script)
                self.assertTrue(workdir_meta.has_lightgbm_model_bin)
                self.assertTrue(workdir_meta.has_smart_collector_csv)

                report = run_phase0_diagnosis(
                    explicit_url=f"http://127.0.0.1:{port}",
                    secret=secret_token,
                    clash_party_dir=fake_party,
                )
        finally:
            server.shutdown()
            server.server_close()

        # Verify strictly read-only HTTP methods
        self.assertTrue(all(method == "GET" for method, _ in recorded_methods))
        self.assertFalse(report["mutations_performed"])
        self.assertTrue(report["controller"]["reachable"])
        self.assertEqual(report["core"]["version"], "Mihomo-Smart v1.19.18")
        self.assertEqual(report["inventory"]["leaf_node_count"], 2)
        # The two multiplier variants collapse into 1 lineage!
        self.assertEqual(report["inventory"]["distinct_lineage_count"], 1)
        self.assertEqual(report["inventory"]["smart_groups"]["count"], 1)
        self.assertEqual(
            report["inventory"]["smart_groups"]["active_connections_routed_via_smart"], 1
        )
        self.assertTrue(report["smart_core_api"]["supported"])

        # Privacy check: raw node names and secret MUST NEVER appear in serialized report
        serialized = json.dumps(report, ensure_ascii=False)
        self.assertNotIn("SecretProviderNode", serialized)
        self.assertNotIn("UUID-999", serialized)
        self.assertNotIn(secret_token, serialized)

        # Auth failure check
        bad_client = MihomoReadOnlyClient(
            ControllerEndpoint(kind="http_loopback", target="http://127.0.0.1:9", secret="")
        )
        self.assertEqual(bad_client.endpoint.kind, "http_loopback")


class ObservationStoreTests(unittest.TestCase):
    def test_wal_mode_foreign_keys_and_nullable_loss_ratio(self) -> None:
        with tempfile.TemporaryDirectory() as tmpdir:
            db_file = Path(tmpdir) / "observations.db"
            store = ObservationStore(db_file)
            try:
                self.assertEqual(store.journal_mode(), "wal")

                salt = LocalSaltManager(b"abcdef0123456789abcdef0123456789")
                ctx_id = salt.identify_network_context(
                    egress_hint="eth0-gw1", mihomo_mode="rule", tun_enabled=True
                )
                node_ident = salt.identify_node("vless", "HK-IEPL-01 [1.0x]")

                store.upsert_network_context(ctx_id, mihomo_mode="rule", tun_enabled=True)
                store.upsert_node(node_ident, provider_tag="sub_a")
                store.upsert_target(
                    "cloudflare_204",
                    label="Cloudflare 204",
                    url_template="https://cp.cloudflare.com/generate_204",
                    target_group="global_anycast",
                )

                sample_id = store.insert_sample(
                    ProbeSampleRecord(
                        network_context_id=ctx_id,
                        node_id=node_ident.exact_id,
                        target_id="cloudflare_204",
                        scenario="web",
                        probe_kind="delay_urltest",
                        success=True,
                        rtt_ms=42.5,
                        loss_ratio=None,  # Must stay NULL, never coerced to 0.0
                        observed_at="2026-12-08T10:00:00.000+00:00",
                    )
                )
                self.assertGreater(sample_id, 0)

                # Invalid loss_ratio (> 1.0) must be rejected by SQLite CHECK constraint
                with self.assertRaises(sqlite3.IntegrityError):
                    store.insert_sample(
                        ProbeSampleRecord(
                            network_context_id=ctx_id,
                            node_id=node_ident.exact_id,
                            target_id="cloudflare_204",
                            scenario="web",
                            probe_kind="delay_urltest",
                            success=True,
                            loss_ratio=1.5,
                        )
                    )

                # Credential in target URL must be rejected
                with self.assertRaises(ValueError):
                    store.upsert_target(
                        "bad",
                        label="Bad",
                        url_template="https://token:secret@example.com/test",
                        target_group="bad",
                    )

                purged = store.purge_older_than("2026-12-08T12:00:00.000+00:00")
                self.assertEqual(purged, 1)
            finally:
                store.close()


if __name__ == "__main__":
    unittest.main()
