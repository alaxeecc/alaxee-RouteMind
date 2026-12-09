"""Desktop operations, separated from widgets to permit headless tests."""
import threading
from collections.abc import Callable
from datetime import UTC, datetime

from routemind.adapter.client import MihomoClient
from routemind.adapter.inventory import classify
from routemind.probe.activity import ActivityGate
from routemind.probe.compare import Comparison, compare_nodes
from routemind.probe.matrix import ROUNDS, TargetMatrix, check_targets
from routemind.probe.preflight import check_before_probe
from routemind.probe.repeat import RepeatResult, repeat_delay
from routemind.probe.targets import DEFAULT_TARGET, TARGETS
from routemind.reporting import (
    format_comparison_rounds,
    format_matrix_attempts,
    format_measurement_caveats,
    format_sample_attempts,
)
from routemind.store.local import NodeSummary

TARGET = TARGETS[DEFAULT_TARGET]


class Cancelled(Exception):
    """The user requested cancellation; no partial results should be shown or saved."""


def candidate_names(client: MihomoClient) -> list[str]:
    return sorted(e.name for e in classify(client.proxies()) if e.category == 'candidate')


def _wait(stop: threading.Event, seconds: float) -> None:
    if stop.wait(seconds):
        raise Cancelled()


def _preflight(client: MihomoClient, gate: ActivityGate, stop: threading.Event, names: tuple[str, ...],
               total: int, progress: Callable[[int, int], None] | None) -> Callable[[], None]:
    current = 0

    def before_each() -> None:
        nonlocal current
        if stop.is_set():
            raise Cancelled()
        check_before_probe(client, gate, *names)
        if stop.is_set():
            raise Cancelled()
        current += 1
        if progress is not None:
            progress(current, total)
        if stop.is_set():
            raise Cancelled()

    return before_each


def compare(client: MihomoClient, a: str, b: str, stop: threading.Event,
            target: str = DEFAULT_TARGET, *, progress: Callable[[int, int], None] | None = None) -> Comparison:
    if stop.is_set():
        raise Cancelled()
    if target not in TARGETS:
        raise ValueError('仅支持内置测试目标。')
    gate = ActivityGate(client, wait=lambda seconds: _wait(stop, seconds))
    before_each = _preflight(client, gate, stop, (a, b), 4, progress)
    result = compare_nodes(client, a, b, TARGETS[target], rounds=2,
                           wait=lambda seconds: _wait(stop, seconds), before_each=before_each)
    if stop.is_set():
        raise Cancelled()
    return result


def sample(client: MihomoClient, name: str, stop: threading.Event,
           target: str = DEFAULT_TARGET, *, progress: Callable[[int, int], None] | None = None) -> RepeatResult:
    if stop.is_set():
        raise Cancelled()
    if target not in TARGETS:
        raise ValueError('仅支持内置测试目标。')
    if name not in candidate_names(client):
        raise ValueError('节点已不存在或不再属于可测候选，请重新读取。')
    if stop.is_set():
        raise Cancelled()
    gate = ActivityGate(client, wait=lambda seconds: _wait(stop, seconds))
    before_each = _preflight(client, gate, stop, (name,), 3, progress)
    result = repeat_delay(client, name, TARGETS[target], count=3,
                          wait=lambda seconds: _wait(stop, seconds), before_each=before_each)
    if stop.is_set():
        raise Cancelled()
    return result



def matrix(client: MihomoClient, name: str, stop: threading.Event, *,
           progress: Callable[[int, int], None] | None = None) -> TargetMatrix:
    if stop.is_set():
        raise Cancelled()
    gate = ActivityGate(client, wait=lambda seconds: _wait(stop, seconds))
    before_each = _preflight(client, gate, stop, (name,), ROUNDS * len(TARGETS), progress)
    result = check_targets(client, name, wait=lambda seconds: _wait(stop, seconds), before_each=before_each)
    if stop.is_set():
        raise Cancelled()
    return result


def format_matrix(matrix_result: TargetMatrix) -> str:
    labels = {'gstatic-http': 'Google HTTP', 'gstatic-https': 'Google HTTPS',
              'cloudflare-https': 'Cloudflare HTTPS'}
    lines = []
    for item in matrix_result.results:
        result = item.result
        attempted = len(result.delays_ms) + result.failures
        median = f'{result.median_ms:g} 毫秒' if result.median_ms is not None else '无成功样本'
        lines.append(f"{labels.get(item.target_key, '未知目标')}：成功 {len(result.delays_ms)}/{attempted}，"
                     f'HTTP 408/504 {result.failures} 次，成功样本中位数 {median}')
    details = format_matrix_attempts(matrix_result)
    if details:
        lines.append(details)
    lines.append('中位数只包含成功请求；HTTP 408/504 不等于节点故障。')
    lines.append(format_measurement_caveats(tuple(item.result for item in matrix_result.results)))
    lines.append('目标不同不可混成统一分数；不能代表下载速度或长期表现。')
    return '\n'.join(lines)

def format_sample(result: RepeatResult) -> str:
    attempted = len(result.delays_ms) + result.failures
    median = f'{result.median_ms:g} 毫秒' if result.median_ms is not None else '无成功样本'
    details = format_sample_attempts(result)
    return (f'节点 A：成功 {len(result.delays_ms)}/{attempted}，'
            f'HTTP 408/504 {result.failures} 次，成功样本中位数 {median}\n'
            + (details + '\n' if details else '') +
            '中位数只包含成功请求；HTTP 408/504 不等于节点故障。\n'
            '只代表本次同一目标的延迟，不代表下载速度或长期排名。\n'
            + format_measurement_caveats((result,)))


def format_comparison(comparison: Comparison) -> str:
    lines = []
    for label, result in [('节点 A', comparison.a), ('节点 B', comparison.b)]:
        attempted = len(result.delays_ms) + result.failures
        median = f'{result.median_ms:g} 毫秒' if result.median_ms is not None else '无成功样本'
        lines.append(f'{label}：成功 {len(result.delays_ms)}/{attempted}，'
                     f'HTTP 408/504 {result.failures} 次，成功样本中位数 {median}')
    round_text = format_comparison_rounds(comparison)
    if round_text:
        lines.append(round_text)
    lines.append('中位数只包含成功请求；HTTP 408/504 不等于节点故障。')
    lines.append(format_measurement_caveats((comparison.a, comparison.b)))
    lines.append('仅反映本次同一目标的延迟，不代表下载速度或长期排名。')
    return '\n'.join(lines)


def format_summary(summary: NodeSummary) -> str:
    if not summary.attempts:
        return f'过去 {summary.days} 天没有已保存的测量。'
    lines = [(f'过去 {summary.days} 天：{summary.runs} 组，成功 '
              f'{summary.successes}/{summary.attempts}，HTTP 408/504 {summary.timeout_responses} 次'),
             '最近已保存测量的记录时间（UTC）：']
    for run in summary.recent:
        when = datetime.fromtimestamp(run.observed_at, UTC).strftime('%Y-%m-%d %H:%M')
        median = f'{run.median_ms:g} 毫秒' if run.median_ms is not None else '无成功样本'
        lines.append(f'{when}  成功 {run.successes}/{run.attempts}  成功样本中位数 {median}')
    lines.append('中位数只包含成功请求；仅含已保存的完成测量；旧记录可能使用保存时间，超时未知。')
    lines.append('HTTP 408/504 不等于节点故障，不代表长期表现。')
    return '\n'.join(lines)
