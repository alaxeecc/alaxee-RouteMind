"""Unit tests for Phase 1 Tier A Probe Scheduler & Tier B Bypass Template Generator."""

from __future__ import annotations

import json
import tempfile
import threading
import sys
import unittest
import urllib.parse
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from typing import Any

_SRC_DIR = Path(__file__).resolve().parent.parent / "src"
if str(_SRC_DIR) not in sys.path:
    sys.path.insert(0, str(_SRC_DIR))

from routemind.bypass_template import generate_clash_party_bypass_js
from routemind.identity import LocalSaltManager
from routemind.mihomo import ControllerEndpoint, MihomoReadOnlyClient
from routemind.scheduler import ProbeBudgetPolicy, ProbeTargetSpec, TierAProbeScheduler
from routemind.store import ObservationStore


class SchedulerAndBypassTests(unittest.TestCase):
    def test_tier_a_scheduler_cooldown_backoff_and_passive_telemetry(self) -> None:
        direct_alive = True

        class MockMihomoServer(BaseHTTPRequestHandler):
            def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
                pass

            def do_GET(self) -> None:  # noqa: N802
                parsed = urllib.parse.urlparse(self.path)
                path = parsed.path

                if path == "/configs":
                    self._send_json(200, {"mode": "rule", "tun": {"enable": True}})
                    return

                if path == "/proxies":
                    self._send_json(
                        200,
                        {
                            "proxies": {
                                "DIRECT": {"type": "Direct", "name": "DIRECT"},
                                "HK-Fast-01 [1.0x]": {"type": "VLESS", "name": "HK-Fast-01 [1.0x]"},
                                "JP-Down-02": {"type": "Trojan", "name": "JP-Down-02"},
                                "SmartAuto(Smart Group)": {
                                    "type": "Smart",
                                    "name": "SmartAuto(Smart Group)",
                                    "all": ["HK-Fast-01 [1.0x]", "JP-Down-02"],
                                    "now": "HK-Fast-01 [1.0x]",
                                },
                            }
                        },
                    )
                    return

                if path == "/connections":
                    self._send_json(
                        200,
                        {
                            "connections": [
                                {
                                    "id": "conn-video-1",
                                    "chains": ["HK-Fast-01 [1.0x]", "SmartAuto(Smart Group)"],
                                    "start": "2026-12-08T16:00:00.123456789Z",
                                    "download": 4 * 1024 * 1024,
                                    "maxDownloadRate": 2_500_000,  # 20.0 Mbps
                                }
                            ]
                        },
                    )
                    return

                if path.startswith("/proxies/") and path.endswith("/delay"):
                    encoded_name = path[len("/proxies/") : -len("/delay")]
                    proxy_name = urllib.parse.unquote(encoded_name)
                    if proxy_name == "DIRECT":
                        if direct_alive:
                            self._send_json(200, {"delay": 12})
                        else:
                            self._send_json(504, {"message": "Timeout"})
                        return
                    if proxy_name == "HK-Fast-01 [1.0x]":
                        self._send_json(200, {"delay": 38})
                        return
                    self._send_json(503, {"message": "Unavailable"})
                    return

                self._send_json(404, {"message": "Not Found"})

            def _send_json(self, status: int, body: dict[str, Any]) -> None:
                self.send_response(status)
                self.send_header("Content-Type", "application/json")
                self.end_headers()
                self.wfile.write(json.dumps(body).encode("utf-8"))

        server = HTTPServer(("127.0.0.1", 0), MockMihomoServer)
        port = server.server_address[1]
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()

        try:
            with tempfile.TemporaryDirectory() as tmpdir:
                db_path = Path(tmpdir) / "sched.db"
                store = ObservationStore(db_path)
                try:
                    client = MihomoReadOnlyClient(
                        ControllerEndpoint(
                            kind="http_loopback", target=f"http://127.0.0.1:{port}"
                        )
                    )
                    salt = LocalSaltManager(b"99998888777766665555444433332222")
                    policy = ProbeBudgetPolicy(
                        max_concurrency=2,
                        max_nodes_per_cycle=10,
                        min_node_cooldown_sec=120.0,
                    )
                    targets = (
                        ProbeTargetSpec(
                            target_id="cf_204",
                            label="CF",
                            url="https://cp.cloudflare.com/generate_204",
                            target_group="cf",
                        ),
                    )
                    sched = TierAProbeScheduler(
                        client=client,
                        store=store,
                        salt_mgr=salt,
                        policy=policy,
                        targets=targets,
                    )

                    # Cycle 1: probes DIRECT + 2 leaf nodes + 1 passive connection
                    c1 = sched.run_cycle(egress_hint_override="win11-eth0")
                    self.assertTrue(c1.direct_baseline_ok)
                    self.assertFalse(c1.local_network_degraded)
                    self.assertEqual(c1.probed_nodes, 2)
                    self.assertEqual(c1.active_samples_written, 3)  # DIRECT + 2 nodes
                    self.assertEqual(c1.passive_samples_written, 1)

                    # Cycle 2 immediately after: both leaf nodes must be skipped by cooldown,
                    # and unchanged connection watermark must not duplicate passive sample!
                    c2 = sched.run_cycle(egress_hint_override="win11-eth0")
                    self.assertEqual(c2.probed_nodes, 0)
                    self.assertEqual(c2.skipped_by_cooldown_or_budget, 2)
                    self.assertEqual(c2.passive_samples_written, 0)

                    # Verify local degradation protection: if cooldown is 0 and DIRECT fails,
                    # node consecutive_failures must NOT increment further.
                    sched.policy.min_node_cooldown_sec = 0.0
                    sched.policy.max_backoff_sec = 0.0
                    jp_id = salt.identify_node("trojan", "JP-Down-02").exact_id
                    failures_before = sched._node_states[jp_id].consecutive_failures
                    self.assertEqual(failures_before, 1)

                    direct_alive = False
                    c3 = sched.run_cycle(egress_hint_override="win11-eth0")
                    self.assertTrue(c3.local_network_degraded)
                    self.assertEqual(
                        sched._node_states[jp_id].consecutive_failures,
                        failures_before,
                    )

                    leaderboard = store.summarize_recent_samples()
                    self.assertGreaterEqual(len(leaderboard), 2)
                    serialized_lb = json.dumps(leaderboard)
                    self.assertNotIn("HK-Fast-01", serialized_lb)
                finally:
                    store.close()
        finally:
            server.shutdown()
            server.server_close()

    def test_tier_b_bypass_override_generator_safety(self) -> None:
        script = generate_clash_party_bypass_js(listen_port=17890)
        self.assertIn('listen: "127.0.0.1"', script)
        self.assertIn('proxy: PROBE_GROUP', script)
        self.assertIn('hidden: true', script)
        self.assertNotIn("0.0.0.0", script)

        with self.assertRaises(ValueError):
            generate_clash_party_bypass_js(listen_port=80)
        with self.assertRaises(ValueError):
            generate_clash_party_bypass_js(probe_group_name='bad"quote')


if __name__ == "__main__":
    unittest.main()
