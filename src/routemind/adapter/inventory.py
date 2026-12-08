"""Conservative inventory classification; unknown entries are never treated as candidates."""
from dataclasses import dataclass
from typing import Any

# HTTP/SOCKS may point at local helper listeners, so they are deliberately unclassified.
NODE_TYPES = frozenset({'vless', 'vmess', 'trojan', 'shadowsocks', 'shadowsocksr',
                        'hysteria', 'hysteria2', 'tuic', 'wireguard', 'snell'})
GROUP_TYPES = frozenset({'selector', 'urltest', 'fallback', 'loadbalance', 'relay', 'smart'})
BUILTIN_TYPES = frozenset({'direct', 'reject', 'rejectdrop', 'pass', 'passrule', 'compatible', 'dns'})


@dataclass(frozen=True)
class Entry:
    name: str
    proxy_type: str
    category: str


def classify(proxies: dict[str, Any]) -> list[Entry]:
    entries = []
    for name, value in proxies.items():
        if not isinstance(name, str) or not isinstance(value, dict):
            continue
        raw_type = value.get('type')
        type_name = raw_type if isinstance(raw_type, str) else ''
        kind = type_name.lower()
        if kind in GROUP_TYPES or isinstance(value.get('all'), list):
            category = 'group'
        elif kind in BUILTIN_TYPES:
            category = 'builtin'
        elif kind in NODE_TYPES:
            category = 'candidate'
        else:
            category = 'other'
        entries.append(Entry(name, type_name or '未知', category))
    return entries


def require_candidate(proxies: dict[str, Any], name: str) -> None:
    """Fail closed for unknown types, built-ins, groups, and local helper entries."""
    if not name or not any(entry.name == name and entry.category == 'candidate'
                           for entry in classify(proxies)):
        raise ValueError('节点不存在或类型未列入候选；不会对组或未识别入口测速。')
