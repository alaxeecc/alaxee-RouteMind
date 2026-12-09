"""Entry-point preflight before each active request; no controller writes."""
import math
from collections.abc import Callable
from time import monotonic
from typing import Any

from routemind.adapter.client import MihomoClient
from routemind.adapter.inventory import require_candidate
from routemind.probe.activity import ActivityError, ActivityGate


def check_before_probe(client: MihomoClient, gate: ActivityGate, *names: str,
                       clock: Callable[[], float] = monotonic,
                       validate_inventory: Callable[[dict[str, Any]], None] | None = None) -> None:
    """Stop the entire operation if traffic is busy or a selected node changed type.

    A fresh inventory is checked after the traffic gate. This reduces, but does not
    eliminate, the race with configuration changes or identify same-name replacement.
    """
    gate.check()
    start = clock()
    proxies = client.proxies()
    elapsed = clock() - start
    if not math.isfinite(elapsed) or not 0 <= elapsed <= 2.0:
        raise ActivityError('节点盘点耗时异常，流量预检可能已过时，本次测量已停止。')
    for name in names:
        require_candidate(proxies, name)
    if validate_inventory is not None:
        validate_inventory(proxies)
