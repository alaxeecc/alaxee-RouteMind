"""Opt-in PowerShell profile proxy integration for RouteMind 26.13.

The module only changes files when ``enable()`` or ``disable()`` is called.
The managed profile block is ASCII PowerShell, clearly delimited, and is
removed byte-for-byte by ``disable()``.  All failures are reported as
``ShellIntegrationError`` with a Chinese message.
"""

from __future__ import annotations

import codecs
import copy
import hashlib
import http.client
import json
import os
import re
import tempfile
import time
import uuid
from dataclasses import dataclass
from datetime import datetime, timezone
from pathlib import Path
from typing import Any


HELPER_PORT = 47891
STRATEGY_REQUEST_TIMEOUT = 90.0
STRATEGY_REQUEST_RETRIES = 1
STRATEGY_REQUEST_RETRY_DELAY = 0.05
_TRANSIENT_STRATEGY_ERRORS = (
    ConnectionAbortedError,
    ConnectionRefusedError,
    ConnectionResetError,
    BrokenPipeError,
    http.client.BadStatusLine,
    http.client.IncompleteRead,
    http.client.RemoteDisconnected,
)

BLOCK_BEGIN = "# >>> RouteMind 26.13 PowerShell proxy (managed block) >>>"
BLOCK_END = "# <<< RouteMind 26.13 PowerShell proxy (managed block) <<<"
_PREVIOUS_BLOCK_BEGIN = "# >>> RouteMind 26.6 PowerShell proxy (managed block) >>>"
_PREVIOUS_BLOCK_END = "# <<< RouteMind 26.6 PowerShell proxy (managed block) <<<"
_LEGACY_BLOCK_BEGIN = "# >>> RouteMind 26.4 PowerShell proxy (managed block) >>>"
_LEGACY_BLOCK_END = "# <<< RouteMind 26.4 PowerShell proxy (managed block) <<<"
_BLOCK_COMMENT = (
    "# Managed by RouteMind 26.13. Do not edit inside this block; "
    "use RouteMind to disable it."
)
_SIGNATURE_RE = re.compile(
    r"(?im)^\s*#\s*SIG\s*#\s*(?:Begin|End)\s+signature\s+block\s*$"
)
_PROFILE_MARKER_PREFIXES = (
    "# >>> RouteMind 26.13",
    "# <<< RouteMind 26.13",
	_PREVIOUS_BLOCK_BEGIN,
	_PREVIOUS_BLOCK_END,
    _LEGACY_BLOCK_BEGIN,
    _LEGACY_BLOCK_END,
)
_STATE_VERSION = 1
_DEFAULT_EOL = "\r\n"


class ShellIntegrationError(RuntimeError):
    """Raised when RouteMind cannot safely inspect or update a profile."""


@dataclass(frozen=True)
class _EncodingInfo:
    codec: str
    bom: bytes


@dataclass(frozen=True)
class _FoundBlock:
    start: int
    end: int
    marker_start: int
    normalized: str
    digest: str


@dataclass
class _Plan:
    path: Path
    existed: bool
    original: bytes
    new_bytes: bytes | None
    info: _EncodingInfo
    existed_before_enable: bool = False
    block_digest: str = ""
    created_dirs: list[Path] | None = None


_SESSION_FETCH_TEMPLATE = r"""    $routeMindHelperUrl = '@ROUTEMIND_HELPER_URL@'
    $routeMindPort = $null
    $routeMindResponse = $null
    try {
        $routeMindRequest = [System.Net.WebRequest]::Create($routeMindHelperUrl)
        $routeMindRequest.Method = 'GET'
        $routeMindRequest.Proxy = $null
        $routeMindRequest.AllowAutoRedirect = $false
        $routeMindRequest.Timeout = 900
        $routeMindRequest.ReadWriteTimeout = 900
        $routeMindRequest.KeepAlive = $false
        $routeMindRequest.AutomaticDecompression = [System.Net.DecompressionMethods]::None
        $routeMindResponse = $routeMindRequest.GetResponse()
        if ([int]$routeMindResponse.StatusCode -ne 200) { return }
        $length = $routeMindResponse.ContentLength
        if ($length -gt 5 -or $length -eq 0) { return }
        $stream = $routeMindResponse.GetResponseStream()
        $routeMindPort = 0
        $digits = 0
        while (($octet = $stream.ReadByte()) -ne -1) {
            if ($digits -ge 5 -or $octet -lt 48 -or $octet -gt 57) { return }
            $routeMindPort = 10 * $routeMindPort + $octet - 48
            $digits++
        }
        if ($length -ge 0 -and $digits -ne $length) { return }
        if ($routeMindPort -lt 1 -or $routeMindPort -gt 65535) { return }
    } catch {
        return
    } finally {
        if ($null -ne $routeMindResponse) { $routeMindResponse.Close() }
    }
"""

# Semicolons let the very same statements be pasted as one command or
# installed as readable profile text. Never evaluate anything from the wire.
_SESSION_APPLY_TEMPLATE = r"""    $tcp = [Net.Sockets.TcpClient]::new();
    try {
        if (-not $tcp.ConnectAsync('127.0.0.1', $routeMindPort).Wait(700)) { return };
    } catch { return } finally { $tcp.Close() };
    $proxy = 'http://127.0.0.1:' + $routeMindPort;
    $vars = $ExecutionContext.SessionState.PSVariable;
    $old = $vars.GetValue('global:__RouteMindShellProxyState');
    if ($old -isnot [Collections.IDictionary]) { $old = @{} };
    $owned = @{};
    if (-not $env:HTTP_PROXY -or $env:HTTP_PROXY -ceq $old['HTTP_PROXY']) {
        $env:HTTP_PROXY = $proxy; $owned['HTTP_PROXY'] = $proxy;
    };
    if (-not $env:HTTPS_PROXY -or $env:HTTPS_PROXY -ceq $old['HTTPS_PROXY']) {
        $env:HTTPS_PROXY = $proxy; $owned['HTTPS_PROXY'] = $proxy;
    };
    $bypass = ([string]$env:NO_PROXY).Trim() -split '\s*,\s*';
    foreach ($name in 'localhost','127.0.0.1','::1') {
        if ($bypass -notcontains '*' -and $bypass -notcontains $name) {
            if ($env:NO_PROXY -and $env:NO_PROXY -notmatch ',\s*$') { $env:NO_PROXY += ',' };
            $env:NO_PROXY += $name;
        };
    };
    $defaults = $vars.GetValue('global:PSDefaultParameterValues');
    if ($null -eq $defaults) {
        $global:PSDefaultParameterValues = @{}; $defaults = $global:PSDefaultParameterValues;
    };
    if ($defaults -is [Collections.IDictionary]) {
        foreach ($key in 'Invoke-WebRequest:Proxy','Invoke-RestMethod:Proxy') {
            $managed = $old.Contains($key) -and $defaults[$key] -is [string] -and $defaults[$key] -ceq $old[$key];
            if ($defaults.Contains($key) -and -not $managed) { continue };
            $noProxy = $key.Replace(':Proxy', ':NoProxy');
            $custom = $false;
            foreach ($pattern in $defaults.Keys) {
                if ($pattern -ne $key -and ($key -like $pattern -or $noProxy -like $pattern)) { $custom = $true; break };
            };
            if ($custom) {
                if ($managed) { [void]$defaults.Remove($key) };
            } else {
                $defaults[$key] = $proxy; $owned[$key] = $proxy;
            };
        };
    };
    $global:__RouteMindShellProxyState = $owned;
"""


def _validate_port(port: Any, label: str) -> int:
    if isinstance(port, bool) or not isinstance(port, int) or not 1 <= port <= 65535:
        raise ShellIntegrationError(f"{label}无效，应为 1..65535 的整数。")
    return port


def _helper_port_value() -> int:
    return _validate_port(HELPER_PORT, "RouteMind 内部辅助端口")


def _build_session_script(port: int) -> str:
    url = f"http://127.0.0.1:{port}/shell-port"
    fetch = _SESSION_FETCH_TEMPLATE.replace("@ROUTEMIND_HELPER_URL@", url)
    script = (
        "# RouteMind 26.13 dynamic shell proxy setup (ASCII-only, direct loopback).\n"
        "# GET the numeric port directly from the local helper.\n"
        "& {\n"
        + fetch
        + _SESSION_APPLY_TEMPLATE
        + "}\n"
    )
    # The profile block and copied script must stay ASCII so they remain safe
    # in Windows PowerShell 5.1 files with or without a BOM.
    script.encode("ascii")
    return script


def session_script_for_port(port: int) -> str:
    """Build an interactive command locally, without fetching or running a PS1 file."""
    port = _validate_port(port, "RouteMind 本地代理端口")
    commands = ' '.join(line.strip() for line in _SESSION_APPLY_TEMPLATE.splitlines())
    script = f"& {{ $routeMindPort = {port}; {commands} }}"
    script.encode("ascii")
    return script


def session_script() -> str:
    """Return the ASCII PowerShell script for the current interactive session."""

    return _build_session_script(_helper_port_value())


def fetch_active_port(timeout: float = 1.0) -> int:
    """Read the active local proxy port from the helper's numeric endpoint.

    The request goes directly to ``127.0.0.1:HELPER_PORT`` with no proxy and
    no redirect handling.  Only a ``200`` response containing 1..5 ASCII
    digits is accepted; any other response raises ``ShellIntegrationError``.
    """

    helper_port = _helper_port_value()
    if (
        isinstance(timeout, bool)
        or not isinstance(timeout, (int, float))
        or not 0 < timeout <= 10
    ):
        raise ShellIntegrationError("读取 RouteMind 辅助端口的超时无效。")
    connection = http.client.HTTPConnection("127.0.0.1", helper_port, timeout=timeout)
    try:
        connection.request(
            "GET", "/shell-port", headers={"Accept": "text/plain", "Connection": "close"}
        )
        with connection.getresponse() as response:
            if response.status != 200:
                raise ShellIntegrationError(
                    f"RouteMind 辅助服务返回 HTTP {response.status}，请检查助手和核心代理端口。"
                )
            size = response.length
            body = response.read(6)
            if size is not None and size != len(body):
                raise ShellIntegrationError("RouteMind 辅助服务返回的代理端口长度无效。")
    except (OSError, http.client.HTTPException, ValueError) as exc:
        raise ShellIntegrationError("无法读取当前代理端口，请检查助手和核心连接。") from exc
    finally:
        connection.close()
    if len(body) > 5 or not body.isdigit():
        raise ShellIntegrationError("RouteMind 辅助服务返回的代理端口不是有效的数字。")
    return _validate_port(int(body), "RouteMind 本地代理端口")


def _strategy_request(
    method: str, path: str, payload: dict[str, Any] | None = None, *,
    timeout: float = STRATEGY_REQUEST_TIMEOUT,
) -> dict[str, Any]:
    helper_port = _helper_port_value()
    body = None
    headers = {"Accept": "application/json", "Connection": "close"}
    data_root = os.environ.get("RM_DATA_DIR")
    if data_root:
        token_path = Path(data_root) / "strategy-auth.token"
    else:
        token_root = os.environ.get("LOCALAPPDATA") or str(Path.home() / "AppData" / "Local")
        token_path = Path(token_root) / "RouteMind" / "strategy-auth.token"
    try:
        token = token_path.read_text(encoding="ascii").strip()
    except (OSError, UnicodeDecodeError):
        token = ""
    if token:
        headers["X-RouteMind-Strategy-Token"] = token
    if payload is not None:
        body = json.dumps(payload, ensure_ascii=False).encode("utf-8")
        headers["Content-Type"] = "application/json"
    last_error: OSError | http.client.HTTPException | None = None
    # Apply and restore are idempotent at the helper boundary.  Retry one
    # loopback connection abort, while leaving HTTP errors and long timeouts
    # to the existing failure path.
    for attempt in range(STRATEGY_REQUEST_RETRIES + 1):
        connection = http.client.HTTPConnection(
            "127.0.0.1", helper_port, timeout=timeout
        )
        try:
            connection.request(method, path, body=body, headers=headers)
            with connection.getresponse() as response:
                data = response.read(1 << 20)
                if response.status < 200 or response.status >= 300:
                    raise ShellIntegrationError(
                        f"RouteMind 策略接口失败：{path} HTTP {response.status}。"
                    )
                if not data:
                    return {}
                try:
                    value = json.loads(data.decode("utf-8"))
                except (UnicodeDecodeError, json.JSONDecodeError) as exc:
                    raise ShellIntegrationError(
                        f"RouteMind 策略接口返回无效响应：{path}。"
                    ) from exc
                if not isinstance(value, dict):
                    raise ShellIntegrationError(
                        f"RouteMind 策略接口返回格式无效：{path}。"
                    )
                return value
        except ShellIntegrationError:
            raise
        except (OSError, http.client.HTTPException) as exc:
            last_error = exc
            if (
                attempt >= STRATEGY_REQUEST_RETRIES
                or not isinstance(exc, _TRANSIENT_STRATEGY_ERRORS)
            ):
                break
            time.sleep(STRATEGY_REQUEST_RETRY_DELAY)
        finally:
            connection.close()
    assert last_error is not None
    raise ShellIntegrationError(
        f"无法连接 RouteMind 策略接口：{path}：{last_error}"
    ) from last_error


def _apply_strategy() -> bool:
    result = _strategy_request("POST", "/strategy/apply", {})
    return not bool(result.get("alreadyApplied"))


def _restore_strategy() -> None:
    _strategy_request("POST", "/strategy/restore", {})


def strategy_status(*, timeout: float = STRATEGY_REQUEST_TIMEOUT) -> dict[str, Any]:
    """Return the helper's minimal applied/current/failure strategy status."""

    return _strategy_request("GET", "/strategy/status", timeout=timeout)


def _block_lines(port: int) -> list[str]:
    script_lines = _build_session_script(port).rstrip("\n").split("\n")
    return [BLOCK_BEGIN, _BLOCK_COMMENT, *script_lines, BLOCK_END]


def _block_text(port: int, eol: str) -> str:
    return eol.join(_block_lines(port)) + eol


def _canonical_normalized_block(port: int) -> str:
    return "\n" + "\n".join(_block_lines(port)) + "\n"


def _block_digest(port: int) -> str:
    return hashlib.sha256(_canonical_normalized_block(port).encode("utf-8")).hexdigest()


def _guid_from_string(value: str) -> Any:
    import ctypes
    from ctypes import wintypes

    class _GUID(ctypes.Structure):
        _fields_ = [
            ("Data1", wintypes.DWORD),
            ("Data2", wintypes.WORD),
            ("Data3", wintypes.WORD),
            ("Data4", ctypes.c_ubyte * 8),
        ]

    parsed = uuid.UUID(value)
    return _GUID(
        parsed.time_low,
        parsed.time_mid,
        parsed.time_hi_version,
        (ctypes.c_ubyte * 8)(*parsed.bytes[8:]),
    )


def _known_documents_dir() -> Path | None:
    """Return the effective per-user Documents known folder on Windows."""

    if os.name != "nt":
        return None
    try:
        import ctypes
        from ctypes import wintypes

        folder_id = _guid_from_string("FDD39AD0-238F-46AF-ADB4-6C85480369C7")
        path_ptr = ctypes.c_wchar_p()
        shell32 = ctypes.windll.shell32
        ole32 = ctypes.windll.ole32
        shell32.SHGetKnownFolderPath.argtypes = [
            ctypes.POINTER(type(folder_id)),
            wintypes.DWORD,
            wintypes.HANDLE,
            ctypes.POINTER(ctypes.c_wchar_p),
        ]
        shell32.SHGetKnownFolderPath.restype = ctypes.c_long
        result = shell32.SHGetKnownFolderPath(
            ctypes.byref(folder_id), 0, None, ctypes.byref(path_ptr)
        )
        try:
            if result == 0 and path_ptr.value:
                return Path(path_ptr.value)
        finally:
            if path_ptr.value:
                try:
                    ole32.CoTaskMemFree(path_ptr)
                except Exception:
                    pass
    except Exception:
        return None
    return None


def _registry_documents_dir() -> Path | None:
    if os.name != "nt":
        return None
    try:
        import winreg

        for subkey in (
            r"Software\Microsoft\Windows\CurrentVersion\Explorer\User Shell Folders",
            r"Software\Microsoft\Windows\CurrentVersion\Explorer\Shell Folders",
        ):
            try:
                with winreg.OpenKey(winreg.HKEY_CURRENT_USER, subkey) as key:
                    value, _ = winreg.QueryValueEx(key, "Personal")
                    if isinstance(value, str) and value.strip():
                        expanded = os.path.expandvars(value)
                        return Path(expanded)
            except OSError:
                continue
    except Exception:
        return None
    return None


def _documents_candidates() -> list[Path]:
    candidates: list[Path] = []
    seen: set[str] = set()

    def add(candidate: Path | str | None) -> None:
        if not candidate:
            return
        text = os.path.expandvars(os.path.expanduser(str(candidate)))
        if not text:
            return
        path = Path(os.path.abspath(text))
        key = os.path.normcase(str(path))
        if key not in seen:
            seen.add(key)
            candidates.append(path)

    add(_known_documents_dir())
    add(_registry_documents_dir())
    for env_name in ("OneDrive", "OneDriveConsumer", "OneDriveCommercial"):
        base = os.environ.get(env_name)
        if base:
            add(Path(base) / "Documents")
    profile = os.environ.get("USERPROFILE")
    if profile:
        add(Path(profile) / "Documents")
    home = os.environ.get("HOME")
    if home:
        add(Path(home) / "Documents")
    return candidates


def _select_documents_dir() -> Path:
    candidates = _documents_candidates()
    for candidate in candidates:
        try:
            if candidate.is_dir():
                return candidate
        except OSError:
            continue
    if candidates:
        return candidates[0]
    return Path.home() / "Documents"


def _discover_profile_paths() -> list[Path]:
    docs = _select_documents_dir()
    return [
        docs / "WindowsPowerShell" / "profile.ps1",
        docs / "PowerShell" / "profile.ps1",
    ]


def _state_root() -> Path:
    local_app_data = os.environ.get("LOCALAPPDATA")
    if local_app_data:
        return Path(local_app_data) / "RouteMind" / "shell-integration"
    return Path.home() / "AppData" / "Local" / "RouteMind" / "shell-integration"


def _path_key(path: Path) -> str:
    return os.path.normcase(os.path.abspath(os.fspath(path)))


def _load_state(root: Path) -> dict[str, Any]:
    state_path = root / "state.json"
    if not state_path.exists():
        return {"version": _STATE_VERSION, "profiles": {}}
    try:
        data = json.loads(state_path.read_text(encoding="utf-8"))
    except Exception as exc:
        raise ShellIntegrationError(
            f"RouteMind 状态文件损坏或无法读取，未修改 PowerShell 配置文件：{state_path}"
        ) from exc
    if not isinstance(data, dict) or not isinstance(data.get("profiles", {}), dict):
        raise ShellIntegrationError(
            f"RouteMind 状态文件格式无效，未修改 PowerShell 配置文件：{state_path}"
        )
    if "profiles" not in data:
        data["profiles"] = {}
    for value in data["profiles"].values():
        if not isinstance(value, dict):
            raise ShellIntegrationError(
                f"RouteMind 状态文件格式无效，未修改 PowerShell 配置文件：{state_path}"
            )
    return data


def _atomic_write(path: Path, data: bytes) -> None:
    parent = path.parent
    fd: int | None = None
    temp_name: str | None = None
    try:
        mode: int | None = None
        try:
            mode = os.stat(path).st_mode & 0o7777
        except OSError:
            mode = None
        fd, temp_name = tempfile.mkstemp(
            prefix=".routeMind-", suffix=".tmp", dir=str(parent)
        )
        with os.fdopen(fd, "wb") as handle:
            fd = None
            handle.write(data)
            handle.flush()
            os.fsync(handle.fileno())
        if mode is not None:
            try:
                os.chmod(temp_name, mode)
            except OSError:
                pass
        os.replace(temp_name, str(path))
        temp_name = None
    finally:
        if fd is not None:
            try:
                os.close(fd)
            except OSError:
                pass
        if temp_name is not None:
            try:
                os.unlink(temp_name)
            except OSError:
                pass


def _save_state(root: Path, state: dict[str, Any]) -> None:
    try:
        root.mkdir(parents=True, exist_ok=True)
        payload = json.dumps(state, ensure_ascii=False, indent=2, sort_keys=True)
        _atomic_write(root / "state.json", (payload + "\n").encode("utf-8"))
    except ShellIntegrationError:
        raise
    except Exception as exc:
        raise ShellIntegrationError(
            f"无法写入 RouteMind 状态文件，未修改 PowerShell 配置文件：{exc}"
        ) from exc


def _decode_profile(raw: bytes, path: Path) -> tuple[_EncodingInfo, str]:
    if raw.startswith(codecs.BOM_UTF32_LE) or raw.startswith(codecs.BOM_UTF32_BE):
        raise ShellIntegrationError(
            f"PowerShell 配置文件使用不支持的 UTF-32 编码，未修改：{path}"
        )
    if raw.startswith(codecs.BOM_UTF8):
        info = _EncodingInfo("utf-8", codecs.BOM_UTF8)
    elif raw.startswith(codecs.BOM_UTF16_LE):
        info = _EncodingInfo("utf-16-le", codecs.BOM_UTF16_LE)
    elif raw.startswith(codecs.BOM_UTF16_BE):
        info = _EncodingInfo("utf-16-be", codecs.BOM_UTF16_BE)
    else:
        if b"\x00" in raw:
            raise ShellIntegrationError(
                f"PowerShell 配置文件编码无法识别（疑似无 BOM 的 UTF-16），未修改：{path}"
            )
        info = _EncodingInfo("utf-8", b"")
    body = raw[len(info.bom):]
    try:
        text = body.decode(info.codec, errors="strict")
        if body != text.encode(info.codec):
            raise UnicodeError("round-trip mismatch")
    except (UnicodeDecodeError, UnicodeEncodeError, UnicodeError) as exc:
        raise ShellIntegrationError(
            f"PowerShell 配置文件编码损坏或不受支持，未修改：{path}"
        ) from exc
    return info, text


def _has_signature(text: str) -> bool:
    return _SIGNATURE_RE.search(text) is not None


def _scan_markers(text: str, info: _EncodingInfo, path: Path) -> tuple[list[tuple[int, int]], list[tuple[int, int]]]:
    begins: list[tuple[int, int]] = []
    ends: list[tuple[int, int]] = []
    position = 0
    for line in text.splitlines(keepends=True):
        start = position
        position += len(line)
        body = line.rstrip("\r\n")
        stripped = body.strip()
        if stripped in (BLOCK_BEGIN, _PREVIOUS_BLOCK_BEGIN, _LEGACY_BLOCK_BEGIN):
            begins.append((start, position))
        elif stripped in (BLOCK_END, _PREVIOUS_BLOCK_END, _LEGACY_BLOCK_END):
            ends.append((start, position))
        elif stripped.startswith(_PROFILE_MARKER_PREFIXES) or re.search(
            r"RouteMind\s+(?:26\.4|26\.6|26\.13)\s+PowerShell\s+proxy", stripped, re.IGNORECASE
        ):
            raise ShellIntegrationError(
                f"PowerShell 配置文件中的 RouteMind 托管标记损坏，未修改：{path}"
            )
    return begins, ends


def _find_block(
    raw: bytes,
    info: _EncodingInfo,
    text: str,
    path: Path,
    state_entry: dict[str, Any] | None,
    port: int,
) -> _FoundBlock | None:
    begins, ends = _scan_markers(text, info, path)
    if not begins and not ends:
        return None
    if len(begins) != 1 or len(ends) != 1:
        raise ShellIntegrationError(
            f"PowerShell 配置文件中的 RouteMind 托管标记重复或不成对，未修改：{path}"
        )
    begin_start, begin_end = begins[0]
    end_start, end_end = ends[0]
    if begin_start >= end_start:
        raise ShellIntegrationError(
            f"PowerShell 配置文件中的 RouteMind 托管块顺序损坏，未修改：{path}"
        )
    try:
        begin_byte = len(info.bom) + len(text[:begin_start].encode(info.codec))
        end_byte = len(info.bom) + len(text[:end_end].encode(info.codec))
        preceding = text[:begin_start]
        eol_chars = ""
        if preceding.endswith("\r\n"):
            eol_chars = "\r\n"
        elif preceding.endswith("\n"):
            eol_chars = "\n"
        elif preceding.endswith("\r"):
            eol_chars = "\r"
        block_start = begin_byte
        if eol_chars:
            block_start -= len(eol_chars.encode(info.codec))
        block_end = end_byte
        extracted = raw[block_start:block_end]
        extracted_text = extracted.decode(info.codec, errors="strict")
    except (UnicodeError, ValueError) as exc:
        raise ShellIntegrationError(
            f"PowerShell 配置文件中的 RouteMind 托管块编码损坏，未修改：{path}"
        ) from exc
    normalized = extracted_text.replace("\r\n", "\n").replace("\r", "\n")
    digest = hashlib.sha256(normalized.encode("utf-8")).hexdigest()
    expected = _canonical_normalized_block(port)
    state_digest = ""
    if isinstance(state_entry, dict):
        candidate = state_entry.get("block_digest")
        if isinstance(candidate, str):
            state_digest = candidate
    legacy_normalized = normalized.replace("26.4", "26.6")
    if normalized != expected and legacy_normalized != expected and digest != state_digest:
        raise ShellIntegrationError(
            f"PowerShell 配置文件中的 RouteMind 托管块已损坏或被修改，拒绝操作：{path}"
        )
    return _FoundBlock(block_start, block_end, begin_byte, normalized, digest)


def _eol_bytes_at(raw: bytes, offset: int, info: _EncodingInfo) -> bytes:
    for eol in ("\r\n", "\n", "\r"):
        encoded = eol.encode(info.codec)
        if raw.startswith(encoded, offset):
            return encoded
    return b""


def _remove_block_bytes(
    raw: bytes,
    info: _EncodingInfo,
    block: _FoundBlock,
    state_entry: dict[str, Any] | None,
) -> bytes:
    """Remove the managed block while preserving bytes outside it.

    Remove the original separator unless user commands now need it to stay
    on separate lines, including text inserted before the begin marker.
    """

    def join(prefix_end: int, separator: bytes, tail: bytes) -> bytes:
        before = raw[:prefix_end]
        eols = ("\r".encode(info.codec), "\n".encode(info.codec))
        if before != info.bom and tail and not before.endswith(eols) and not tail.startswith(eols):
            before += separator
        return before + tail

    if isinstance(state_entry, dict):
        prefix_end: int | None = None
        if state_entry.get("existed_before_enable") is False:
            if raw.startswith(info.bom):
                prefix_end = len(info.bom)
        elif state_entry.get("existed_before_enable") is True:
            original_size = state_entry.get("original_size")
            original_digest = state_entry.get("original_sha256")
            if (
                isinstance(original_size, int)
                and not isinstance(original_size, bool)
                and isinstance(original_digest, str)
                and 0 <= original_size <= len(raw)
                and hashlib.sha256(raw[:original_size]).hexdigest() == original_digest
            ):
                prefix_end = original_size
        if prefix_end is not None:
            separator = _eol_bytes_at(raw, prefix_end, info)
            if separator and prefix_end + len(separator) <= block.marker_start:
                middle = raw[prefix_end + len(separator):block.marker_start]
                return join(prefix_end, separator, middle + raw[block.end:])
    return join(block.start, raw[block.start:block.marker_start], raw[block.end:])


def _choose_eol(text: str) -> str:
    if "\r\n" in text:
        return "\r\n"
    if "\n" in text:
        return "\n"
    return _DEFAULT_EOL


def _read_profile_bytes(path: Path) -> tuple[bool, bytes]:
    try:
        if path.is_symlink():
            raise ShellIntegrationError(
                f"PowerShell 配置文件是符号链接，拒绝修改：{path}"
            )
        if not path.exists():
            return False, b""
        if not path.is_file():
            raise ShellIntegrationError(
                f"PowerShell 配置文件路径不是普通文件，拒绝修改：{path}"
            )
        return True, path.read_bytes()
    except ShellIntegrationError:
        raise
    except Exception as exc:
        raise ShellIntegrationError(
            f"无法读取 PowerShell 配置文件，未修改：{path}：{exc}"
        ) from exc


def _missing_parent_dirs(path: Path) -> list[Path]:
    missing: list[Path] = []
    current = path.parent
    while not current.exists():
        missing.append(current)
        if current.parent == current:
            break
        current = current.parent
    missing.reverse()
    return missing


def _ensure_parent_dirs(path: Path) -> list[Path]:
    created: list[Path] = []
    try:
        for directory in _missing_parent_dirs(path):
            if directory.exists():
                continue
            directory.mkdir()
            created.append(directory)
    except Exception as exc:
        _remove_empty_dirs(created)
        raise ShellIntegrationError(
            f"无法创建 PowerShell 配置文件目录，未修改：{path.parent}：{exc}"
        ) from exc
    return created


def _remove_empty_dirs(dirs: list[Path]) -> None:
    for directory in reversed(dirs):
        try:
            directory.rmdir()
        except OSError:
            pass


def _dedupe_paths(paths: list[Path]) -> list[Path]:
    result: list[Path] = []
    seen: set[str] = set()
    for item in paths:
        path = Path(item)
        key = _path_key(path)
        if key not in seen:
            seen.add(key)
            result.append(path)
    return result


def _create_backup(
    root: Path,
    operation: str,
    plans: list[_Plan],
) -> tuple[Path, dict[str, Any]]:
    stamp = datetime.now(timezone.utc).strftime("%Y%m%dT%H%M%S%fZ")
    backup_dir = root / "backups" / f"{stamp}_{uuid.uuid4().hex[:10]}"
    try:
        backup_dir.mkdir(parents=True, exist_ok=False)
        entries: list[dict[str, Any]] = []
        for index, plan in enumerate(plans):
            entry: dict[str, Any] = {
                "path": str(plan.path),
                "existed": plan.existed,
                "backup_file": None,
                "sha256": None,
                "size": None,
            }
            if plan.existed:
                filename = f"profile_{index}.bak"
                backup_file = backup_dir / filename
                _atomic_write(backup_file, plan.original)
                entry["backup_file"] = filename
                entry["sha256"] = hashlib.sha256(plan.original).hexdigest()
                entry["size"] = len(plan.original)
            entries.append(entry)
        manifest = {
            "version": _STATE_VERSION,
            "operation": operation,
            "created_at": datetime.now(timezone.utc).isoformat(),
            "status": "in_progress",
            "profiles": entries,
        }
        _atomic_write(
            backup_dir / "manifest.json",
            (json.dumps(manifest, ensure_ascii=False, indent=2, sort_keys=True) + "\n").encode("utf-8"),
        )
        return backup_dir, manifest
    except ShellIntegrationError:
        raise
    except Exception as exc:
        raise ShellIntegrationError(
            f"无法创建 PowerShell 配置备份，未修改配置文件：{backup_dir}：{exc}"
        ) from exc


def _update_manifest_status(
    backup_dir: Path, manifest: dict[str, Any], status: str
) -> None:
    try:
        updated = dict(manifest)
        updated["status"] = status
        _atomic_write(
            backup_dir / "manifest.json",
            (json.dumps(updated, ensure_ascii=False, indent=2, sort_keys=True) + "\n").encode("utf-8"),
        )
    except Exception:
        # Backups are already safely on disk; status is only diagnostic.
        pass


def _rollback(
    plans: list[_Plan],
    written_keys: set[str],
    created_dirs_by_key: dict[str, list[Path]],
) -> list[str]:
    errors: list[str] = []
    for plan in reversed(plans):
        key = _path_key(plan.path)
        if key not in written_keys:
            continue
        try:
            current_exists, current = _read_profile_bytes(plan.path)
            if plan.existed:
                if current_exists and current != plan.new_bytes:
                    raise ShellIntegrationError("文件已被其他程序修改，未覆盖回滚")
                _atomic_write(plan.path, plan.original)
            else:
                if current_exists:
                    if current != plan.new_bytes:
                        raise ShellIntegrationError("文件已被其他程序修改，未删除回滚")
                    try:
                        plan.path.unlink()
                    except FileNotFoundError:
                        pass
        except Exception as exc:
            errors.append(f"{plan.path}：{exc}")
    for plan in reversed(plans):
        key = _path_key(plan.path)
        _remove_empty_dirs(created_dirs_by_key.get(key, []))
    return errors


def _enable() -> str:
    port = _helper_port_value()
    paths = _dedupe_paths(_discover_profile_paths())
    if not paths:
        raise ShellIntegrationError("未找到当前用户的 PowerShell 配置文件目录。")
    root = _state_root()
    state = _load_state(root)
    plans: list[_Plan] = []
    already_enabled = 0

    for path in paths:
        key = _path_key(path)
        state_entry = state["profiles"].get(key)
        existed, raw = _read_profile_bytes(path)
        if existed:
            info, text = _decode_profile(raw, path)
            if _has_signature(text):
                raise ShellIntegrationError(
                    f"PowerShell 配置文件包含数字签名，RouteMind 不会修改：{path}"
                )
            block = _find_block(raw, info, text, path, state_entry, port)
            if block is not None:
                already_enabled += 1
                continue
            eol = _choose_eol(text)
            block_bytes = (eol + _block_text(port, eol)).encode(info.codec)
            plans.append(
                _Plan(
                    path=path,
                    existed=True,
                    original=raw,
                    new_bytes=raw + block_bytes,
                    info=info,
                    existed_before_enable=True,
                    block_digest=_block_digest(port),
                )
            )
        else:
            info = _EncodingInfo("utf-8", codecs.BOM_UTF8)
            eol = _DEFAULT_EOL
            block_bytes = (eol + _block_text(port, eol)).encode(info.codec)
            plans.append(
                _Plan(
                    path=path,
                    existed=False,
                    original=b"",
                    new_bytes=info.bom + block_bytes,
                    info=info,
                    existed_before_enable=False,
                    block_digest=_block_digest(port),
                )
            )

    if not plans:
        if already_enabled:
            return "RouteMind PowerShell 代理已启用，无需修改。"
        return "未发现需要启用的 PowerShell 配置文件。"

    backup_dir, manifest = _create_backup(root, "enable", plans)
    written_keys: set[str] = set()
    created_dirs_by_key: dict[str, list[Path]] = {}
    new_state = copy.deepcopy(state)
    try:
        for plan in plans:
            key = _path_key(plan.path)
            current_exists, current = _read_profile_bytes(plan.path)
            if current_exists != plan.existed or current != plan.original:
                raise ShellIntegrationError(
                    f"PowerShell 配置文件在启用过程中被其他程序修改，已中止：{plan.path}"
                )
            created = _ensure_parent_dirs(plan.path)
            plan.created_dirs = created
            created_dirs_by_key[key] = created
            try:
                _atomic_write(plan.path, plan.new_bytes if plan.new_bytes is not None else b"")
            except Exception as exc:
                raise ShellIntegrationError(
                    f"无法写入 PowerShell 配置文件：{plan.path}：{exc}"
                ) from exc
            written_keys.add(key)
        for plan in plans:
            key = _path_key(plan.path)
            new_state["profiles"][key] = {
                "existed_before_enable": plan.existed_before_enable,
                "backup_dir": str(backup_dir),
                "original_sha256": (
                    hashlib.sha256(plan.original).hexdigest() if plan.existed else None
                ),
                "original_size": len(plan.original) if plan.existed else 0,
                "enabled_at": datetime.now(timezone.utc).isoformat(),
                "block_digest": plan.block_digest,
                "created_dirs": [str(d) for d in (plan.created_dirs or [])],
            }
        _save_state(root, new_state)
    except Exception as exc:
        rollback_errors = _rollback(plans, written_keys, created_dirs_by_key)
        _update_manifest_status(backup_dir, manifest, "rolled_back" if not rollback_errors else "rollback_failed")
        if rollback_errors:
            raise ShellIntegrationError(
                f"启用 RouteMind PowerShell 代理失败，且回滚失败：{exc}；回滚错误：{'；'.join(rollback_errors)}；备份目录：{backup_dir}"
            ) from exc
        if isinstance(exc, ShellIntegrationError):
            raise ShellIntegrationError(
                f"启用 RouteMind PowerShell 代理失败，已回滚：{exc}"
            ) from exc
        raise ShellIntegrationError(
            f"启用 RouteMind PowerShell 代理失败，已回滚：{exc}"
        ) from exc

    _update_manifest_status(backup_dir, manifest, "completed")
    if already_enabled:
        return (
            f"已为 {len(plans)} 个 PowerShell 配置文件启用 RouteMind 代理"
            f"（另有 {already_enabled} 个已启用）；重新打开 PowerShell 后生效。"
        )
    return f"已为 {len(plans)} 个 PowerShell 配置文件启用 RouteMind 代理；重新打开 PowerShell 后生效。"


def _disable() -> str:
    port = _helper_port_value()
    paths = _dedupe_paths(_discover_profile_paths())
    if not paths:
        raise ShellIntegrationError("未找到当前用户的 PowerShell 配置文件目录。")
    root = _state_root()
    state = _load_state(root)
    plans: list[_Plan] = []
    processed_keys: list[str] = []
    removed = 0

    for path in paths:
        key = _path_key(path)
        processed_keys.append(key)
        state_entry = state["profiles"].get(key)
        existed, raw = _read_profile_bytes(path)
        if not existed:
            continue
        info, text = _decode_profile(raw, path)
        signed = _has_signature(text)
        block = _find_block(raw, info, text, path, state_entry, port)
        if block is None:
            continue
        if signed:
            raise ShellIntegrationError(
                f"PowerShell 配置文件包含数字签名，RouteMind 不会修改：{path}"
            )
        new_raw = _remove_block_bytes(raw, info, block, state_entry)
        delete_file = False
        if isinstance(state_entry, dict) and state_entry.get("existed_before_enable") is False:
            if new_raw == info.bom:
                delete_file = True
        plans.append(
            _Plan(
                path=path,
                existed=True,
                original=raw,
                new_bytes=None if delete_file else new_raw,
                info=info,
                existed_before_enable=bool(state_entry.get("existed_before_enable")) if isinstance(state_entry, dict) else True,
                block_digest=block.digest,
            )
        )

    if not plans:
        new_state = copy.deepcopy(state)
        changed = False
        for key in processed_keys:
            if key in new_state["profiles"]:
                del new_state["profiles"][key]
                changed = True
        if changed:
            _save_state(root, new_state)
        return "RouteMind PowerShell 代理未启用，无需移除。"

    backup_dir, manifest = _create_backup(root, "disable", plans)
    written_keys: set[str] = set()
    created_dirs_by_key: dict[str, list[Path]] = {}
    new_state = copy.deepcopy(state)
    try:
        for plan in plans:
            key = _path_key(plan.path)
            current_exists, current = _read_profile_bytes(plan.path)
            if not current_exists or current != plan.original:
                raise ShellIntegrationError(
                    f"PowerShell 配置文件在停用过程中被其他程序修改，已中止：{plan.path}"
                )
            try:
                if plan.new_bytes is None:
                    plan.path.unlink()
                else:
                    _atomic_write(plan.path, plan.new_bytes)
            except Exception as exc:
                raise ShellIntegrationError(
                    f"无法更新 PowerShell 配置文件：{plan.path}：{exc}"
                ) from exc
            written_keys.add(key)
            removed += 1
        for key in processed_keys:
            new_state["profiles"].pop(key, None)
        _save_state(root, new_state)
    except Exception as exc:
        rollback_errors = _rollback(plans, written_keys, created_dirs_by_key)
        _update_manifest_status(backup_dir, manifest, "rolled_back" if not rollback_errors else "rollback_failed")
        if rollback_errors:
            raise ShellIntegrationError(
                f"停用 RouteMind PowerShell 代理失败，且回滚失败：{exc}；回滚错误：{'；'.join(rollback_errors)}；备份目录：{backup_dir}"
            ) from exc
        raise ShellIntegrationError(
            f"停用 RouteMind PowerShell 代理失败，已回滚：{exc}"
        ) from exc

    _update_manifest_status(backup_dir, manifest, "completed")
    dirs_to_remove: list[Path] = []
    for plan in plans:
        if plan.new_bytes is None and plan.existed_before_enable is False:
            key = _path_key(plan.path)
            state_entry = state["profiles"].get(key)
            if isinstance(state_entry, dict):
                created = state_entry.get("created_dirs")
                if isinstance(created, list):
                    # Never delete arbitrary directories listed in a damaged state file.
                    for directory in (plan.path.parent, plan.path.parent.parent):
                        if str(directory) in created:
                            dirs_to_remove.append(directory)
    if dirs_to_remove:
        # Remove deepest directories first; this also handles a shared
        # Documents directory created for both PowerShell editions.
        unique_dirs = list({str(path): path for path in dirs_to_remove}.values())
        unique_dirs.sort(key=lambda path: len(path.parts))
        _remove_empty_dirs(unique_dirs)
    return f"已移除 {removed} 个 PowerShell 配置文件中的 RouteMind 代理块。"


def enable() -> str:
    """Enable the managed RouteMind PowerShell profile block.

    Raises ``ShellIntegrationError`` (Chinese message) on any failure.  Returns
    a short Chinese summary on success.
    """

    strategy_changed = False
    try:
        strategy_changed = _apply_strategy()
        return _enable()
    except ShellIntegrationError:
        if strategy_changed:
            try:
                _restore_strategy()
            except ShellIntegrationError as restore_error:
                raise ShellIntegrationError(
                    f"启用 RouteMind PowerShell 代理失败，且策略回滚失败：{restore_error}"
                ) from restore_error
        raise
    except Exception as exc:
        if strategy_changed:
            try:
                _restore_strategy()
            except ShellIntegrationError as restore_error:
                raise ShellIntegrationError(
                    f"启用 RouteMind PowerShell 代理失败，且策略回滚失败：{restore_error}"
                ) from restore_error
        raise ShellIntegrationError(
            f"启用 RouteMind PowerShell 代理失败：{exc}"
        ) from exc


def disable() -> str:
    """Remove the managed RouteMind PowerShell profile block.

    Raises ``ShellIntegrationError`` (Chinese message) on any failure.  Returns
    a short Chinese summary on success.
    """

    try:
        _restore_strategy()
        return _disable()
    except ShellIntegrationError:
        raise
    except Exception as exc:
        raise ShellIntegrationError(
            f"停用 RouteMind PowerShell 代理失败：{exc}"
        ) from exc
