"""Conservative experimental A/B delay advice; pure and non-executing."""
from dataclasses import dataclass
from statistics import median

from routemind.probe.compare import Comparison
from routemind.probe.targets import TARGETS

# Heuristics for an exploratory prototype, not statistically calibrated thresholds.
REQUIRED_ROUNDS = 4
MIN_ROUND_WINS = 3
MIN_DIFFERENCE_MS = 100
MIN_RELATIVE_DIFFERENCE = 0.20


@dataclass(frozen=True)
class Advice:
    candidate: str | None  # A, B, or abstain; never a node name or a routing command.
    reason: str
    rounds: int
    wins_a: int = 0
    wins_b: int = 0
    median_difference_ms: float | None = None  # B minus A, signed.


def evaluate(comparison: Comparison) -> Advice:
    """Evaluate exactly four complete, balanced rounds of the same target.

    No time-series extrapolation, background work, mutations or node access.
    The input is a fresh manual batch; caller must not pass stale historical data.
    """
    rounds = comparison.rounds
    n = len(rounds)
    if n != REQUIRED_ROUNDS:
        return Advice(None, '需要恰好 4 个完整的交替对照轮次。', n)
    if (comparison.a.target != comparison.b.target or comparison.a.target not in TARGETS.values()
            or comparison.a.timeout_ms != 5000 or comparison.b.timeout_ms != 5000):
        return Advice(None, '测试目标或超时条件不一致，无法比较。', n)
    if [r.first for r in rounds] != ['A', 'B', 'A', 'B']:
        return Advice(None, '对照顺序不完整或不平衡。', n)
    values_a: list[int] = []
    values_b: list[int] = []
    for row in rounds:
        for attempt, values in ((row.a, values_a), (row.b, values_b)):
            delay = attempt.delay_ms
            if (attempt.timeout_status is not None or isinstance(delay, bool)
                    or not isinstance(delay, int) or delay < 0):
                return Advice(None, '存在超时、缺失或无效数据，暂不建议。', n)
            values.append(delay)
    if (comparison.a.failures != 0 or comparison.b.failures != 0
            or tuple(values_a) != comparison.a.delays_ms or tuple(values_b) != comparison.b.delays_ms):
        return Advice(None, '逐轮数据与汇总不一致，暂不建议。', n)
    wins_a = sum(a < b for a, b in zip(values_a, values_b, strict=True))
    wins_b = sum(b < a for a, b in zip(values_a, values_b, strict=True))
    delta = float(median([b - a for a, b in zip(values_a, values_b, strict=True)]))
    candidate = 'A' if wins_a >= MIN_ROUND_WINS else 'B' if wins_b >= MIN_ROUND_WINS else None
    if candidate is None:
        return Advice(None, '逐轮结果不够一致，暂不建议。', n, wins_a, wins_b, delta)
    slower_median = median(values_b if candidate == 'A' else values_a)
    improvement = delta if candidate == 'A' else -delta
    if improvement < MIN_DIFFERENCE_MS or improvement < MIN_RELATIVE_DIFFERENCE * slower_median:
        return Advice(None, '延迟差距未达到试验阈值，暂不建议。', n, wins_a, wins_b, delta)
    return Advice(candidate, '单一目标的本批延迟满足试验阈值。', n, wins_a, wins_b, delta)


def format_advice(advice: Advice, *, group_checked: bool = False) -> str:
    if advice.candidate is None:
        headline = f'试验建议：不作选择。{advice.reason}'
    else:
        headline = f'试验建议：节点 {advice.candidate}。{advice.reason}'
    lines = [headline]
    if advice.median_difference_ms is not None:
        lines.append(f'逐轮较低延迟次数：A {advice.wins_a}/{advice.rounds}，B {advice.wins_b}/{advice.rounds}；'
                     f'配对差值中位数（B 减 A）：{advice.median_difference_ms:g} 毫秒。')
    lines.append('仅基于本次单目标延迟；阈值尚未校准，不代表网页、视频或下载体验。')
    lines.append('两次请求不同时，旧助手及网络波动可能影响结果；没有自动切换。'
                 if group_checked else
                 '两次请求不同时，旧助手及网络波动可能影响结果；没有读取当前组或自动切换。')
    return '\n'.join(lines)
