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
# Slow snapshot responses or a badly delayed sampling interval are not reliable.
MAX_SNAPSHOT_SECONDS = 2.0
MIN_INTERVAL_SECONDS = 0.9
MAX_INTERVAL_SECONDS = 2.0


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
        first_start = self.clock()
        first = get_overview(self.client)
        first_end = self.clock()
        if first.upload_bytes is None or first.download_bytes is None:
            raise ActivityError('无法判断当前流量状态，本次测量已停止。')
        self.wait(SAMPLE_SECONDS)
        second_start = self.clock()
        second = get_overview(self.client)
        second_end = self.clock()
        # Counters were sampled sometime during each request. The shortest
        # possible interval (first response to second request) is conservative:
        # a slow response must not dilute a busy rate into an idle one.
        durations = (first_end - first_start, second_start - first_end,
                     second_end - second_start)
        first_duration, elapsed, second_duration = durations
        if (not all(math.isfinite(value) for value in durations) or
                not 0 <= first_duration <= MAX_SNAPSHOT_SECONDS or
                not MIN_INTERVAL_SECONDS <= elapsed <= MAX_INTERVAL_SECONDS or
                not 0 <= second_duration <= MAX_SNAPSHOT_SECONDS or
                second.upload_bytes is None or second.download_bytes is None):
            raise ActivityError('流量快照耗时异常或数据不可用，本次测量已停止。')
        upload = second.upload_bytes - first.upload_bytes
        download = second.download_bytes - first.download_bytes
        if upload < 0 or download < 0:
            raise ActivityError('内核流量计数发生重置，本次测量已停止。')
        if download / elapsed >= DOWNLOAD_LIMIT_BPS or upload / elapsed >= UPLOAD_LIMIT_BPS:
            raise ActivityError('检测到较高的内核流量，本次测量已停止；请稍后手动重试。')
