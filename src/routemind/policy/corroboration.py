"""Cautious, non-executing corroboration of repeated manually saved batches."""
from dataclasses import dataclass

from routemind.store.shadow import SavedBatch

MIN_BATCHES = 3
MIN_SPAN_SECONDS = 30 * 60
MAX_LATEST_AGE_SECONDS = 2 * 60 * 60
WINDOW_SECONDS = 24 * 60 * 60


@dataclass(frozen=True)
class Corroboration:
    repeated_hint: bool
    reason: str
    count: int


def assess_pair(rows: tuple[SavedBatch, ...], now: int) -> Corroboration:
    """Return a descriptive hint, not a route decision or proof of performance.

    Input must be one ordered current/alternative pair, one group, target and
    method. All records in a 24h window are considered; conflicting or missing
    results veto the hint. System clock is not authenticated.
    """
    if isinstance(now, bool) or not isinstance(now, int) or now < 0:
        return Corroboration(False, '无法确认当前时间。', 0)
    if any(not isinstance(row.observed_at, int) or isinstance(row.observed_at, bool)
           or row.observed_at < 0 or row.observed_at > now for row in rows):
        return Corroboration(False, '记录时间无效，不能核对。', len(rows))
    relevant = [row for row in rows if now - row.observed_at <= WINDOW_SECONDS]
    if not relevant:
        return Corroboration(False, '过去 24 小时没有可用批次。', 0)
    identities = {(row.current_id, row.alternate_id, row.target) for row in relevant}
    if len(identities) != 1:
        return Corroboration(False, '记录的节点或目标不一致。', len(relevant))
    if len(relevant) < MIN_BATCHES:
        return Corroboration(False, '符合条件的批次不足 3 次。', len(relevant))
    times = [row.observed_at for row in relevant]
    if len(set(times)) != len(times):
        return Corroboration(False, '记录时间重复，不能确认不同批次。', len(relevant))
    if any(row.candidate != 'B' for row in relevant):
        return Corroboration(False, '存在不同结论或弃权，不能确认一致。', len(relevant))
    if now - max(times) > MAX_LATEST_AGE_SECONDS:
        return Corroboration(False, '最近一批已超过 2 小时。', len(relevant))
    if max(times) - min(times) < MIN_SPAN_SECONDS:
        return Corroboration(False, '观察跨度不足 30 分钟。', len(relevant))
    return Corroboration(True, '多批次均指向候选节点，但仍仅是延迟线索。', len(relevant))


def format_corroboration(result: Corroboration) -> str:
    status = '发现重复延迟线索' if result.repeated_hint else '未形成重复延迟线索'
    return (f'{status}：{result.reason}（{result.count} 批）\n'
            '仅统计自愿保存的同一节点对、同一目标；随机抽样和选择性保存可能造成偏差。\n'
            '门槛未经校准，系统时间可能不准；不代表实际体验，也不会自动切换。')
