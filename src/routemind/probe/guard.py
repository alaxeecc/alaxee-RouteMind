"""Cooperative, session-local exclusion for RouteMind's active probes on Windows.

This is a load-control convenience, not an authentication or security boundary.
It does not coordinate with old versions, other software, or other Windows sessions.
"""
import sys
from collections.abc import Iterator
from contextlib import contextmanager
from typing import Any

MUTEX_NAME = r'Local\ALAXEE.RouteMind.ActiveProbe.v1'


class ProbeGuardError(Exception):
    pass


def _windows_api() -> tuple[Any, Any]:
    if sys.platform != 'win32':
        raise ProbeGuardError('主动探测保护仅支持 Windows。')
    try:
        import pywintypes
        import win32event
    except ImportError as exc:
        raise ProbeGuardError('主动探测保护不可用，请检查 Windows 依赖。') from exc
    return pywintypes, win32event


@contextmanager
def active_probe() -> Iterator[None]:
    """Fail immediately if another participating process is already probing."""
    pywintypes, api = _windows_api()
    handle = None
    acquired = False
    try:
        try:
            handle = api.CreateMutex(None, False, MUTEX_NAME)
            status = api.WaitForSingleObject(handle, 0)
            if status == api.WAIT_TIMEOUT:
                raise ProbeGuardError('另一个 RouteMind 测量正在运行，请稍后再试。')
            if status == api.WAIT_ABANDONED:
                acquired = True
                raise ProbeGuardError('上一次测量异常中断；请等待后重新尝试。')
            if status != api.WAIT_OBJECT_0:
                raise ProbeGuardError('无法确认主动探测保护状态。')
            acquired = True
        except pywintypes.error as exc:
            raise ProbeGuardError('无法取得主动探测保护，请检查 Windows 权限。') from exc
        yield
    finally:
        if handle is not None:
            try:
                try:
                    if acquired:
                        api.ReleaseMutex(handle)
                finally:
                    handle.Close()
            except pywintypes.error as exc:
                raise ProbeGuardError('释放主动探测保护失败。') from exc
