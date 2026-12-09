"""Observe a directly selected A/B member of one Selector, never write to it."""
from dataclasses import dataclass
from typing import Any


class BaselineError(ValueError):
    """Privacy-safe explanation; never includes raw group or node names."""


@dataclass(frozen=True)
class SelectorBaseline:
    selected: str  # A or B, not a raw name
    members: frozenset[str]  # Held in memory only, to detect membership changes


def read_selector(proxies: dict[str, Any], group: str, a: str, b: str) -> SelectorBaseline:
    """Accept only a direct Selector with both A/B as members and current one of them."""
    if not group or not a or not b or a == b:
        raise BaselineError('请选择一个代理组和两个不同的节点。')
    value = proxies.get(group)
    if not isinstance(value, dict) or not isinstance(value.get('type'), str):
        raise BaselineError('无法确认代理组，已停止对照。')
    if value['type'].lower() != 'selector':
        raise BaselineError('只支持直接选择节点的 Selector 组，已停止对照。')
    members = value.get('all')
    if (not isinstance(members, list) or not members
            or any(not isinstance(item, str) or not item for item in members)
            or len(set(members)) != len(members)):
        raise BaselineError('代理组成员数据无效，已停止对照。')
    current = value.get('now')
    if not isinstance(current, str) or current not in (a, b) or a not in members or b not in members:
        raise BaselineError('当前选择不是两个节点之一，或节点不在该组中，已停止对照。')
    return SelectorBaseline('A' if current == a else 'B', frozenset(members))


def format_group_comparison(before: SelectorBaseline, after: SelectorBaseline, candidate: str | None) -> str:
    if before != after:
        return '代理组当前项或成员在对照前后发生变化，基线不可靠，本次不作选择。'
    if candidate is None:
        return (f'对照前后内核上报的当前项均为 {before.selected}；证据不足，不作选择。\n'
                '两次快照之间可能发生变化，不证明实际流量路径或控制者；未进行切换。')
    relation = '与当前项一致' if candidate == before.selected else '与当前项不同'
    return (f'对照前后内核上报的当前项均为 {before.selected}；试验建议 {candidate}，{relation}。\n'
            '两次快照之间可能发生变化，不证明实际流量路径或控制者；未进行切换。')
