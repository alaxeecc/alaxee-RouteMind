"""Small, manual cross-target check of a single known node."""
from collections.abc import Callable
from dataclasses import dataclass
from time import sleep

from routemind.adapter.client import HTTPStatusError, MihomoClient
from routemind.adapter.inventory import require_candidate
from routemind.probe.repeat import RepeatAttempt, RepeatResult
from routemind.probe.targets import TARGETS

ROUNDS = 2
INTERVAL_SECONDS = 5
TIMEOUT_MS = 5000


@dataclass(frozen=True)
class TargetResult:
    target_key: str
    result: RepeatResult


@dataclass(frozen=True)
class TargetAttempt:
    target_key: str
    result: RepeatAttempt


@dataclass(frozen=True)
class TargetMatrix:
    results: tuple[TargetResult, ...]
    attempts: tuple[TargetAttempt, ...] = ()  # Actual order, in memory only.


def check_targets(client: MihomoClient, name: str, *, wait: Callable[[float], None] = sleep,
                  before_each: Callable[[], None] | None = None) -> TargetMatrix:
    """Measure each fixed target twice in alternating order; no storage or switching.

    At most six active requests, sequential, with five seconds between requests;
    caller adds the traffic preflight. Controller and activity errors abort the
    whole result. Timeout responses do not establish a node or service fault.
    """
    if not name:
        raise ValueError('请选择一个候选节点。')
    require_candidate(client.proxies(), name)
    keys = tuple(TARGETS)
    delays: dict[str, list[int]] = {key: [] for key in keys}
    failures = dict.fromkeys(keys, 0)
    requests = 0
    attempts: list[TargetAttempt] = []
    for round_index in range(ROUNDS):
        order = keys if round_index % 2 == 0 else tuple(reversed(keys))
        for key in order:
            if requests:
                wait(INTERVAL_SECONDS)
            if before_each is not None:
                before_each()
            try:
                delay = client.delay(name, TARGETS[key], TIMEOUT_MS)
                delays[key].append(delay)
                attempts.append(TargetAttempt(key, RepeatAttempt(delay)))
            except HTTPStatusError as exc:
                if exc.status not in (408, 504):
                    raise
                failures[key] += 1
                attempts.append(TargetAttempt(key, RepeatAttempt(None, exc.status)))
            requests += 1
    return TargetMatrix(tuple(TargetResult(key, RepeatResult(tuple(delays[key]), failures[key],
                                                              TARGETS[key], TIMEOUT_MS))
                              for key in keys), tuple(attempts))
