"""Tests for shell_integration.py.

All profile edits happen in temporary directories.  Runtime tests use
ephemeral loopback HTTP servers and inject their helper port; the real 47891
endpoint is never contacted.
"""

from __future__ import annotations

import codecs
import http.server
import json
import os
import re
import shutil
import socket
import subprocess
import tempfile
import threading
import unittest
from pathlib import Path
from unittest import mock
from urllib.parse import urlsplit

import shell_integration as si


CHINESE_RE = re.compile(r"[\u4e00-\u9fff]")
REAL_HELPER_PORT = 47891


def _chinese(value: str) -> bool:
    return CHINESE_RE.search(value) is not None


def _ps_quote(value: str | Path) -> str:
    return "'" + str(value).replace("'", "''") + "'"


def _clean_proxy_env(extra: dict[str, str] | None = None) -> dict[str, str]:
    env = os.environ.copy()
    for key in list(env):
        if key.upper() in ("HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY", "NO_PROXY"):
            env.pop(key, None)
    if extra:
        env.update(extra)
    return env


def _available_shells() -> list[tuple[str, str]]:
    found: list[tuple[str, str]] = []
    for label, names in (
        ("Windows PowerShell 5.1", ("powershell.exe", "powershell")),
        ("PowerShell 7", ("pwsh.exe", "pwsh")),
    ):
        for name in names:
            path = shutil.which(name)
            if path:
                found.append((label, path))
                break
    return found


class _QuietHandler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, fmt, *args):  # noqa: D401 - test helper
        return

    def _send(
        self,
        status: int,
        body: bytes,
        content_type: str = "text/plain; charset=ascii",
        extra_headers: dict[str, str] | None = None,
    ) -> None:
        self.send_response(status)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Connection", "close")
        if extra_headers:
            for name, value in extra_headers.items():
                self.send_header(name, value)
        self.end_headers()
        if body:
            self.wfile.write(body)


class _LocalHandler(_QuietHandler):
    def do_GET(self):
        server = self.server
        path = urlsplit(self.path).path
        with server.lock:
            server.hits.append(path)
        if path.endswith("/json"):
            body = b'{"via":"local"}'
            content_type = "application/json"
        elif path.endswith("/curl-local"):
            body = b"local-curl"
            content_type = "text/plain"
        else:
            body = b"local-direct"
            content_type = "text/plain"
        self._send(200, body, content_type)


class _ProxyHandler(_QuietHandler):
    def do_GET(self):
        server = self.server
        with server.lock:
            server.hits.append(self.path)
        path = urlsplit(self.path).path if self.path.startswith("http") else self.path
        if path.endswith("/json"):
            body = b'{"via":"proxy"}'
            content_type = "application/json"
        elif path.endswith("/curl"):
            body = b"via-curl-proxy"
            content_type = "text/plain"
        else:
            body = b"via-proxy"
            content_type = "text/plain"
        self._send(200, body, content_type)


class _HelperHandler(_QuietHandler):
    def _abort_strategy_response(self) -> bool:
        server = self.server
        if not getattr(server, "abort_strategy_responses", 0):
            return False
        server.abort_strategy_responses -= 1
        self.close_connection = True
        try:
            self.connection.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
        self.connection.close()
        return True

    def do_GET(self):
        server = self.server
        path = urlsplit(self.path).path
        with server.lock:
            server.hits.append(path)
            mode = server.mode
            if path == "/strategy/status":
                body = json.dumps(
                    {
                        "applied": server.strategy_applied,
                        "web": {"name": "RouteMind-Web", "current": "Node A"},
                        "idm": {"name": "RouteMind-IDM", "current": "Node B"},
                    }
                ).encode("utf-8")
                status = 200
                headers = None
                content_type = "application/json"
            elif path == "/redirected":
                server.redirected_hits += 1
                body = server.valid_body()
                status = 200
                headers = None
                content_type = "text/plain; charset=ascii"
            elif mode == "redirect" and path == "/shell-port":
                status = 302
                body = b""
                location = (
                    f"http://127.0.0.1:{server.server_address[1]}/redirected"
                )
                headers = {"Location": location}
                content_type = "text/plain; charset=ascii"
            elif mode == "status500":
                status = 500
                body = b"server error"
                headers = None
                content_type = "text/plain; charset=ascii"
            elif server.response_bodies:
                status = 200
                body = server.response_bodies.pop(0)
                headers = None
                content_type = "text/plain; charset=ascii"
            else:
                status = 200
                body = server.valid_body()
                headers = None
                content_type = "text/plain; charset=ascii"
        self._send(status, body, content_type, extra_headers=headers)

    def do_POST(self):
        server = self.server
        path = urlsplit(self.path).path
        with server.lock:
            server.hits.append(path)
            mode = server.strategy_mode
            if path == "/strategy/apply":
                if mode == "strategy-fail":
                    self._send(503, b"strategy unavailable")
                    return
                already = server.strategy_applied
                if not already:
                    server.strategy_apply_changes += 1
                server.strategy_applied = True
                if self._abort_strategy_response():
                    return
                self._send(
                    200,
                    json.dumps(
                        {"applied": True, "alreadyApplied": already}
                    ).encode("utf-8"),
                    "application/json",
                )
                return
            if path == "/strategy/restore":
                if mode == "restore-fail":
                    self._send(503, b"restore unavailable")
                    return
                if server.strategy_applied:
                    server.strategy_applied = False
                    server.strategy_restored += 1
                if self._abort_strategy_response():
                    return
                self._send(204, b"")
                return
        self._send(404, b"not found")


class ProfileTestCase(unittest.TestCase):
    def setUp(self):
        self._temp = tempfile.TemporaryDirectory()
        self.addCleanup(self._temp.cleanup)
        self.root = Path(self._temp.name)
        self.documents = self.root / "Documents"
        self.profile_51 = self.documents / "WindowsPowerShell" / "profile.ps1"
        self.profile_7 = self.documents / "PowerShell" / "profile.ps1"
        self.profile_51.parent.mkdir(parents=True)
        self.profile_7.parent.mkdir(parents=True)
        self.state_root = self.root / "state"
        self._real_discover_profile_paths = si._discover_profile_paths

        self._discover_patch = mock.patch.object(
            si, "_discover_profile_paths", return_value=[self.profile_51, self.profile_7]
        )
        self._state_patch = mock.patch.object(si, "_state_root", return_value=self.state_root)
        self._discover_patch.start()
        self._state_patch.start()
        self.addCleanup(self._discover_patch.stop)
        self.addCleanup(self._state_patch.stop)
        self._strategy_apply_patch = mock.patch.object(si, "_apply_strategy", return_value=False)
        self._strategy_restore_patch = mock.patch.object(si, "_restore_strategy")
        self._strategy_apply_patch.start()
        self._strategy_restore_patch.start()
        self.addCleanup(self._strategy_apply_patch.stop)
        self.addCleanup(self._strategy_restore_patch.stop)

    def start_server(self, handler, **attrs):
        while True:
            server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), handler)
            if server.server_address[1] != REAL_HELPER_PORT:
                break
            server.server_close()
        server.daemon_threads = True
        server.hits = []
        server.lock = threading.Lock()
        for name, value in attrs.items():
            setattr(server, name, value)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        return server

    def start_runtime_servers(self):
        local = self.start_server(_LocalHandler)
        proxy = self.start_server(_ProxyHandler)
        helper = self.start_server(_HelperHandler)
        helper.proxy_port = proxy.server_address[1]
        helper.mode = "ok"
        helper.response_bodies = []
        helper.redirected_hits = 0
        helper.strategy_mode = "ok"
        helper.strategy_applied = False
        helper.strategy_apply_changes = 0
        helper.strategy_restored = 0
        helper.abort_strategy_responses = 0
        helper.valid_body = lambda: str(helper.proxy_port).encode("ascii")
        return local, proxy, helper

    def run_ps(
        self,
        exe: str,
        command: str,
        env: dict[str, str],
        timeout: int = 30,
        execution_policy: str = "Bypass",
    ):
        return subprocess.run(
            [
                exe,
                "-NoProfile",
                "-ExecutionPolicy",
                execution_policy,
                "-Command",
                command,
            ],
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            timeout=timeout,
            env=env,
        )

    @staticmethod
    def output_map(stdout: str) -> dict[str, str]:
        result: dict[str, str] = {}
        for line in stdout.splitlines():
            if line.startswith("RM|") and "=" in line:
                key, value = line[3:].split("=", 1)
                result[key] = value
        return result


class SessionScriptTests(unittest.TestCase):
    def test_session_script_contract(self):
        script = si.session_script()
        self.assertIsInstance(script, str)
        script.encode("ascii")
        self.assertIn("http://127.0.0.1:47891/shell-port", script)
        self.assertIn("$routeMindRequest.Method = 'GET'", script)
        self.assertIn("$routeMindRequest.Proxy = $null", script)
        self.assertIn("$routeMindRequest.AllowAutoRedirect = $false", script)
        self.assertIn("$routeMindRequest.Timeout = 900", script)
        self.assertIn("$routeMindRequest.ReadWriteTimeout = 900", script)
        self.assertIn("65535", script)
        self.assertIn("$env:HTTP_PROXY", script)
        self.assertIn("$env:HTTPS_PROXY", script)
        self.assertIn("$env:NO_PROXY", script)
        self.assertIn("Invoke-WebRequest:Proxy", script)
        self.assertIn("Invoke-RestMethod:Proxy", script)
        self.assertIn("localhost", script)
        self.assertIn("127.0.0.1", script)
        self.assertIn("::1", script)
        self.assertNotIn("Invoke-Expression", script)
        self.assertNotIn("ScriptBlock", script)
        self.assertNotIn("Start-Process", script)
        self.assertNotIn("RouteMind.exe", script)

    def test_session_script_rejects_invalid_helper_port(self):
        for value in (0, 65536, -1, "47891", True, 47891.0):
            with self.subTest(value=value):
                with mock.patch.object(si, "HELPER_PORT", value):
                    with self.assertRaises(si.ShellIntegrationError) as ctx:
                        si.session_script()
                    self.assertTrue(_chinese(str(ctx.exception)))

    def test_fixed_port_session_script_is_local_ascii_and_validated(self):
        script = si.session_script_for_port(7890)
        script.encode("ascii")
        self.assertEqual(len(script.splitlines()), 1)
        self.assertIn("$routeMindPort = 7890", script)
        self.assertNotIn("/shell-port", script)
        self.assertNotIn("System.Net.WebRequest", script)
        self.assertNotIn("AllowAutoRedirect", script)
        self.assertIn("$env:HTTP_PROXY", script)
        self.assertIn("$env:HTTPS_PROXY", script)
        self.assertIn("$env:NO_PROXY", script)
        self.assertIn("Invoke-WebRequest:Proxy", script)
        self.assertIn("Invoke-RestMethod:Proxy", script)
        self.assertNotIn("Invoke-Expression", script)
        self.assertNotIn("Start-Process", script)
        for value in (0, 65536, -1, "7890", True, 7890.0, None):
            with self.subTest(value=value):
                with self.assertRaises(si.ShellIntegrationError) as ctx:
                    si.session_script_for_port(value)
                self.assertTrue(_chinese(str(ctx.exception)))


class _PortHandler(_QuietHandler):
    def do_GET(self):
        server = self.server
        with server.lock:
            server.hits.append(self.path)
            status = server.status
            body = server.body
            headers = server.headers
        self._send(status, body, extra_headers=headers)


class ActivePortFetchTests(unittest.TestCase):
    def start_port_server(self, status=200, body=b"", headers=None):
        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), _PortHandler)
        if server.server_address[1] == REAL_HELPER_PORT:
            server.server_close()
            return self.start_port_server(status, body, headers)
        server.daemon_threads = True
        server.hits = []
        server.lock = threading.Lock()
        server.status = status
        server.body = body
        server.headers = headers or {}
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        return server

    def test_fetch_active_port_accepts_only_bounded_ascii_digits(self):
        server = self.start_port_server()
        with mock.patch.object(si, "HELPER_PORT", server.server_address[1]):
            for status, body, expected in (
                (200, b"1", 1),
                (200, b"7890", 7890),
                (200, b"65535", 65535),
                (200, b"00001", 1),
            ):
                with self.subTest(status=status, body=body):
                    with server.lock:
                        server.status = status
                        server.body = body
                        server.headers = {}
                    self.assertEqual(si.fetch_active_port(), expected)
            self.assertEqual(server.hits, ["/shell-port"] * 4)

    def test_fetch_active_port_rejects_invalid_and_redirected_responses(self):
        target = self.start_port_server(200, b"7890")
        server = self.start_port_server()
        redirect_location = f"http://127.0.0.1:{target.server_address[1]}/shell-port"
        invalid = [
            (200, b"", {}),
            (200, b"0", {}),
            (200, b"65536", {}),
            (200, b" 7890", {}),
            (200, b"7890\n", {}),
            (200, b"7890 ", {}),
            (200, b"+7890", {}),
            (200, b"78a0", {}),
            (200, b"123456", {}),
            (200, b"\xef\xbc\x91", {}),
            (204, b"", {}),
            (500, b"7890", {}),
            (302, b"", {"Location": redirect_location}),
            (307, b"", {"Location": redirect_location}),
        ]
        with mock.patch.object(si, "HELPER_PORT", server.server_address[1]):
            for status, body, headers in invalid:
                with self.subTest(status=status, body=body):
                    with server.lock:
                        server.status = status
                        server.body = body
                        server.headers = headers
                    with self.assertRaises(si.ShellIntegrationError) as ctx:
                        si.fetch_active_port()
                    self.assertTrue(_chinese(str(ctx.exception)))
        self.assertEqual(len(server.hits), len(invalid))
        self.assertEqual(target.hits, [])

    def test_fetch_active_port_reports_unavailable_helper(self):
        probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        probe.bind(("127.0.0.1", 0))
        dead_port = probe.getsockname()[1]
        probe.close()
        with mock.patch.object(si, "HELPER_PORT", dead_port):
            with self.assertRaises(si.ShellIntegrationError) as ctx:
                si.fetch_active_port(timeout=0.5)
            self.assertTrue(_chinese(str(ctx.exception)))
        for value in (0, 65536, True, "47891"):
            with self.subTest(helper_port=value):
                with mock.patch.object(si, "HELPER_PORT", value):
                    with self.assertRaises(si.ShellIntegrationError) as ctx:
                        si.fetch_active_port()
                    self.assertTrue(_chinese(str(ctx.exception)))


class ProfileManagementTests(ProfileTestCase):
    def test_enable_disable_roundtrip_preserves_exact_bytes_and_user_content(self):
        original_51 = codecs.BOM_UTF8 + "Write-Host '中文'\r\n# keep".encode("utf-8")
        original_7 = "# p7 lf\nWrite-Output '用户'\n".encode("utf-8")
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)

        summary = si.enable()
        self.assertIsInstance(summary, str)
        self.assertTrue(_chinese(summary))
        raw_51 = self.profile_51.read_bytes()
        raw_7 = self.profile_7.read_bytes()
        self.assertTrue(raw_51.startswith(original_51))
        self.assertTrue(raw_7.startswith(original_7))
        self.assertEqual(raw_51.count(si.BLOCK_BEGIN.encode("utf-8")), 1)
        self.assertEqual(raw_51.count(si.BLOCK_END.encode("utf-8")), 1)
        self.assertEqual(raw_7.count(si.BLOCK_BEGIN.encode("utf-8")), 1)
        self.assertEqual(raw_7.count(si.BLOCK_END.encode("utf-8")), 1)
        self.assertIn(b"\r\n" + si.BLOCK_BEGIN.encode("utf-8"), raw_51)
        self.assertIn(b"\n" + si.BLOCK_BEGIN.encode("utf-8"), raw_7)
        text_51 = raw_51.decode("utf-8-sig").replace("\r\n", "\n")
        self.assertIn(si.session_script().strip("\n"), text_51)

        state = json.loads((self.state_root / "state.json").read_text(encoding="utf-8"))
        self.assertEqual(len(state["profiles"]), 2)
        backup_dirs = list((self.state_root / "backups").iterdir())
        self.assertEqual(len(backup_dirs), 1)
        manifest = json.loads((backup_dirs[0] / "manifest.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["operation"], "enable")
        self.assertEqual(manifest["status"], "completed")
        entries = {Path(item["path"]): item for item in manifest["profiles"]}
        self.assertEqual(
            (backup_dirs[0] / entries[self.profile_51]["backup_file"]).read_bytes(),
            original_51,
        )
        self.assertEqual(
            (backup_dirs[0] / entries[self.profile_7]["backup_file"]).read_bytes(),
            original_7,
        )

        summary_again = si.enable()
        self.assertTrue(_chinese(summary_again))
        self.assertEqual(self.profile_51.read_bytes(), raw_51)
        self.assertEqual(self.profile_7.read_bytes(), raw_7)
        self.assertEqual(len(list((self.state_root / "backups").iterdir())), 1)

        summary_disable = si.disable()
        self.assertTrue(_chinese(summary_disable))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)
        state_after = json.loads((self.state_root / "state.json").read_text(encoding="utf-8"))
        self.assertEqual(state_after["profiles"], {})
        self.assertEqual(len(list((self.state_root / "backups").iterdir())), 2)

        summary_disable_again = si.disable()
        self.assertTrue(_chinese(summary_disable_again))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)

    def test_disable_works_without_helper_after_helper_port_changes(self):
        original_51 = b"# 51 original\n"
        original_7 = b"# 7 original\r\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)
        first_port = 47892
        second_port = 47893
        with mock.patch.object(si, "HELPER_PORT", first_port):
            self.assertTrue(_chinese(si.enable()))
        self.assertIn(
            f"http://127.0.0.1:{first_port}/shell-port".encode("ascii"),
            self.profile_51.read_bytes(),
        )
        # No helper process is contacted; a changed port must still allow
        # disable through the recorded block digest.
        with mock.patch.object(si, "HELPER_PORT", second_port):
            self.assertTrue(_chinese(si.disable()))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)

    def test_absent_profiles_created_then_removed(self):
        shutil.rmtree(self.documents)
        self.assertFalse(self.documents.exists())
        summary = si.enable()
        self.assertTrue(_chinese(summary))
        self.assertTrue(self.profile_51.is_file())
        self.assertTrue(self.profile_7.is_file())
        state = json.loads((self.state_root / "state.json").read_text(encoding="utf-8"))
        for entry in state["profiles"].values():
            self.assertFalse(entry["existed_before_enable"])
            self.assertTrue(entry["created_dirs"])
        self.assertTrue(_chinese(si.disable()))
        self.assertFalse(self.profile_51.exists())
        self.assertFalse(self.profile_7.exists())
        self.assertFalse(self.documents.exists())
        backup_dirs = list((self.state_root / "backups").iterdir())
        enable_manifest = json.loads(
            (backup_dirs[0] / "manifest.json").read_text(encoding="utf-8")
        )
        self.assertTrue(all(not item["existed"] for item in enable_manifest["profiles"]))
        self.assertTrue(all(item["backup_file"] is None for item in enable_manifest["profiles"]))

    def test_disable_never_deletes_unrelated_dirs_from_state(self):
        spare = self.root / "unrelated"
        spare.mkdir()
        si.enable()
        state_path = self.state_root / 'state.json'
        state = json.loads(state_path.read_text(encoding='utf-8'))
        for entry in state['profiles'].values():
            entry['created_dirs'] = [str(spare)]
        state_path.write_text(json.dumps(state), encoding='utf-8')
        si.disable()
        self.assertTrue(spare.is_dir())

    def test_empty_existing_profiles_are_restored_empty(self):
        self.profile_51.write_bytes(b"")
        self.profile_7.write_bytes(b"")
        si.enable()
        si.disable()
        self.assertTrue(self.profile_51.exists())
        self.assertTrue(self.profile_7.exists())
        self.assertEqual(self.profile_51.read_bytes(), b"")
        self.assertEqual(self.profile_7.read_bytes(), b"")

    def test_encoding_variants_preserved_exactly(self):
        variants = [
            (
                codecs.BOM_UTF8 + "Write-Host '中文'\r\n# end".encode("utf-8"),
                "utf-8",
            ),
            (
                codecs.BOM_UTF16_LE + "Write-Host '中文'\r\n# end".encode("utf-16-le"),
                "utf-16-le",
            ),
            (
                codecs.BOM_UTF16_BE + "Write-Host '中文'\n# end\n".encode("utf-16-be"),
                "utf-16-be",
            ),
            ("Write-Host '用户'\n# no bom\n".encode("utf-8"), "utf-8"),
        ]
        for original, codec in variants:
            with self.subTest(codec=codec, length=len(original)):
                self.profile_51.write_bytes(original)
                self.profile_7.write_bytes(original)
                si.enable()
                enabled = self.profile_51.read_bytes()
                self.assertTrue(enabled.startswith(original))
                self.assertIn(si.BLOCK_BEGIN.encode(codec), enabled)
                self.assertIn(si.BLOCK_END.encode(codec), enabled)
                si.disable()
                self.assertEqual(self.profile_51.read_bytes(), original)
                self.assertEqual(self.profile_7.read_bytes(), original)

    def test_invalid_encodings_rejected_without_any_modification(self):
        original_51 = b"# valid profile\n"
        self.profile_51.write_bytes(original_51)
        invalid_values = [
            b"# bad \xff\xfe\x80\n",
            codecs.BOM_UTF32_LE + b"W\x00\x00\x00",
            codecs.BOM_UTF16_LE + b"W",
            b"W\x00r\x00i\x00t\x00e\x00",
        ]
        for invalid in invalid_values:
            with self.subTest(value=invalid[:6]):
                self.profile_7.write_bytes(invalid)
                with self.assertRaises(si.ShellIntegrationError) as ctx:
                    si.enable()
                self.assertTrue(_chinese(str(ctx.exception)))
                self.assertEqual(self.profile_51.read_bytes(), original_51)
                self.assertEqual(self.profile_7.read_bytes(), invalid)
                self.assertFalse((self.state_root / "state.json").exists())
                self.assertFalse((self.state_root / "backups").exists())

    def test_signed_profile_is_rejected_and_other_profile_untouched(self):
        original_51 = b"# normal user profile\n"
        signed = (
            b"# signed profile\r\n"
            b"# SIG # Begin signature block\r\n"
            b"# AAAA\r\n"
            b"# SIG # End signature block\r\n"
        )
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(signed)
        with self.assertRaises(si.ShellIntegrationError) as ctx:
            si.enable()
        self.assertTrue(_chinese(str(ctx.exception)))
        self.assertIn("签名", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), signed)
        self.assertFalse((self.state_root / "backups").exists())

        summary = si.disable()
        self.assertTrue(_chinese(summary))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), signed)

    def test_signed_profile_with_managed_block_cannot_be_disabled(self):
        self.profile_51.write_bytes(b"# 51\n")
        self.profile_7.write_bytes(b"# 7\n")
        si.enable()
        enabled_51 = self.profile_51.read_bytes()
        enabled_7 = self.profile_7.read_bytes()
        signed_7 = enabled_7 + (
            b"\r\n# SIG # Begin signature block\r\n# AAAA\r\n"
            b"# SIG # End signature block\r\n"
        )
        self.profile_7.write_bytes(signed_7)
        with self.assertRaises(si.ShellIntegrationError) as ctx:
            si.disable()
        self.assertTrue(_chinese(str(ctx.exception)))
        self.assertIn("签名", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), enabled_51)
        self.assertEqual(self.profile_7.read_bytes(), signed_7)

    def test_malformed_markers_rejected_without_modification(self):
        original_51 = b"# user 51\n"
        begin = si.BLOCK_BEGIN.encode("ascii")
        end = si.BLOCK_END.encode("ascii")
        malformed_values = [
            begin + b"\r\n# body without end\r\n",
            end + b"\r\n# end without begin\r\n",
            end + b"\r\n" + begin + b"\r\n",
            b"# >>> RouteMind 26.6 PowerShell proxy (managed block)\r\n",
            b"# <<< RouteMind 26.6 PowerShell proxy (managed block) extra\r\n",
            begin + b"\r\n# body\r\n" + end + b"\r\n" + begin + b"\r\n# again\r\n",
        ]
        self.profile_51.write_bytes(original_51)
        for malformed in malformed_values:
            with self.subTest(value=malformed[:40]):
                self.profile_7.write_bytes(malformed)
                with self.assertRaises(si.ShellIntegrationError) as ctx:
                    si.enable()
                self.assertTrue(_chinese(str(ctx.exception)))
                self.assertEqual(self.profile_51.read_bytes(), original_51)
                self.assertEqual(self.profile_7.read_bytes(), malformed)
                self.assertFalse((self.state_root / "backups").exists())

    def test_duplicate_complete_blocks_rejected(self):
        self.profile_51.write_bytes(b"# 51\n")
        self.profile_7.write_bytes(b"# 7\n")
        si.enable()
        enabled_51 = self.profile_51.read_bytes()
        enabled_7 = self.profile_7.read_bytes()
        block_bytes = enabled_7[len(b"# 7\n"):]
        duplicate_7 = enabled_7 + block_bytes
        self.profile_7.write_bytes(duplicate_7)
        with self.assertRaises(si.ShellIntegrationError) as ctx:
            si.disable()
        self.assertTrue(_chinese(str(ctx.exception)))
        self.assertIn("重复", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), enabled_51)
        self.assertEqual(self.profile_7.read_bytes(), duplicate_7)
        with self.assertRaises(si.ShellIntegrationError):
            si.enable()
        self.profile_7.write_bytes(enabled_7)
        self.assertTrue(_chinese(si.disable()))

    def test_modified_managed_block_rejected(self):
        self.profile_51.write_bytes(b"# 51\n")
        self.profile_7.write_bytes(b"# 7\n")
        si.enable()
        enabled_51 = self.profile_51.read_bytes()
        enabled_7 = self.profile_7.read_bytes()
        tampered_7 = enabled_7.replace(
            b"$routeMindRequest.AllowAutoRedirect = $false",
            b"$routeMindRequest.AllowAutoRedirect = $true",
            1,
        )
        self.assertNotEqual(tampered_7, enabled_7)
        self.profile_7.write_bytes(tampered_7)
        with self.assertRaises(si.ShellIntegrationError) as ctx:
            si.disable()
        self.assertTrue(_chinese(str(ctx.exception)))
        self.assertIn("修改", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), enabled_51)
        self.assertEqual(self.profile_7.read_bytes(), tampered_7)
        with self.assertRaises(si.ShellIntegrationError):
            si.enable()
        self.profile_7.write_bytes(enabled_7)
        self.assertTrue(_chinese(si.disable()))

    def test_user_content_added_outside_block_is_preserved(self):
        original_51 = b"# top\r\nWrite-Output 'x'\r\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(b"# no newline")
        si.enable()
        self.profile_51.write_bytes(self.profile_51.read_bytes() + b"# added after block\r\n")
        self.profile_7.write_bytes(b"# added before\r\n" + self.profile_7.read_bytes())
        si.disable()
        self.assertEqual(
            self.profile_51.read_bytes(), original_51 + b"# added after block\r\n"
        )
        self.assertEqual(
            self.profile_7.read_bytes(), b"# added before\r\n# no newline"
        )

    def test_user_content_inserted_between_separator_and_marker_is_preserved(self):
        original_51 = b"# original without newline"
        self.profile_51.write_bytes(original_51)
        shutil.rmtree(self.documents / "PowerShell")
        si.enable()
        raw = self.profile_51.read_bytes()
        marker = raw.index(si.BLOCK_BEGIN.encode("ascii"))
        inserted = b"# inserted between separator and marker\r\n"
        self.profile_51.write_bytes(raw[:marker] + inserted + raw[marker:])

        raw_7 = self.profile_7.read_bytes()
        marker_7 = raw_7.index(si.BLOCK_BEGIN.encode("ascii"))
        inserted_7 = b"# inserted for originally absent profile\r\n"
        self.profile_7.write_bytes(raw_7[:marker_7] + inserted_7 + raw_7[marker_7:])

        si.disable()
        self.assertEqual(self.profile_51.read_bytes(), original_51 + b"\r\n" + inserted)
        self.assertEqual(
            self.profile_7.read_bytes(), codecs.BOM_UTF8 + inserted_7
        )

    def test_disable_keeps_new_commands_separate_from_unterminated_last_line(self):
        prefix = b"# last comment"
        command = b"Write-Output 'added later'\r\n"
        self.profile_51.write_bytes(prefix)
        si.enable()
        self.profile_51.write_bytes(self.profile_51.read_bytes() + command)
        si.disable()
        self.assertEqual(self.profile_51.read_bytes(), prefix + b"\r\n" + command)

    def test_rollback_on_enable_failure(self):
        original_51 = b"# 51 original\r\n"
        original_7 = b"# 7 original\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)
        real_atomic_write = si._atomic_write

        def flaky_write(path, data):
            if Path(path) == self.profile_7:
                raise OSError("simulated disk failure")
            return real_atomic_write(path, data)

        with mock.patch.object(si, "_atomic_write", side_effect=flaky_write):
            with self.assertRaises(si.ShellIntegrationError) as ctx:
                si.enable()
        self.assertTrue(_chinese(str(ctx.exception)))
        self.assertIn("已回滚", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)
        self.assertFalse((self.state_root / "state.json").exists())
        backup_dirs = list((self.state_root / "backups").iterdir())
        self.assertEqual(len(backup_dirs), 1)
        manifest = json.loads((backup_dirs[0] / "manifest.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["status"], "rolled_back")
        entries = {Path(item["path"]): item for item in manifest["profiles"]}
        self.assertEqual(
            (backup_dirs[0] / entries[self.profile_51]["backup_file"]).read_bytes(),
            original_51,
        )

    def test_rollback_failure_keeps_backup_and_reports_it(self):
        original_51 = b"# 51 original\r\n"
        original_7 = b"# 7 original\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)
        real_atomic_write = si._atomic_write

        def flaky_write(path, data):
            target = Path(path)
            if target == self.profile_7:
                raise OSError("simulated disk failure")
            if target == self.profile_51 and data == original_51:
                raise OSError("simulated rollback failure")
            return real_atomic_write(path, data)

        with mock.patch.object(si, "_atomic_write", side_effect=flaky_write):
            with self.assertRaises(si.ShellIntegrationError) as ctx:
                si.enable()
        message = str(ctx.exception)
        self.assertTrue(_chinese(message))
        self.assertIn("回滚失败", message)
        backup_dirs = list((self.state_root / "backups").iterdir())
        self.assertEqual(len(backup_dirs), 1)
        self.assertIn(str(backup_dirs[0]), message)
        self.assertEqual(self.profile_7.read_bytes(), original_7)
        self.assertNotEqual(self.profile_51.read_bytes(), original_51)
        manifest = json.loads((backup_dirs[0] / "manifest.json").read_text(encoding="utf-8"))
        self.assertEqual(manifest["status"], "rollback_failed")
        entries = {Path(item["path"]): item for item in manifest["profiles"]}
        self.assertEqual(
            (backup_dirs[0] / entries[self.profile_51]["backup_file"]).read_bytes(),
            original_51,
        )

    def test_rollback_on_disable_failure(self):
        original_51 = b"# 51\n"
        original_7 = b"# 7\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)
        si.enable()
        enabled_51 = self.profile_51.read_bytes()
        enabled_7 = self.profile_7.read_bytes()
        real_atomic_write = si._atomic_write

        def flaky_write(path, data):
            if Path(path) == self.profile_7:
                raise OSError("simulated disable failure")
            return real_atomic_write(path, data)

        with mock.patch.object(si, "_atomic_write", side_effect=flaky_write):
            with self.assertRaises(si.ShellIntegrationError) as ctx:
                si.disable()
        self.assertTrue(_chinese(str(ctx.exception)))
        self.assertIn("已回滚", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), enabled_51)
        self.assertEqual(self.profile_7.read_bytes(), enabled_7)
        state = json.loads((self.state_root / "state.json").read_text(encoding="utf-8"))
        self.assertEqual(len(state["profiles"]), 2)
        self.assertTrue(_chinese(si.disable()))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)

    def test_corrupt_state_rejected_before_profile_changes(self):
        original_51 = b"# 51\n"
        original_7 = b"# 7\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)
        self.state_root.mkdir(parents=True)
        (self.state_root / "state.json").write_text("{not valid json", encoding="utf-8")
        for operation in (si.enable, si.disable):
            with self.subTest(operation=operation.__name__):
                with self.assertRaises(si.ShellIntegrationError) as ctx:
                    operation()
                self.assertTrue(_chinese(str(ctx.exception)))
                self.assertEqual(self.profile_51.read_bytes(), original_51)
                self.assertEqual(self.profile_7.read_bytes(), original_7)

    def test_one_drive_documents_discovery(self):
        one_drive = self.root / "OneDrive"
        (one_drive / "Documents").mkdir(parents=True)
        user_profile = self.root / "UserProfile"
        (user_profile / "Documents").mkdir(parents=True)
        env = {
            "OneDrive": str(one_drive),
            "OneDriveConsumer": "",
            "OneDriveCommercial": "",
            "USERPROFILE": str(user_profile),
            "HOME": str(self.root / "Home"),
        }
        with mock.patch.object(si, "_known_documents_dir", return_value=None), mock.patch.object(
            si, "_registry_documents_dir", return_value=None
        ), mock.patch.dict(os.environ, env, clear=False), mock.patch.object(
            si, "_discover_profile_paths", self._real_discover_profile_paths
        ):
            paths = si._discover_profile_paths()
        self.assertEqual(
            paths,
            [
                one_drive / "Documents" / "WindowsPowerShell" / "profile.ps1",
                one_drive / "Documents" / "PowerShell" / "profile.ps1",
            ],
        )
        known = self.root / "KnownDocuments"
        known.mkdir()
        with mock.patch.object(si, "_known_documents_dir", return_value=known), mock.patch.object(
            si, "_discover_profile_paths", self._real_discover_profile_paths
        ):
            paths = si._discover_profile_paths()
        self.assertEqual(paths[0], known / "WindowsPowerShell" / "profile.ps1")
        self.assertEqual(paths[1], known / "PowerShell" / "profile.ps1")


class PowerShellRuntimeTests(ProfileTestCase):
    def test_real_powershell_profile_sets_proxy_and_serves_requests(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        local, proxy, helper = self.start_runtime_servers()
        helper_port = helper.server_address[1]
        local_port = local.server_address[1]
        proxy_port = proxy.server_address[1]
        self.assertNotEqual(helper_port, REAL_HELPER_PORT)
        self.assertNotEqual(proxy_port, REAL_HELPER_PORT)

        self.profile_51.write_bytes(b"# test profile 5.1\n")
        self.profile_7.write_bytes(b"# test profile 7\n")
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            self.assertTrue(_chinese(si.enable()))
        for profile in (self.profile_51, self.profile_7):
            profile_bytes = profile.read_bytes()
            self.assertIn(f"http://127.0.0.1:{helper_port}/shell-port".encode(), profile_bytes)
            self.assertNotIn(
                f"http://127.0.0.1:{REAL_HELPER_PORT}/shell-port".encode(), profile_bytes
            )

        curl_path = shutil.which("curl.exe") or shutil.which("curl")
        expected_proxy = f"http://127.0.0.1:{proxy_port}"
        existing_no_proxy = "corp.internal,10.0.0.0/8"
        env = _clean_proxy_env({"NO_PROXY": existing_no_proxy})
        for label, exe in shells:
            with self.subTest(shell=label):
                profile = self.profile_51 if "5.1" in label else self.profile_7
                curl_lines = ""
                if curl_path:
                    curl_lines = f"""
$curlLocal = & {_ps_quote(curl_path)} -sS --max-time 6 'http://127.0.0.1:{local_port}/curl-local' 2>&1
$curlLocalCode = $LASTEXITCODE
$curlRemote = & {_ps_quote(curl_path)} -sS --max-time 6 'http://example.invalid/curl' 2>&1
$curlRemoteCode = $LASTEXITCODE
Write-Output ('RM|curl-local-code=' + $curlLocalCode)
Write-Output ('RM|curl-local=' + ($curlLocal -join ' '))
Write-Output ('RM|curl-remote-code=' + $curlRemoteCode)
Write-Output ('RM|curl-remote=' + ($curlRemote -join ' '))
"""
                command = f"""
$ErrorActionPreference = 'Continue'
. {_ps_quote(profile)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|no=' + [string]$env:NO_PROXY)
Write-Output ('RM|iwr-default=' + [string]$PSDefaultParameterValues['Invoke-WebRequest:Proxy'])
Write-Output ('RM|irm-default=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:Proxy'])
try {{
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:{local_port}/direct' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|iwr-local=' + [string]$c)
}} catch {{ Write-Output ('RM|iwr-local-error=' + $_.Exception.Message) }}
try {{
    $r = Invoke-WebRequest -Uri 'http://example.invalid/proxied' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|iwr-remote=' + [string]$c)
}} catch {{ Write-Output ('RM|iwr-remote-error=' + $_.Exception.Message) }}
try {{
    $r = Invoke-RestMethod -Uri 'http://example.invalid/json' -TimeoutSec 5
    Write-Output ('RM|irm-remote=' + [string]$r.via)
}} catch {{ Write-Output ('RM|irm-remote-error=' + $_.Exception.Message) }}
try {{
    $r = Invoke-RestMethod -Uri 'http://127.0.0.1:{local_port}/json' -TimeoutSec 5
    Write-Output ('RM|irm-local=' + [string]$r.via)
}} catch {{ Write-Output ('RM|irm-local-error=' + $_.Exception.Message) }}
{curl_lines}
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                self.assertEqual(values.get("http"), expected_proxy, values)
                self.assertEqual(values.get("https"), expected_proxy, values)
                no_proxy = values.get("no", "")
                self.assertTrue(no_proxy.startswith(existing_no_proxy), no_proxy)
                for item in ("localhost", "127.0.0.1", "::1"):
                    self.assertIn(item, [part.strip() for part in no_proxy.split(",")])
                self.assertEqual(values.get("iwr-default"), expected_proxy, values)
                self.assertEqual(values.get("irm-default"), expected_proxy, values)
                self.assertEqual(values.get("iwr-local"), "local-direct", values)
                self.assertEqual(values.get("iwr-remote"), "via-proxy", values)
                self.assertEqual(values.get("irm-remote"), "proxy", values)
                self.assertEqual(values.get("irm-local"), "local", values)
                if curl_path:
                    self.assertEqual(values.get("curl-local-code"), "0", values)
                    self.assertEqual(values.get("curl-local"), "local-curl", values)
                    self.assertEqual(values.get("curl-remote-code"), "0", values)
                    self.assertEqual(values.get("curl-remote"), "via-curl-proxy", values)

        proxy_hits = list(proxy.hits)
        local_hits = list(local.hits)
        self.assertIn("/shell-port", helper.hits)
        self.assertGreaterEqual(helper.hits.count("/shell-port"), len(shells))
        self.assertNotIn("/shell-port", proxy_hits)
        self.assertNotIn("/direct", proxy_hits)
        self.assertNotIn("/curl-local", proxy_hits)
        self.assertNotIn("/json", [urlsplit(item).path for item in proxy_hits if "127.0.0.1" in item])
        self.assertGreaterEqual(local_hits.count("/direct"), len(shells))
        self.assertIn("http://example.invalid/proxied", proxy_hits)
        self.assertIn("http://example.invalid/json", proxy_hits)
        if curl_path:
            self.assertIn("http://example.invalid/curl", proxy_hits)
            self.assertGreaterEqual(local_hits.count("/curl-local"), len(shells))

    def test_real_powershell_respects_existing_deliberate_settings(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        local, proxy, helper = self.start_runtime_servers()
        helper_port = helper.server_address[1]
        self.profile_51.write_bytes(b"# existing 5.1\n")
        self.profile_7.write_bytes(b"# existing 7\n")
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            si.enable()
        env = _clean_proxy_env(
            {
                "HTTP_PROXY": "http://corp-proxy.invalid:1111",
                "HTTPS_PROXY": "http://corp-proxy.invalid:2222",
                "NO_PROXY": "corp.local,10.0.0.0/8",
            }
        )
        for label, exe in shells:
            with self.subTest(shell=label):
                profile = self.profile_51 if "5.1" in label else self.profile_7
                command = f"""
$PSDefaultParameterValues['Invoke-WebRequest:Proxy'] = 'http://existing.invalid:3333'
$PSDefaultParameterValues['Invoke-RestMethod:Proxy'] = 'http://existing.invalid:4444'
. {_ps_quote(profile)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|no=' + [string]$env:NO_PROXY)
Write-Output ('RM|iwr-default=' + [string]$PSDefaultParameterValues['Invoke-WebRequest:Proxy'])
Write-Output ('RM|irm-default=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:Proxy'])
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                self.assertEqual(values.get("http"), "http://corp-proxy.invalid:1111", values)
                self.assertEqual(values.get("https"), "http://corp-proxy.invalid:2222", values)
                self.assertTrue(
                    values.get("no", "").startswith("corp.local,10.0.0.0/8"), values
                )
                no_parts = [part.strip() for part in values.get("no", "").split(",")]
                for item in ("localhost", "127.0.0.1", "::1"):
                    self.assertIn(item, no_parts)
                self.assertEqual(
                    values.get("iwr-default"), "http://existing.invalid:3333", values
                )
                self.assertEqual(
                    values.get("irm-default"), "http://existing.invalid:4444", values
                )
        self.assertEqual(helper.hits.count("/shell-port"), len(shells))
        self.assertNotIn("/shell-port", proxy.hits)

    def test_real_powershell_session_script_copy(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        local, proxy, helper = self.start_runtime_servers()
        helper_port = helper.server_address[1]
        local_port = local.server_address[1]
        proxy_port = proxy.server_address[1]
        script_file = self.root / "copied-session-script.ps1"
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            script_file.write_text(si.session_script(), encoding="ascii", newline="\n")
        expected_proxy = f"http://127.0.0.1:{proxy_port}"
        env = _clean_proxy_env()
        for label, exe in shells:
            with self.subTest(shell=label):
                command = f"""
$ErrorActionPreference = 'Continue'
. {_ps_quote(script_file)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
try {{
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:{local_port}/direct' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|local=' + [string]$c)
}} catch {{ Write-Output ('RM|local-error=' + $_.Exception.Message) }}
try {{
    $r = Invoke-WebRequest -Uri 'http://example.invalid/proxied' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|remote=' + [string]$c)
}} catch {{ Write-Output ('RM|remote-error=' + $_.Exception.Message) }}
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                self.assertEqual(values.get("http"), expected_proxy, values)
                self.assertEqual(values.get("local"), "local-direct", values)
                self.assertEqual(values.get("remote"), "via-proxy", values)
        self.assertEqual(helper.hits.count("/shell-port"), len(shells))
        self.assertNotIn("/direct", proxy.hits)
        self.assertGreaterEqual(local.hits.count("/direct"), len(shells))

    def test_real_powershell_offline_is_graceful(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        probe.bind(("127.0.0.1", 0))
        dead_port = probe.getsockname()[1]
        probe.close()
        self.profile_51.write_bytes(b"# offline 5.1\n")
        self.profile_7.write_bytes(b"# offline 7\n")
        with mock.patch.object(si, "HELPER_PORT", dead_port):
            si.enable()
        env = _clean_proxy_env()
        for label, exe in shells:
            with self.subTest(shell=label):
                profile = self.profile_51 if "5.1" in label else self.profile_7
                command = f"""
$ErrorActionPreference = 'Continue'
. {_ps_quote(profile)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|no=' + [string]$env:NO_PROXY)
Write-Output ('RM|iwr=' + [string]$PSDefaultParameterValues.Contains('Invoke-WebRequest:Proxy'))
Write-Output ('RM|irm=' + [string]$PSDefaultParameterValues.Contains('Invoke-RestMethod:Proxy'))
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                self.assertEqual(values.get("http"), "", values)
                self.assertEqual(values.get("https"), "", values)
                self.assertEqual(values.get("no"), "", values)
                self.assertEqual(values.get("iwr"), "False", values)
                self.assertEqual(values.get("irm"), "False", values)

    def test_real_powershell_rejects_invalid_helper_responses(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        local, proxy, helper = self.start_runtime_servers()
        helper_port = helper.server_address[1]
        invalid_bodies = [
            b"65536",
            b"0",
            b"12abc",
            b"  ",
            b"\xef\xbc\x91",
            b"000000",
            b"1234567890123456789012345678901234567890",
            b" " + helper.valid_body(),
            helper.valid_body() + b"\n",
            helper.valid_body() + b";Write-Output 1",
        ]
        self.profile_51.write_bytes(b"# bad body 5.1\n")
        self.profile_7.write_bytes(b"# bad body 7\n")
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            si.enable()
        env = _clean_proxy_env()
        for label, exe in shells:
            with self.subTest(shell=label):
                helper.response_bodies = list(invalid_bodies)
                profile = self.profile_51 if "5.1" in label else self.profile_7
                command = f"""
$ErrorActionPreference = 'Continue'
for ($i = 0; $i -lt {len(invalid_bodies)}; $i++) {{
    . {_ps_quote(profile)}
    Write-Output ('RM|http-' + $i + '=' + [string]$env:HTTP_PROXY)
    Write-Output ('RM|iwr-' + $i + '=' + [string]$PSDefaultParameterValues.Contains('Invoke-WebRequest:Proxy'))
}}
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                for index in range(len(invalid_bodies)):
                    self.assertEqual(values.get(f"http-{index}"), "", values)
                    self.assertEqual(values.get(f"iwr-{index}"), "False", values)
        self.assertEqual(helper.hits.count("/shell-port"), len(invalid_bodies) * len(shells))
        self.assertEqual(proxy.hits, [])

    def test_real_powershell_requires_reachable_listener_and_no_redirects(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        local, proxy, helper = self.start_runtime_servers()
        helper_port = helper.server_address[1]
        probe = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        probe.bind(("127.0.0.1", 0))
        dead_proxy_port = probe.getsockname()[1]
        probe.close()
        helper.proxy_port = dead_proxy_port
        self.profile_51.write_bytes(b"# dead listener 5.1\n")
        self.profile_7.write_bytes(b"# dead listener 7\n")
        env = _clean_proxy_env()
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            si.enable()
            for label, exe in shells:
                with self.subTest(case="dead-listener", shell=label):
                    profile = self.profile_51 if "5.1" in label else self.profile_7
                    command = f"""
$ErrorActionPreference = 'Continue'
. {_ps_quote(profile)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|iwr=' + [string]$PSDefaultParameterValues.Contains('Invoke-WebRequest:Proxy'))
"""
                    proc = self.run_ps(exe, command, env)
                    self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                    values = self.output_map(proc.stdout)
                    self.assertEqual(values.get("http"), "", values)
                    self.assertEqual(values.get("iwr"), "False", values)

            helper.mode = "redirect"
            helper.proxy_port = proxy.server_address[1]
            for label, exe in shells:
                with self.subTest(case="redirect", shell=label):
                    profile = self.profile_51 if "5.1" in label else self.profile_7
                    command = f"""
$ErrorActionPreference = 'Continue'
. {_ps_quote(profile)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|iwr=' + [string]$PSDefaultParameterValues.Contains('Invoke-WebRequest:Proxy'))
"""
                    proc = self.run_ps(exe, command, env)
                    self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                    values = self.output_map(proc.stdout)
                    self.assertEqual(values.get("http"), "", values)
                    self.assertEqual(values.get("iwr"), "False", values)
        self.assertEqual(helper.redirected_hits, 0)
        self.assertNotIn("/redirected", helper.hits)
        self.assertEqual(proxy.hits, [])

    def test_real_powershell_profile_updates_managed_port_in_same_session(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        local, proxy, helper = self.start_runtime_servers()
        proxy2 = self.start_server(_ProxyHandler)
        helper_port = helper.server_address[1]
        proxy_port = proxy.server_address[1]
        proxy2_port = proxy2.server_address[1]
        self.assertNotEqual(proxy_port, proxy2_port)
        helper.proxy_port = proxy2_port
        self.profile_51.write_bytes(b"# port change 5.1\n")
        self.profile_7.write_bytes(b"# port change 7\n")
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            self.assertTrue(_chinese(si.enable()))
        expected1 = f"http://127.0.0.1:{proxy_port}"
        expected2 = f"http://127.0.0.1:{proxy2_port}"
        existing_no_proxy = "corp.internal,10.0.0.0/8"
        env = _clean_proxy_env({"NO_PROXY": existing_no_proxy})
        for label, exe in shells:
            with self.subTest(shell=label):
                helper.response_bodies = [
                    str(proxy_port).encode("ascii"),
                    str(proxy2_port).encode("ascii"),
                ]
                profile = self.profile_51 if "5.1" in label else self.profile_7
                command = f"""
$ErrorActionPreference = 'Continue'
. {_ps_quote(profile)}
Write-Output ('RM|http1=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https1=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|no1=' + [string]$env:NO_PROXY)
Write-Output ('RM|iwr1=' + [string]$PSDefaultParameterValues['Invoke-WebRequest:Proxy'])
Write-Output ('RM|irm1=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:Proxy'])
try {{
    $r = Invoke-WebRequest -Uri 'http://example.invalid/first' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|body1=' + [string]$c)
}} catch {{ Write-Output ('RM|body1-error=' + $_.Exception.Message) }}
. {_ps_quote(profile)}
Write-Output ('RM|http2=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https2=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|no2=' + [string]$env:NO_PROXY)
Write-Output ('RM|iwr2=' + [string]$PSDefaultParameterValues['Invoke-WebRequest:Proxy'])
Write-Output ('RM|irm2=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:Proxy'])
try {{
    $r = Invoke-WebRequest -Uri 'http://example.invalid/second' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|body2=' + [string]$c)
}} catch {{ Write-Output ('RM|body2-error=' + $_.Exception.Message) }}
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                for key, expected in (
                    ("http1", expected1),
                    ("https1", expected1),
                    ("iwr1", expected1),
                    ("irm1", expected1),
                    ("http2", expected2),
                    ("https2", expected2),
                    ("iwr2", expected2),
                    ("irm2", expected2),
                ):
                    self.assertEqual(values.get(key), expected, values)
                self.assertEqual(values.get("body1"), "via-proxy", values)
                self.assertEqual(values.get("body2"), "via-proxy", values)
                for key in ("no1", "no2"):
                    no_proxy = values.get(key, "")
                    self.assertTrue(no_proxy.startswith(existing_no_proxy), no_proxy)
                    parts = [part.strip() for part in no_proxy.split(",")]
                    for item in ("localhost", "127.0.0.1", "::1"):
                        self.assertEqual(parts.count(item), 1, parts)
                self.assertEqual(helper.response_bodies, [])
        self.assertEqual(helper.hits.count("/shell-port"), 2 * len(shells))
        self.assertEqual(proxy.hits.count("http://example.invalid/first"), len(shells))
        self.assertNotIn("http://example.invalid/second", proxy.hits)
        self.assertEqual(proxy2.hits.count("http://example.invalid/second"), len(shells))
        self.assertNotIn("http://example.invalid/first", proxy2.hits)
        self.assertEqual(local.hits, [])

    def test_real_powershell_port_change_preserves_user_modified_settings(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        _, proxy, helper = self.start_runtime_servers()
        proxy2 = self.start_server(_ProxyHandler)
        helper_port = helper.server_address[1]
        proxy_port = proxy.server_address[1]
        proxy2_port = proxy2.server_address[1]
        self.profile_51.write_bytes(b"# preserve on port change 5.1\n")
        self.profile_7.write_bytes(b"# preserve on port change 7\n")
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            si.enable()
        expected2 = f"http://127.0.0.1:{proxy2_port}"
        env = _clean_proxy_env()
        for label, exe in shells:
            with self.subTest(shell=label):
                helper.response_bodies = [
                    str(proxy_port).encode("ascii"),
                    str(proxy2_port).encode("ascii"),
                ]
                profile = self.profile_51 if "5.1" in label else self.profile_7
                command = f"""
$ErrorActionPreference = 'Continue'
. {_ps_quote(profile)}
$env:HTTP_PROXY = 'http://user.invalid:5555'
$PSDefaultParameterValues['Invoke-WebRequest:Proxy'] = 'http://user.invalid:6666'
. {_ps_quote(profile)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|iwr=' + [string]$PSDefaultParameterValues['Invoke-WebRequest:Proxy'])
Write-Output ('RM|irm=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:Proxy'])
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                self.assertEqual(values.get("http"), "http://user.invalid:5555", values)
                self.assertEqual(values.get("https"), expected2, values)
                self.assertEqual(values.get("iwr"), "http://user.invalid:6666", values)
                self.assertEqual(values.get("irm"), expected2, values)
                self.assertEqual(helper.response_bodies, [])
        self.assertEqual(helper.hits.count("/shell-port"), 2 * len(shells))
        self.assertEqual(proxy.hits, [])
        self.assertEqual(proxy2.hits, [])

    def test_real_powershell_profile_survives_strict_mode_and_missing_defaults(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        _, proxy, helper = self.start_runtime_servers()
        helper_port = helper.server_address[1]
        proxy_port = proxy.server_address[1]
        self.profile_51.write_bytes(b"# strict mode 5.1\n")
        self.profile_7.write_bytes(b"# strict mode 7\n")
        with mock.patch.object(si, "HELPER_PORT", helper_port):
            si.enable()
        expected_proxy = f"http://127.0.0.1:{proxy_port}"
        env = _clean_proxy_env()
        for label, exe in shells:
            with self.subTest(shell=label):
                profile = self.profile_51 if "5.1" in label else self.profile_7
                command = f"""
$ErrorActionPreference = 'Continue'
Set-StrictMode -Version Latest
Remove-Variable -Name PSDefaultParameterValues -Scope Global -ErrorAction SilentlyContinue
. {_ps_quote(profile)}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|iwr=' + [string]$PSDefaultParameterValues['Invoke-WebRequest:Proxy'])
Write-Output ('RM|irm=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:Proxy'])
"""
                proc = self.run_ps(exe, command, env)
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                self.assertEqual(values.get("http"), expected_proxy, values)
                self.assertEqual(values.get("https"), expected_proxy, values)
                self.assertEqual(values.get("iwr"), expected_proxy, values)
                self.assertEqual(values.get("irm"), expected_proxy, values)
        self.assertEqual(helper.hits.count("/shell-port"), len(shells))

    def test_real_powershell_manual_script_works_under_restricted_policy(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        local, proxy, helper = self.start_runtime_servers()
        proxy_port = proxy.server_address[1]
        local_port = local.server_address[1]
        script = si.session_script_for_port(proxy_port)
        expected_proxy = f"http://127.0.0.1:{proxy_port}"
        existing_no_proxy = "corp.internal,10.0.0.0/8"
        env = _clean_proxy_env({"NO_PROXY": existing_no_proxy})
        for label, exe in shells:
            with self.subTest(shell=label):
                command = f"""
$ErrorActionPreference = 'Continue'
{script}
Write-Output ('RM|http=' + [string]$env:HTTP_PROXY)
Write-Output ('RM|https=' + [string]$env:HTTPS_PROXY)
Write-Output ('RM|no=' + [string]$env:NO_PROXY)
Write-Output ('RM|iwr-default=' + [string]$PSDefaultParameterValues['Invoke-WebRequest:Proxy'])
Write-Output ('RM|irm-default=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:Proxy'])
try {{
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:{local_port}/direct' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|local=' + [string]$c)
}} catch {{ Write-Output ('RM|local-error=' + $_.Exception.Message) }}
try {{
    $r = Invoke-WebRequest -Uri 'http://example.invalid/manual' -TimeoutSec 5 -UseBasicParsing
    $c = $r.Content
    if ($c -is [byte[]]) {{ $c = [System.Text.Encoding]::UTF8.GetString($c) }}
    Write-Output ('RM|remote=' + [string]$c)
}} catch {{ Write-Output ('RM|remote-error=' + $_.Exception.Message) }}
"""
                proc = self.run_ps(exe, command, env, execution_policy="Restricted")
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(proc.stderr.strip(), "", f"{label}: {proc.stderr}")
                values = self.output_map(proc.stdout)
                self.assertEqual(values.get("http"), expected_proxy, values)
                self.assertEqual(values.get("https"), expected_proxy, values)
                self.assertTrue(values.get("no", "").startswith(existing_no_proxy), values)
                no_parts = [part.strip() for part in values.get("no", "").split(",")]
                for item in ("localhost", "127.0.0.1", "::1"):
                    self.assertIn(item, no_parts)
                self.assertEqual(values.get("iwr-default"), expected_proxy, values)
                self.assertEqual(values.get("irm-default"), expected_proxy, values)
                self.assertEqual(values.get("local"), "local-direct", values)
                self.assertEqual(values.get("remote"), "via-proxy", values)
        self.assertEqual(helper.hits, [])
        self.assertEqual(proxy.hits.count("http://example.invalid/manual"), len(shells))
        self.assertNotIn("http://127.0.0.1:%d/direct" % local_port, proxy.hits)
        self.assertEqual(local.hits.count("/direct"), len(shells))

    def test_real_powershell_manual_script_respects_wildcards_and_noproxy(self):
        shells = _available_shells()
        if not shells:
            self.skipTest("No Windows PowerShell or PowerShell 7 executable available")
        proxy = self.start_server(_ProxyHandler)
        script = si.session_script_for_port(proxy.server_address[1])
        env = _clean_proxy_env({"NO_PROXY": "*"})
        for label, exe in shells:
            with self.subTest(shell=label):
                command = f"""
$ErrorActionPreference = 'Stop'
$PSDefaultParameterValues['Invoke-Web*:Proxy'] = 'http://user.invalid:1234'
$PSDefaultParameterValues['Invoke-RestMethod:NoProxy'] = $true
{script}
Write-Output ('RM|no=' + [string]$env:NO_PROXY)
Write-Output ('RM|iwr=' + [string]$PSDefaultParameterValues.Contains('Invoke-WebRequest:Proxy'))
Write-Output ('RM|irm=' + [string]$PSDefaultParameterValues.Contains('Invoke-RestMethod:Proxy'))
Write-Output ('RM|wild=' + [string]$PSDefaultParameterValues['Invoke-Web*:Proxy'])
Write-Output ('RM|off=' + [string]$PSDefaultParameterValues['Invoke-RestMethod:NoProxy'])
"""
                proc = self.run_ps(exe, command, env, execution_policy='Restricted')
                self.assertEqual(proc.returncode, 0, f"{label}: {proc.stderr}")
                self.assertEqual(self.output_map(proc.stdout), {
                    'no': '*', 'iwr': 'False', 'irm': 'False',
                    'wild': 'http://user.invalid:1234', 'off': 'True',
                })


class StrategyFlowTests(ProfileTestCase):
    def setUp(self):
        super().setUp()
        self._strategy_apply_patch.stop()
        self._strategy_restore_patch.stop()
        self.helper = self.start_server(_HelperHandler)
        self.helper.proxy_port = 17890
        self.helper.mode = "ok"
        self.helper.response_bodies = []
        self.helper.redirected_hits = 0
        self.helper.strategy_mode = "ok"
        self.helper.strategy_applied = False
        self.helper.strategy_apply_changes = 0
        self.helper.strategy_restored = 0
        self.helper.abort_strategy_responses = 0
        self.helper.valid_body = lambda: str(self.helper.proxy_port).encode("ascii")
        self._helper_port_patch = mock.patch.object(
            si, "HELPER_PORT", self.helper.server_address[1]
        )
        self._helper_port_patch.start()
        self.addCleanup(self._helper_port_patch.stop)

    def test_enable_applies_strategy_and_repeat_keeps_original_snapshot(self):
        original_51 = b"# original 51\n"
        original_7 = b"# original 7\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)

        si.enable()
        self.assertTrue(self.helper.strategy_applied)
        self.assertEqual(self.helper.strategy_apply_changes, 1)
        enabled_51 = self.profile_51.read_bytes()
        enabled_7 = self.profile_7.read_bytes()

        si.enable()
        self.assertEqual(self.profile_51.read_bytes(), enabled_51)
        self.assertEqual(self.profile_7.read_bytes(), enabled_7)
        self.assertGreaterEqual(self.helper.hits.count("/strategy/apply"), 2)
        self.assertEqual(self.helper.strategy_apply_changes, 1)

        si.disable()
        self.assertFalse(self.helper.strategy_applied)
        self.assertEqual(self.helper.strategy_restored, 1)
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)

    def test_strategy_request_retries_after_transient_connection_abort(self):
        original_51 = b"# original 51\n"
        original_7 = b"# original 7\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)

        self.helper.abort_strategy_responses = 1
        si.enable()
        self.assertTrue(self.helper.strategy_applied)
        self.assertEqual(self.helper.strategy_apply_changes, 1)
        self.assertGreaterEqual(self.helper.hits.count("/strategy/apply"), 2)

        self.helper.abort_strategy_responses = 1
        si.disable()
        self.assertFalse(self.helper.strategy_applied)
        self.assertEqual(self.helper.strategy_restored, 1)
        self.assertEqual(self.helper.hits.count("/strategy/restore"), 2)
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)

    def test_strategy_api_failure_leaves_profiles_untouched(self):
        original_51 = b"# original 51\n"
        original_7 = b"# original 7\n"
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(original_7)
        self.helper.strategy_mode = "strategy-fail"

        with self.assertRaises(si.ShellIntegrationError) as ctx:
            si.enable()
        self.assertIn("策略接口失败", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), original_7)
        self.assertFalse((self.state_root / "backups").exists())

    def test_profile_failure_restores_strategy(self):
        original_51 = b"# original 51\n"
        signed_7 = (
            b"# SIG # Begin signature block\r\n"
            b"# AAAA\r\n"
            b"# SIG # End signature block\r\n"
        )
        self.profile_51.write_bytes(original_51)
        self.profile_7.write_bytes(signed_7)

        with self.assertRaises(si.ShellIntegrationError):
            si.enable()
        self.assertFalse(self.helper.strategy_applied)
        self.assertEqual(self.helper.strategy_restored, 1)
        self.assertEqual(self.profile_51.read_bytes(), original_51)
        self.assertEqual(self.profile_7.read_bytes(), signed_7)

    def test_restore_failure_keeps_profile_enabled_for_retry(self):
        self.profile_51.write_bytes(b"# original 51\n")
        self.profile_7.write_bytes(b"# original 7\n")
        si.enable()
        enabled_51 = self.profile_51.read_bytes()
        enabled_7 = self.profile_7.read_bytes()
        self.helper.strategy_mode = "restore-fail"

        with self.assertRaises(si.ShellIntegrationError) as ctx:
            si.disable()
        self.assertIn("策略接口失败", str(ctx.exception))
        self.assertEqual(self.profile_51.read_bytes(), enabled_51)
        self.assertEqual(self.profile_7.read_bytes(), enabled_7)
        self.assertTrue(self.helper.strategy_applied)

        self.helper.strategy_mode = "ok"
        si.disable()
        self.assertFalse(self.helper.strategy_applied)

    def test_strategy_status_reports_applied_groups(self):
        self.helper.strategy_applied = True
        status = si.strategy_status()
        self.assertTrue(status["applied"])
        self.assertEqual(status["web"]["name"], "RouteMind-Web")
        self.assertEqual(status["idm"]["name"], "RouteMind-IDM")

    def test_strategy_requests_allow_multi_site_probe_time(self):
        self.assertGreater(si.STRATEGY_REQUEST_TIMEOUT, 3.0)


if __name__ == "__main__":
    unittest.main(verbosity=2)
