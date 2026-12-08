"""Neutral presentation of local history; no rankings or cross-target merging."""
from datetime import UTC, datetime

from routemind.store.local import TargetHistory

LABELS = {'gstatic-http': 'Google HTTP', 'gstatic-https': 'Google HTTPS',
          'cloudflare-https': 'Cloudflare HTTPS'}


def format_target_history(history: tuple[TargetHistory, ...], days: int) -> str:
    lines = [f'过去 {days} 天，所选节点的已保存测量（按目标分别统计）：']
    for row in history:
        label = LABELS.get(row.target_key, '未知目标')
        if row.runs == 0:
            lines.append(f'{label}：没有已保存测量')
            continue
        median = f'{row.latest_median_ms:g} 毫秒' if row.latest_median_ms is not None else '无成功样本'
        when = (datetime.fromtimestamp(row.latest_at, UTC).strftime('%Y-%m-%d %H:%M UTC')
                if row.latest_at is not None else '时间未知')
        lines.append(f'{label}：{row.runs} 组，成功 {row.successes}/{row.attempts}；'
                     f'最近 {when} 中位数 {median}')
    lines.append('各目标不可混合排名；仅含已保存测量，旧记录超时未知。')
    return '\n'.join(lines)
