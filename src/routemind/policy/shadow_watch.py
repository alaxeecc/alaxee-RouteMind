"""A bounded foreground shadow observation, without persistence or route writes."""
import math
import time
from collections.abc import Callable
from contextlib import AbstractContextManager
from dataclasses import dataclass

from routemind.adapter.client import MihomoClient
from routemind.policy.shadow import ShadowResult, run_shadow
from routemind.probe.activity import ActivityGate
from routemind.probe.guard import active_probe
from routemind.probe.targets import TARGETS

BATCHES = 3
MULTI_TARGETS = ('gstatic-http', 'gstatic-https', 'cloudflare-https')
INTERVAL_SECONDS = 15 * 60
MAX_LATE_SECONDS = 60


@dataclass(frozen=True)
class WatchSummary:
    candidates: tuple[str | None, ...]
    targets: tuple[str, ...] = ()


def run_watch(
    client: MihomoClient, group: str, target: str, *,
    multi_target: bool = False,
    wait: Callable[[float], None] = time.sleep,
    clock: Callable[[], float] = time.monotonic,
    guard: Callable[[], AbstractContextManager[None]] = active_probe,
    experiment: Callable[..., ShadowResult] = run_shadow,
    gate_factory: Callable[[MihomoClient], ActivityGate] = ActivityGate,
    report: Callable[[int, str | None], None] = lambda _index, _candidate: None,
) -> WatchSummary:
    """Three batches on one pinned transport, with no catch-up or retries.

    Locks are acquired separately for each batch; outside software is not
    controlled. A late/early wakeup, membership/current change or any error
    stops the session, with no summary and no further probes.
    """
    if not group or target not in TARGETS:
        raise ValueError('请选择代理组和支持的固定测试目标。')
    targets = MULTI_TARGETS if multi_target else (target,) * BATCHES
    previous: ShadowResult | None = None
    outcomes: list[str | None] = []
    for index in range(BATCHES):
        if index:
            before = clock()
            if not math.isfinite(before):
                raise ValueError('等待计时异常，已停止后续实验。')
            wait(INTERVAL_SECONDS)
            elapsed = clock() - before
            if not math.isfinite(elapsed) or not INTERVAL_SECONDS <= elapsed <= INTERVAL_SECONDS + MAX_LATE_SECONDS:
                raise ValueError('等待时间异常或系统休眠，已停止后续实验；不会补测。')
        with guard():
            result = experiment(client, group, targets[index], gate=gate_factory(client), expected=previous)
        outcomes.append(result.advice.candidate)
        previous = result
        report(index + 1, result.advice.candidate)
    return WatchSummary(tuple(outcomes), targets)


def format_watch(summary: WatchSummary) -> str:
    diverse = len(set(summary.targets)) > 1
    if summary.candidates == ('B', 'B', 'B'):
        result = ('三个目标的各自单批均指向同一候选节点，出现跨目标延迟线索。' if diverse
                  else '三批均指向同一候选节点，出现重复延迟线索。')
    else:
        result = ('三个目标的结果不全指向候选节点，未形成跨目标延迟线索。' if diverse
                  else '三批结果不全指向候选节点，未形成重复延迟线索。')
    caveat = ('三个目标分时测量、各仅一批；其中两个是同一服务的 HTTP 和 HTTPS，并非独立来源。'
              if diverse else '仅比较一个随机候选和单一目标。')
    return (result + '\n' + caveat + '阈值未经校准，不代表真实体验。'
            '\n本次未保存、未切换；无法排除组在检查间变化或其他程序写入。')
