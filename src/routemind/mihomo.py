"""Mihomo / Clash Party read-only local adapter with dual-mode transport (ADR-001).

Supports:
1. Windows Named Pipe (`\\\\.\\pipe\\MihomoParty\\mihomo-*`) — Clash Party 2.0.4+ default.
2. Unix Domain Socket (`/tmp/mihomo-party-*.sock`) — macOS / Linux Clash Party default.
3. Loopback HTTP (`http://127.0.0.1:9090` / `http://[::1]:9090`) — explicit external-controller.

Security:
- Strictly read-only (`GET` only) in this module.
- Refuses non-loopback TCP hosts unless explicitly overridden (never enabled by default).
- Never logs or serializes Bearer secrets.
"""

from __future__ import annotations

import glob
import http.client
import io
import ipaddress
import json
import os
import socket
import sys
import urllib.parse
from dataclasses import dataclass
from pathlib import Path
from typing import Any


class MihomoTransportError(RuntimeError):
    """Raised when local Mihomo Controller communication fails."""


class MihomoSecurityError(ValueError):
    """Raised when a configured Controller endpoint violates loopback safety rules."""


@dataclass(frozen=True, slots=True)
class ControllerEndpoint:
    """Validated local Mihomo Controller connection target."""

    kind: str  # "named_pipe" | "unix_socket" | "http_loopback"
    target: str
    secret: str = ""

    def __repr__(self) -> str:
        # Never leak `secret` in repr/logs
        has_secret = bool(self.secret)
        return f"ControllerEndpoint(kind={self.kind!r}, target={self.target!r}, auth={has_secret})"


def validate_loopback_http_url(raw_url: str) -> str:
    """Ensure an HTTP controller URL strictly targets localhost / 127.0.0.0/8 / ::1."""
    parsed = urllib.parse.urlparse(raw_url)
    if parsed.scheme not in {"http", "https"}:
        raise MihomoSecurityError(f"Unsupported controller URL scheme: {parsed.scheme!r}")
    if not parsed.hostname:
        raise MihomoSecurityError("Controller URL is missing hostname.")

    host = parsed.hostname.strip().lower()
    if host != "localhost":
        try:
            ip = ipaddress.ip_address(host)
        except ValueError as exc:
            raise MihomoSecurityError(
                f"Refusing non-IP/non-localhost controller host {host!r} (loopback only)."
            ) from exc
        if not ip.is_loopback:
            raise MihomoSecurityError(
                f"Refusing non-loopback controller address {host!r} (ADR-001 safety constraint)."
            )

    if parsed.username or parsed.password:
        raise MihomoSecurityError("Credentials must not be embedded in controller URL.")

    port_part = f":{parsed.port}" if parsed.port else ""
    host_fmt = f"[{host}]" if ":" in host and not host.startswith("[") else host
    return f"{parsed.scheme}://{host_fmt}{port_part}"


def discover_clash_party_ipc_candidates() -> list[ControllerEndpoint]:
    """Auto-discover Clash Party Named Pipes (Windows) or Unix Sockets (POSIX)."""
    candidates: list[ControllerEndpoint] = []

    if sys.platform == "win32":
        # Windows exposes named pipes via \\.\pipe\ directory listing
        try:
            pipe_names = os.listdir(r"\\.\pipe")
        except OSError:
            pipe_names = []

        # Clash Party creates pipes named `MihomoParty\mihomo-{admin|user}-<session>-<pid>`
        matched = [
            name
            for name in pipe_names
            if "mihomoparty" in name.lower() or name.lower().startswith("mihomo-")
        ]
        # Prefer admin pipe if TUN/elevated core is active, then sort most recent
        matched.sort(key=lambda n: (0 if "admin" in n.lower() else 1, n))
        for name in matched:
            full_pipe = rf"\\.\pipe\{name}"
            candidates.append(ControllerEndpoint(kind="named_pipe", target=full_pipe))
    else:
        for sock_path in sorted(glob.glob("/tmp/mihomo-party-*.sock")):
            if Path(sock_path).exists():
                candidates.append(ControllerEndpoint(kind="unix_socket", target=sock_path))

    return candidates


class _UnixSocketHTTPConnection(http.client.HTTPConnection):
    """HTTP/1.1 connection over a POSIX Unix Domain Socket."""

    def __init__(self, socket_path: str, timeout: float = 5.0) -> None:
        super().__init__("localhost", timeout=timeout)
        self._socket_path = socket_path

    def connect(self) -> None:
        sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        sock.settimeout(self.timeout)
        sock.connect(self._socket_path)
        self.sock = sock


class _WindowsNamedPipeFileSocket:
    """Win32 `CreateFileW` / `ReadFile` / `WriteFile` socket-like wrapper for `http.client`.

    Avoids `os.open()` / `open(fd, ...)` on Windows Named Pipes because `http.client`
    closes the `makefile()` buffered stream before reading the body or closing the socket,
    and bidirectional Win32 pipe handles behave most reliably via Win32 kernel32 I/O.
    """

    def __init__(self, pipe_path: str) -> None:
        import ctypes
        from ctypes import wintypes

        kernel32 = ctypes.WinDLL("kernel32", use_last_error=True)
        generic_read_write = 0x80000000 | 0x40000000  # GENERIC_READ | GENERIC_WRITE
        open_existing = 3  # OPEN_EXISTING
        invalid_handle = wintypes.HANDLE(-1).value

        kernel32.CreateFileW.argtypes = [
            wintypes.LPCWSTR,
            wintypes.DWORD,
            wintypes.DWORD,
            wintypes.LPVOID,
            wintypes.DWORD,
            wintypes.DWORD,
            wintypes.HANDLE,
        ]
        kernel32.CreateFileW.restype = wintypes.HANDLE

        # Wait briefly if all pipe instances are busy
        kernel32.WaitNamedPipeW.argtypes = [wintypes.LPCWSTR, wintypes.DWORD]
        kernel32.WaitNamedPipeW.restype = wintypes.BOOL

        handle = kernel32.CreateFileW(
            pipe_path, generic_read_write, 0, None, open_existing, 0, None
        )
        if handle == invalid_handle:
            err = ctypes.get_last_error()
            if err == 231:  # ERROR_PIPE_BUSY
                kernel32.WaitNamedPipeW(pipe_path, 2000)
                handle = kernel32.CreateFileW(
                    pipe_path, generic_read_write, 0, None, open_existing, 0, None
                )
            if handle == invalid_handle:
                err = ctypes.get_last_error()
                raise OSError(err, f"CreateFileW failed on pipe (WinError {err})")

        self._kernel32 = kernel32
        self._handle: int | None = int(handle)

    def sendall(self, data: bytes | memoryview) -> None:
        import ctypes
        from ctypes import wintypes

        if self._handle is None:
            raise OSError("Named pipe handle is closed")
        raw = bytes(data)
        total = len(raw)
        offset = 0
        written = wintypes.DWORD(0)
        while offset < total:
            chunk = raw[offset:]
            ok = self._kernel32.WriteFile(
                wintypes.HANDLE(self._handle),
                chunk,
                wintypes.DWORD(len(chunk)),
                ctypes.byref(written),
                None,
            )
            if not ok:
                err = ctypes.get_last_error()
                raise OSError(err, f"WriteFile on named pipe failed (WinError {err})")
            offset += written.value

    def recv_into(self, buffer: bytearray | memoryview, nbytes: int = 0) -> int:
        import ctypes
        from ctypes import wintypes

        if self._handle is None:
            return 0
        size = nbytes if nbytes > 0 else len(buffer)
        buf = (ctypes.c_char * size)()
        read_bytes = wintypes.DWORD(0)
        ok = self._kernel32.ReadFile(
            wintypes.HANDLE(self._handle),
            buf,
            wintypes.DWORD(size),
            ctypes.byref(read_bytes),
            None,
        )
        if not ok:
            err = ctypes.get_last_error()
            # ERROR_BROKEN_PIPE (109) or ERROR_HANDLE_EOF (38) means clean EOF
            if err in {109, 38}:
                return 0
            raise OSError(err, f"ReadFile on named pipe failed (WinError {err})")
        n = int(read_bytes.value)
        if n > 0:
            buffer[:n] = buf.raw[:n]
        return n

    def makefile(self, mode: str = "rb", buffering: int = -1) -> Any:
        if "r" not in mode:
            raise ValueError(f"Unsupported makefile mode: {mode!r}")
        raw_reader = _PipeRawIO(self)
        buf_size = buffering if buffering > 0 else io.DEFAULT_BUFFER_SIZE
        return io.BufferedReader(raw_reader, buffer_size=buf_size)

    def close(self) -> None:
        from ctypes import wintypes

        if self._handle is not None:
            handle = self._handle
            self._handle = None
            self._kernel32.CloseHandle(wintypes.HANDLE(handle))


class _PipeRawIO(io.RawIOBase):
    """`io.RawIOBase` adapter reading from `_WindowsNamedPipeFileSocket` without closing handle."""

    def __init__(self, pipe_sock: _WindowsNamedPipeFileSocket) -> None:
        super().__init__()
        self._pipe_sock = pipe_sock

    def readable(self) -> bool:
        return True

    def readinto(self, b: Any) -> int:
        if self.closed:
            raise ValueError("I/O operation on closed stream.")
        mv = memoryview(b).cast("B")
        return self._pipe_sock.recv_into(mv, len(mv))


class _WindowsNamedPipeHTTPConnection(http.client.HTTPConnection):
    """HTTP/1.1 connection over a Windows Named Pipe (`\\\\.\\pipe\\...`)."""

    def __init__(self, pipe_path: str, timeout: float = 5.0) -> None:
        super().__init__("localhost", timeout=timeout)
        self._pipe_path = pipe_path

    def connect(self) -> None:
        try:
            self.sock = _WindowsNamedPipeFileSocket(self._pipe_path)  # type: ignore[assignment]
        except OSError as exc:
            raise MihomoTransportError(
                f"Cannot open Windows Named Pipe: {exc.strerror or exc}"
            ) from exc


@dataclass(frozen=True, slots=True)
class ReadOnlyResponse:
    """Parsed JSON response from a read-only Mihomo API call."""

    status_code: int
    data: Any


class MihomoReadOnlyClient:
    """Strictly read-only (`GET`-only) client for Mihomo External Controller."""

    def __init__(self, endpoint: ControllerEndpoint, timeout_sec: float = 5.0) -> None:
        if endpoint.kind == "http_loopback":
            validated = validate_loopback_http_url(endpoint.target)
            endpoint = ControllerEndpoint(
                kind="http_loopback",
                target=validated,
                secret=endpoint.secret,
            )
        self._endpoint = endpoint
        self._timeout = timeout_sec

    @property
    def endpoint(self) -> ControllerEndpoint:
        return self._endpoint

    def get_json(
        self,
        path: str,
        params: dict[str, str | int] | None = None,
    ) -> ReadOnlyResponse:
        """Perform an authenticated read-only `GET` request and decode JSON."""
        if not path.startswith("/"):
            raise ValueError(f"API path must start with '/': {path!r}")

        query = f"?{urllib.parse.urlencode(params)}" if params else ""
        request_uri = f"{path}{query}"

        headers: dict[str, str] = {
            "Accept": "application/json",
            "Connection": "close",
            "User-Agent": "ALAXEE-RouteMind/0.1 (ReadOnly)",
        }
        if self._endpoint.secret:
            headers["Authorization"] = f"Bearer {self._endpoint.secret}"

        conn = self._open_connection()
        try:
            conn.request("GET", request_uri, headers=headers)
            resp = conn.getresponse()
            raw_body = resp.read()
            status = resp.status
        except MihomoTransportError:
            raise
        except Exception as exc:
            raise MihomoTransportError(f"Controller GET {path} failed: {exc}") from exc
        finally:
            conn.close()

        if not raw_body:
            return ReadOnlyResponse(status_code=status, data=None)

        try:
            decoded = json.loads(raw_body.decode("utf-8"))
        except (UnicodeDecodeError, json.JSONDecodeError) as exc:
            raise MihomoTransportError(
                f"Invalid JSON from Controller {path} (HTTP {status})"
            ) from exc

        return ReadOnlyResponse(status_code=status, data=decoded)

    def _open_connection(self) -> http.client.HTTPConnection:
        if self._endpoint.kind == "named_pipe":
            return _WindowsNamedPipeHTTPConnection(self._endpoint.target, timeout=self._timeout)
        if self._endpoint.kind == "unix_socket":
            return _UnixSocketHTTPConnection(self._endpoint.target, timeout=self._timeout)
        if self._endpoint.kind == "http_loopback":
            parsed = urllib.parse.urlparse(self._endpoint.target)
            if parsed.scheme == "https":
                return http.client.HTTPSConnection(
                    parsed.hostname or "127.0.0.1",
                    parsed.port or 443,
                    timeout=self._timeout,
                )
            return http.client.HTTPConnection(
                parsed.hostname or "127.0.0.1",
                parsed.port or 80,
                timeout=self._timeout,
            )
        raise MihomoSecurityError(f"Unknown endpoint kind: {self._endpoint.kind!r}")

    # --- High-level read-only queries ---

    def get_version(self) -> dict[str, Any]:
        resp = self.get_json("/version")
        self._require_ok(resp, "/version")
        return dict(resp.data or {})

    def get_configs(self) -> dict[str, Any]:
        resp = self.get_json("/configs")
        self._require_ok(resp, "/configs")
        return dict(resp.data or {})

    def get_proxies(self) -> dict[str, Any]:
        resp = self.get_json("/proxies")
        self._require_ok(resp, "/proxies")
        payload = resp.data or {}
        return dict(payload.get("proxies") or {})

    def get_rules_summary(self) -> list[dict[str, Any]]:
        resp = self.get_json("/rules")
        if resp.status_code != 200 or not isinstance(resp.data, dict):
            return []
        rules = resp.data.get("rules")
        return list(rules) if isinstance(rules, list) else []

    def get_connections_snapshot(self) -> dict[str, Any]:
        resp = self.get_json("/connections")
        if resp.status_code != 200 or not isinstance(resp.data, dict):
            return {}
        return dict(resp.data)

    def probe_smart_weights_capability(
        self, smart_group_names: list[str]
    ) -> dict[str, Any]:
        """Non-destructively probe whether Smart Core weight endpoints are exposed."""
        global_resp = self.get_json("/group/weights")
        group_probes: dict[str, dict[str, Any]] = {}
        for idx, group_name in enumerate(smart_group_names[:5]):
            encoded = urllib.parse.quote(group_name, safe="")
            g_resp = self.get_json(f"/group/{encoded}/weights")
            weights_list = (
                g_resp.data.get("weights")
                if isinstance(g_resp.data, dict)
                else None
            )
            group_probes[f"smart_group_{idx + 1}"] = {
                "http_status": g_resp.status_code,
                "has_weights": isinstance(weights_list, list) and len(weights_list) > 0,
                "ranked_node_count": len(weights_list) if isinstance(weights_list, list) else 0,
            }

        return {
            "global_weights_endpoint_status": global_resp.status_code,
            "supported": global_resp.status_code in {200, 503}
            or any(p["http_status"] == 200 for p in group_probes.values()),
            "smart_groups_checked": group_probes,
        }

    def measure_proxy_delay(
        self,
        proxy_name: str,
        *,
        test_url: str = "https://cp.cloudflare.com/generate_204",
        timeout_ms: int = 5000,
    ) -> tuple[bool, float | None, str | None]:
        """Run a read-only URLTest delay check via `GET /proxies/{name}/delay`.

        Returns `(success, delay_ms, failure_code)` without changing any group selection.
        """
        encoded = urllib.parse.quote(proxy_name, safe="")
        try:
            resp = self.get_json(
                f"/proxies/{encoded}/delay",
                params={"url": test_url, "timeout": timeout_ms},
            )
        except MihomoTransportError as exc:
            msg = str(exc).lower()
            code = "controller_timeout" if "timed out" in msg else "controller_error"
            return False, None, code

        if resp.status_code == 200 and isinstance(resp.data, dict):
            raw_delay = resp.data.get("delay")
            if isinstance(raw_delay, (int, float)) and raw_delay > 0:
                return True, float(raw_delay), None
            return False, None, "zero_delay"
        if resp.status_code == 504:
            return False, None, "probe_timeout"
        if resp.status_code == 503:
            return False, None, "proxy_unavailable"
        if resp.status_code == 404:
            return False, None, "proxy_not_found"
        return False, None, f"http_{resp.status_code}"

    @staticmethod
    def _require_ok(resp: ReadOnlyResponse, path: str) -> None:
        if resp.status_code == 401:
            raise MihomoTransportError(
                f"Controller authentication failed on {path} (HTTP 401). Provide valid secret."
            )
        if resp.status_code != 200:
            raise MihomoTransportError(
                f"Controller returned HTTP {resp.status_code} for {path}."
            )
