"""Bounded, read-only HTTP transport over a Clash Party Windows named pipe."""

import io
import os
import re
import time
from collections.abc import Callable
from http.client import HTTPException, HTTPResponse

MAX_RESPONSE = 8 * 1024 * 1024
PIPE_PATTERN = re.compile(r"^MihomoParty\\mihomo-(?:user|admin)-.+-\d+$", re.IGNORECASE)


class PipeError(Exception):
    """Safe-to-display transport failure without controller data."""


def discover_pipe() -> str:
    if os.name != "nt":
        raise PipeError("命名管道仅支持 Windows。")
    try:
        names = sorted(entry.name for entry in os.scandir("\\\\.\\pipe\\")
                       if PIPE_PATTERN.fullmatch(entry.name))
    except OSError as exc:
        raise PipeError("无法枚举命名管道。") from exc
    if not names:
        raise PipeError("未找到 Clash Party 管道，请确认应用和内核运行中。")
    if len(names) != 1:
        raise PipeError("发现多个候选管道，无法安全确定目标；请只运行一个 Clash Party 实例。")
    return "\\\\.\\pipe\\" + names[0]


class _MemorySocket:
    def __init__(self, data: bytes):
        self.data = data

    def makefile(self, *_args: object, **_kwargs: object) -> io.BytesIO:
        return io.BytesIO(self.data)


def parse_response(raw: bytes) -> tuple[int, bytes]:
    try:
        response = HTTPResponse(_MemorySocket(raw))  # type: ignore[arg-type]
        response.begin()
        body = response.read(MAX_RESPONSE + 1)
        if len(body) > MAX_RESPONSE:
            raise PipeError("响应过大。")
        if response.length not in (None, 0):
            raise PipeError("控制器响应不完整。")
        return response.status, body
    except (OSError, ValueError, EOFError, HTTPException) as exc:
        raise PipeError("控制器响应格式无效或不完整。") from exc


def get(path: str, timeout: float = 10.0, *, expected_pipe: str | None = None) -> tuple[int, bytes]:
    """Send a single GET; rediscover each time, never follow redirects or write settings."""
    if not path.startswith("/") or "\r" in path or "\n" in path or not path.isascii():
        raise ValueError("invalid request path")
    if timeout <= 0:
        raise ValueError("timeout must be positive")
    pipe = discover_pipe()
    if expected_pipe is not None and pipe != expected_pipe:
        raise PipeError("检测到控制器管道变化，本次实验已停止。")
    # Imported only on Windows so parsing and application logic can be tested elsewhere.
    import pywintypes
    import win32con
    import win32event
    import win32file
    import win32pipe

    deadline = time.monotonic() + timeout

    def remaining_ms() -> int:
        seconds = deadline - time.monotonic()
        if seconds <= 0:
            raise PipeError("请求超时。")
        return max(1, int(seconds * 1000))

    handle = None
    try:
        win32pipe.WaitNamedPipe(pipe, remaining_ms())
        handle = win32file.CreateFile(
            pipe, win32con.GENERIC_READ | win32con.GENERIC_WRITE, 0, None,
            win32con.OPEN_EXISTING, win32con.FILE_FLAG_OVERLAPPED, None,
        )

        def perform(operation: str, payload: object) -> bytes:
            remaining_ms()  # Also enforce deadline when I/O completes synchronously.
            event = win32event.CreateEvent(None, True, False, None)
            overlapped = pywintypes.OVERLAPPED()
            overlapped.hEvent = event
            try:
                if operation == "write":
                    status, buffer = win32file.WriteFile(handle, payload, overlapped)
                else:
                    status, buffer = win32file.ReadFile(handle, payload, overlapped)
                if status == 997:  # ERROR_IO_PENDING
                    try:
                        wait_ms = remaining_ms()
                    except PipeError:
                        wait_ms = 0
                    if win32event.WaitForSingleObject(event, wait_ms) != win32event.WAIT_OBJECT_0:
                        try:
                            win32file.CancelIo(handle)  # same thread issued the overlapped operation
                        finally:
                            win32event.WaitForSingleObject(event, win32event.INFINITE)
                        raise PipeError("请求超时。")
                    size = win32file.GetOverlappedResult(handle, overlapped, True)
                elif status == 0:
                    size = win32file.GetOverlappedResult(handle, overlapped, True)
                else:
                    raise PipeError("管道读写失败。")
                remaining_ms()
                if operation == "write" and size != len(payload):  # type: ignore[arg-type]
                    raise PipeError("请求写入不完整。")
                return bytes(buffer[:size]) if operation == "read" else b""
            finally:
                event.Close()

        request = f"GET {path} HTTP/1.0\r\nHost: localhost\r\nConnection: close\r\n\r\n"
        perform("write", request.encode("ascii"))
        chunks: list[bytes] = []
        size = 0
        while True:
            try:
                chunk = perform("read", 65536)
            except pywintypes.error as exc:
                if exc.winerror in (109, 232, 233):  # peer closed the pipe
                    break
                raise
            if not chunk:
                break
            size += len(chunk)
            if size > MAX_RESPONSE:
                raise PipeError("响应过大。")
            chunks.append(chunk)
        return parse_response(b"".join(chunks))
    except pywintypes.error as exc:
        raise PipeError("无法连接或读取管道；请确认权限和 Clash Party 状态。") from exc
    finally:
        if handle is not None:
            handle.Close()


def pinned_transport() -> Callable[[str, float], tuple[int, bytes]]:
    """Bind one experiment to the discovered name; this does not authenticate it.

    Rediscovery before every request rejects a changed or ambiguous endpoint.
    A race or reuse of the same pipe name remains possible.
    """
    initial = discover_pipe()

    def request(path: str, timeout: float) -> tuple[int, bytes]:
        return get(path, timeout, expected_pipe=initial)

    return request
