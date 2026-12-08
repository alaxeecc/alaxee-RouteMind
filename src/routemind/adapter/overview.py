"""Privacy-minimized one-shot connection overview; no per-connection data escapes."""
from dataclasses import dataclass
from typing import Any

from routemind.adapter.client import MihomoClient


@dataclass(frozen=True)
class Overview:
    active_count: int | None
    upload_bytes: int | None
    download_bytes: int | None
    memory_bytes: int | None


def _nonnegative_int(value: Any) -> int | None:
    if isinstance(value, bool) or not isinstance(value, int) or not 0 <= value <= (1 << 64) - 1:
        return None
    return value


def get_overview(client: MihomoClient) -> Overview:
    """GET raw connection data transiently, return only aggregate fields.

    Raw fields can include IPs, domains and processes; never log or persist them.
    Missing, null or malformed values are unknown rather than silently zero.
    """
    raw = client.connections()
    entries = raw.get('connections')
    return Overview(active_count=(len(entries) if isinstance(entries, list)
                                  and all(isinstance(item, dict) for item in entries) else None),
                    upload_bytes=_nonnegative_int(raw.get('uploadTotal')),
                    download_bytes=_nonnegative_int(raw.get('downloadTotal')),
                    memory_bytes=_nonnegative_int(raw.get('memory')))


def format_overview(overview: Overview) -> str:
    def amount(value: int | None) -> str:
        return '不可用' if value is None else f'{value / (1024 * 1024):.2f} MiB'

    count = '不可用' if overview.active_count is None else str(overview.active_count)
    return (f'当前连接数：{count}\n'
            f'内核上报累计上传：{amount(overview.upload_bytes)}；'
            f'累计下载：{amount(overview.download_bytes)}\n'
            f'内核上报内存：{amount(overview.memory_bytes)}\n'
            '仅显示本次快照汇总，不保存域名、地址或进程信息。')
