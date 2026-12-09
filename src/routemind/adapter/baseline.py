"""Manual, read-only snapshot of controller-reported proxy group selections."""
from dataclasses import dataclass
from typing import Any

from routemind.adapter.client import MihomoClient
from routemind.adapter.inventory import classify
from routemind.terminal import safe_terminal_text

MAX_GROUPS = 80
MAX_LABEL = 120


@dataclass(frozen=True)
class GroupSelection:
    name: str
    group_type: str
    reported_current: str | None


@dataclass(frozen=True)
class BaselineSnapshot:
    groups: tuple[GroupSelection, ...]
    total_groups: int


def get_baseline(client: MihomoClient) -> BaselineSnapshot:
    """One /proxies read. A reported current item is not proof of routed traffic."""
    proxies = client.proxies()
    entries = sorted((entry for entry in classify(proxies) if entry.category == 'group'),
                     key=lambda entry: entry.name)
    groups = []
    for entry in entries[:MAX_GROUPS]:
        value: Any = proxies[entry.name]
        current = value.get('now')
        groups.append(GroupSelection(entry.name, entry.proxy_type,
                                     current if isinstance(current, str) and current else None))
    return BaselineSnapshot(tuple(groups), len(entries))


def _label(value: str) -> str:
    # Bound before escaping, since malicious names may expand severalfold.
    shortened = value[:MAX_LABEL]
    return safe_terminal_text(shortened) + ('…' if len(value) > MAX_LABEL else '')


def format_baseline(snapshot: BaselineSnapshot, *, show_names: bool = False) -> str:
    lines = [f'本次快照：内核返回 {snapshot.total_groups} 个代理组。']
    if show_names:
        for group in snapshot.groups:
            current = _label(group.reported_current) if group.reported_current is not None else '未提供或无效'
            lines.append(f'{_label(group.name)}（{_label(group.group_type)}）：内核上报当前项 {current}')
        if snapshot.total_groups > len(snapshot.groups):
            lines.append(f'仅显示前 {len(snapshot.groups)} 个，其他组未显示。')
        lines.append('组名和当前项仅显示在本机，请勿分享截图或输出。')
    else:
        lines.append('为保护隐私，未显示组名和当前项。')
    lines.append('这是一次只读快照，不测速、不保存、不切换；当前项可能是其他代理组。')
    lines.append('上报当前项不证明实际流量经过它，也不证明由哪个程序控制或一直保持不变。')
    return '\n'.join(lines)
