"""Explicitly requested, sequential L1 measurements; no storage or switching."""
from collections.abc import Callable
from dataclasses import dataclass
from statistics import median
from time import sleep, time

from routemind.adapter.client import HTTPStatusError, MihomoClient
from routemind.probe.targets import DEFAULT_TARGET, TARGETS


@dataclass(frozen=True)
class RepeatAttempt:
    delay_ms: int | None
    timeout_status: int | None = None


@dataclass(frozen=True)
class RepeatResult:
    delays_ms: tuple[int, ...]
    failures: int
    target: str = TARGETS[DEFAULT_TARGET]
    timeout_ms: int = 5000
    attempts: tuple[RepeatAttempt, ...] = ()  # In-memory only; old summaries have no sequence.
    completed_at: int | None = None  # UTC epoch seconds, captured after the last response.

    @property
    def median_ms(self) -> float | None:
        return median(self.delays_ms) if self.delays_ms else None


def repeat_delay(
    client: MihomoClient,
    name: str,
    url: str,
    *,
    count: int = 3,
    interval: float = 5,
    timeout_ms: int = 5000,
    wait: Callable[[float], None] = sleep,
    before_each: Callable[[], None] | None = None,
) -> RepeatResult:
    """Run at most ten measurements, sequentially, without background activity.

    Only HTTP 408/504 are counted as per-attempt timeouts. Other API failures and
    pipe failures abort the run, avoiding mislabelling controller outages as node failures.
    """
    if not name or not 1 <= count <= 10:
        raise ValueError('节点名不能为空，测量次数须在 1–10 之间。')
    if not 2 <= interval <= 60:
        raise ValueError('测量间隔须在 2–60 秒之间。')
    if not 100 <= timeout_ms <= 30000:
        raise ValueError('超时须在 100–30000 毫秒之间。')
    delays = []
    attempts = []
    failures = 0
    for index in range(count):
        if index:
            wait(interval)
        if before_each is not None:
            before_each()
        try:
            delay = client.delay(name, url, timeout_ms)
            delays.append(delay)
            attempts.append(RepeatAttempt(delay))
        except HTTPStatusError as exc:
            if exc.status not in (408, 504):
                raise
            failures += 1
            attempts.append(RepeatAttempt(None, exc.status))
    return RepeatResult(tuple(delays), failures, url, timeout_ms, tuple(attempts), int(time()))
