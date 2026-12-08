"""Conservative per-probe traffic gate; no history, domains or process details."""
import math
import time
from collections.abc import Callable

from routemind.adapter.client import MihomoClient
from routemind.adapter.overview import get_overview

# Aggregate core counters, not per-app downloads. These are conservative initial
# defaults, not verified measures of the user's available bandwidth.
DOWNLOAD_LIMIT_BPS = 1024 * 1024
UPLOAD_LIMIT_BPS = 512 * 1024
SAMPLE_SECONDS = 1.0


class ActivityError(Exception):
    pass


class ActivityGate:
    def __init__(self, client: MihomoClient, *, wait: Callable[[float], None] = time.sleep,
                 clock: Callable[[], float] = time.monotonic):
        self.client = client
        self.wait = wait
        self.clock = clock

    def check(self) -> None:
        """Read two snapshots and fail closed on busy traffic or indeterminate counters."""
        first = get_overview(self.client)
        if first.upload_bytes is None or first.download_bytes is None:
            raise ActivityError('无法判断当前流量状态，本次测量已停止。')
        start = self.clock()
        self.wait(SAMPLE_SECONDS)
        second = get_overview(self.client)
        elapsed = self.clock() - start
        if (not math.isfinite(elapsed) or elapsed <= 0 or
                second.upload_bytes is None or second.download_bytes is None):
            raise ActivityError('无法判断当前流量状态，本次测量已停止。')
        upload = second.upload_bytes - first.upload_bytes
        download = second.download_bytes - first.download_bytes
        if upload < 0 or download < 0:
            raise ActivityError('内核流量计数发生重置，本次测量已停止。')
        if download / elapsed >= DOWNLOAD_LIMIT_BPS or upload / elapsed >= UPLOAD_LIMIT_BPS:
            raise ActivityError('检测到较高的内核流量，本次测量已停止；请稍后手动重试。')
