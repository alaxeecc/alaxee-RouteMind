"""One bounded, explicit shadow experiment against the current Selector member."""
import math
import secrets
from collections.abc import Callable, Sequence
from dataclasses import dataclass
from time import monotonic, sleep, time
from typing import Any

from routemind.adapter.client import MihomoClient
from routemind.adapter.inventory import classify
from routemind.policy.group_baseline import BaselineError, SelectorBaseline, read_selector
from routemind.policy.manual_advice import Advice, evaluate
from routemind.probe.activity import ActivityGate
from routemind.probe.compare import Comparison, compare_nodes
from routemind.probe.preflight import check_before_probe
from routemind.probe.targets import TARGETS

MAX_EXPERIMENT_SECONDS = 120.0


@dataclass(frozen=True, repr=False)
class ShadowResult:
    """Sensitive names are kept only in memory and omitted from repr."""
    current: str
    alternate: str
    comparison: Comparison
    advice: Advice
    completed_at: int
    run_id: str  # Random deduplication token; not a node or group identifier.
    baseline: SelectorBaseline  # Sensitive member names, held only in memory.


def run_shadow(
    client: MihomoClient,
    group: str,
    target: str,
    *,
    gate: ActivityGate,
    wait: Callable[[float], None] = sleep,
    choose: Callable[[Sequence[str]], str] = secrets.choice,
    clock: Callable[[], float] = monotonic,
    wall_clock: Callable[[], float] = time,
    expected: ShadowResult | None = None,
) -> ShadowResult:
    """Sample one random direct alternative against the current node, without writing.

    Caller acquires the session-local active-probe guard. Sampling an alternative
    is not a ranking and the policy is not calibrated or suitable for execution.
    """
    if not group or target not in TARGETS:
        raise BaselineError('请选择代理组和支持的固定测试目标。')
    start = clock()
    if not math.isfinite(start):
        raise BaselineError('无法确认实验计时，未发起测速。')
    proxies = client.proxies()
    value = proxies.get(group)
    if not isinstance(value, dict) or not isinstance(value.get('type'), str) or value['type'].lower() != 'selector':
        raise BaselineError('无法确认直接选择节点的 Selector 组，未发起测速。')
    current = value.get('now')
    members = value.get('all')
    if (not isinstance(current, str) or not current or not isinstance(members, list)
            or any(not isinstance(item, str) or not item for item in members)
            or len(set(members)) != len(members)):
        raise BaselineError('代理组当前项或成员无效，未发起测速。')
    candidates = {entry.name for entry in classify(proxies) if entry.category == 'candidate'}
    if current not in candidates or current not in members:
        raise BaselineError('组当前项不是可直接测量的候选节点，未发起测速。')
    alternatives = sorted(name for name in members if name != current and name in candidates)
    if not alternatives:
        raise BaselineError('组内没有其他可直接测量的候选节点，未发起测速。')
    if expected is not None and current != expected.current:
        raise BaselineError('代理组当前项发生变化，已停止后续实验。')
    alternate = choose(alternatives) if expected is None else expected.alternate
    if alternate not in alternatives:
        raise BaselineError('无法选择候选节点，未发起测速。')
    baseline = read_selector(proxies, group, current, alternate)
    if expected is not None and baseline != expected.baseline:
        raise BaselineError('代理组成员发生变化，已停止后续实验。')

    def check_age() -> None:
        elapsed = clock() - start
        if not math.isfinite(elapsed) or not 0 <= elapsed <= MAX_EXPERIMENT_SECONDS:
            raise BaselineError('实验用时过长或计时异常；本次对照已停止，不作建议。')

    def before_each() -> None:
        check_age()
        def validate_inventory(inventory: dict[str, Any]) -> None:
            if read_selector(inventory, group, current, alternate) != baseline:
                raise BaselineError('代理组当前项或成员发生变化；本次对照已停止，不作建议。')

        check_before_probe(client, gate, current, alternate, validate_inventory=validate_inventory)
        check_age()  # Preflight itself may take too long.

    comparison = compare_nodes(client, current, alternate, TARGETS[target], rounds=4,
                               timeout_ms=5000, wait=wait, before_each=before_each)
    check_age()
    if read_selector(client.proxies(), group, current, alternate) != baseline:
        raise BaselineError('代理组当前项或成员发生变化；本次对照已停止，不作建议。')
    check_age()  # The final baseline read must also fit the window.
    completed_at = int(wall_clock())
    return ShadowResult(current, alternate, comparison, evaluate(comparison), completed_at, secrets.token_hex(16), baseline)
