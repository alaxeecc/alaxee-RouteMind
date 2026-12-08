"""Bounded manual comparison; no background work, writes or route changes."""
from collections.abc import Callable
from dataclasses import dataclass
from time import sleep

from routemind.adapter.client import HTTPStatusError, MihomoClient
from routemind.adapter.inventory import classify
from routemind.probe.repeat import RepeatResult


@dataclass(frozen=True)
class ComparisonAttempt:
    delay_ms: int | None
    timeout_status: int | None = None


@dataclass(frozen=True)
class ComparisonRound:
    first: str  # A or B; second is the other node.
    a: ComparisonAttempt
    b: ComparisonAttempt


@dataclass(frozen=True)
class Comparison:
    a: RepeatResult
    b: RepeatResult
    rounds: tuple[ComparisonRound, ...] = ()


def compare_nodes(
    client: MihomoClient,
    name_a: str,
    name_b: str,
    url: str,
    *,
    rounds: int = 2,
    interval: float = 5,
    timeout_ms: int = 5000,
    wait: Callable[[float], None] = sleep,
    before_each: Callable[[], None] | None = None,
) -> Comparison:
    """Measure two recognized nodes in AB, BA order with one request at a time.

    Only completed comparisons are returned. HTTP 408/504 count as timeout
    responses, not proof of a node fault. Any other error aborts the comparison.
    Per-run budgets do not coordinate with old helpers or other tools; entry points
    use a session-local cooperative guard for participating RouteMind processes.
    """
    if not name_a or not name_b or name_a == name_b:
        raise ValueError('请指定两个不同的节点。')
    if isinstance(rounds, bool) or not isinstance(rounds, int) or not 1 <= rounds <= 5:
        raise ValueError('测量轮数须在 1–5 之间。')
    if not 5 <= interval <= 60:
        raise ValueError('测量间隔须在 5–60 秒之间。')
    if isinstance(timeout_ms, bool) or not isinstance(timeout_ms, int) or not 100 <= timeout_ms <= 30000:
        raise ValueError('超时须在 100–30000 毫秒之间。')
    candidates = {e.name for e in classify(client.proxies()) if e.category == 'candidate'}
    if name_a not in candidates or name_b not in candidates:
        raise ValueError('节点不存在或类型未列入候选；不会对组或未识别入口测速。')
    delays: list[list[int]] = [[], []]
    failures = [0, 0]
    completed_rounds: list[ComparisonRound] = []
    count = 0
    for round_index in range(rounds):
        order = (0, 1) if round_index % 2 == 0 else (1, 0)
        attempts: dict[int, ComparisonAttempt] = {}
        for index in order:
            if count:
                wait(interval)
            if before_each is not None:
                before_each()
            try:
                delay = client.delay((name_a, name_b)[index], url, timeout_ms)
                delays[index].append(delay)
                attempts[index] = ComparisonAttempt(delay)
            except HTTPStatusError as exc:
                if exc.status not in (408, 504):
                    raise
                failures[index] += 1
                attempts[index] = ComparisonAttempt(None, exc.status)
            count += 1
        completed_rounds.append(ComparisonRound('A' if order[0] == 0 else 'B', attempts[0], attempts[1]))
    return Comparison(RepeatResult(tuple(delays[0]), failures[0], url, timeout_ms),
                      RepeatResult(tuple(delays[1]), failures[1], url, timeout_ms), tuple(completed_rounds))
