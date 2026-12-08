"""Explicit one-shot environment check. No active probing or saved diagnostics."""
import importlib.util
from collections.abc import Callable
from contextlib import AbstractContextManager
from dataclasses import dataclass
from pathlib import Path

from routemind.adapter.client import MihomoClient
from routemind.adapter.inventory import classify
from routemind.adapter.overview import get_overview
from routemind.probe.guard import active_probe
from routemind.store.local import default_path, recent_runs


@dataclass(frozen=True)
class Check:
    name: str
    state: str  # ok, warning, error
    detail: str


@dataclass(frozen=True)
class DiagnosticReport:
    checks: tuple[Check, ...]

    @property
    def has_errors(self) -> bool:
        return any(c.state == 'error' for c in self.checks)


def check_environment(
    client: MihomoClient,
    *,
    store_path: Callable[[], Path] = default_path,
    probe_guard: Callable[[], AbstractContextManager[None]] = active_probe,
    tk_present: Callable[[], bool] = lambda: importlib.util.find_spec('tkinter') is not None,
) -> DiagnosticReport:
    """Do only explicitly requested, non-mutating checks; never return API payloads.

    The connection endpoint can contain private metadata and is parsed transiently.
    Status alone does not authenticate the peer or validate the running helper.
    """
    checks = []
    try:
        version = client.version().get('version')
        if not isinstance(version, str) or not version:
            raise ValueError('invalid version')
        checks.append(Check('内核连接', 'ok', '只读版本接口可访问。'))
    except Exception:  # noqa: BLE001 - don't leak sensitive payloads or environment paths
        checks.append(Check('内核连接', 'error', '无法读取内核版本，请确认 Clash Party 正在运行。'))
    try:
        entries = classify(client.proxies())
        count = sum(e.category == 'candidate' for e in entries)
        state = 'ok' if count >= 2 else 'warning'
        checks.append(Check('节点盘点', state, f'识别到 {count} 个候选节点；不显示名称。'))
    except Exception:  # noqa: BLE001 - do not expose untrusted API content
        checks.append(Check('节点盘点', 'error', '无法读取节点盘点。'))
    try:
        overview = get_overview(client)
        if overview.upload_bytes is None or overview.download_bytes is None:
            checks.append(Check('流量检查', 'error', '缺少累计流量计数，主动测量会停止。'))
        else:
            checks.append(Check('流量检查', 'ok', '可读取流量计数；是否忙碌须在测量时判断。'))
    except Exception:  # noqa: BLE001 - raw connection data is sensitive
        checks.append(Check('流量检查', 'error', '无法读取流量计数，主动测量会停止。'))
    try:
        with probe_guard():
            checks.append(Check('测量互斥', 'ok', '当前会话的协作锁可用。'))
    except Exception:  # noqa: BLE001 - prevent leaking local environment details
        checks.append(Check('测量互斥', 'error', '互斥锁不可用或已有测量正在运行。'))
    try:
        path = store_path()
        if not path.is_file():
            checks.append(Check('本地历史', 'ok', '尚未创建历史数据库；首次保存时创建。'))
        else:
            recent_runs(path, limit=1)
            checks.append(Check('本地历史', 'ok', '现有数据库可以读取。'))
    except Exception:  # noqa: BLE001 - no database paths, pseudonyms, or raw errors
        checks.append(Check('本地历史', 'warning', '无法读取本地历史；测量仍可不保存运行。'))
    try:
        present = tk_present()
        checks.append(Check('界面组件', 'ok' if present else 'warning',
                            'Tk 组件存在，窗口仍需实际验证。' if present else '未找到 Tk 组件。'))
    except Exception:  # noqa: BLE001 - diagnosis should not expose environment details
        checks.append(Check('界面组件', 'warning', '无法检查 Tk 组件。'))
    return DiagnosticReport(tuple(checks))


def format_report(report: DiagnosticReport) -> str:
    icons = {'ok': '正常', 'warning': '注意', 'error': '需处理'}
    lines = [f'{icons[c.state]} · {c.name}：{c.detail}' for c in report.checks]
    lines.append('此检查不测速、不保存连接明文，也不验证旧助手是否正常或管道身份。')
    return '\n'.join(lines)
