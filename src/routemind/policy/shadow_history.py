"""Describe repeated saved experiments without conflating distinct node pairs."""
from collections import defaultdict
from datetime import UTC, datetime

from routemind.store.shadow import SavedBatch


def format_shadow_history(batches: tuple[SavedBatch, ...], days: int) -> str:
    lines = [f'过去 {days} 天的已保存完整影子实验（最多显示最近 1000 批）：']
    grouped: dict[tuple[str, str, str], list[SavedBatch]] = defaultdict(list)
    for batch in batches:
        grouped[(batch.current_id, batch.alternate_id, batch.target)].append(batch)
    if not grouped:
        lines.append('没有符合条件的已保存实验。')
    for (current, alternative, target), rows in sorted(grouped.items()):
        a = sum(row.candidate == 'A' for row in rows)
        b = sum(row.candidate == 'B' for row in rows)
        no = sum(row.candidate is None for row in rows)
        latest = max(row.observed_at for row in rows)
        when = datetime.fromtimestamp(latest, UTC).strftime('%Y-%m-%d %H:%M UTC')
        lines.append(f'当前 {current[:12]} / 候选 {alternative[:12]} / 目标 {target}：'
                     f'{len(rows)} 批；建议当前 {a}，建议候选 {b}，弃权 {no}；最近 {when}')
    lines.append('仅含用户保存的完成实验；选择性保存和随机抽样会影响结果，不能代表全天体验。')
    lines.append('阈值未经校准，不排名、不自动切换；伪名仍属敏感信息，请勿分享。')
    return '\n'.join(lines)
