"""Neutral presentation of local history; no rankings or cross-target merging."""
from datetime import UTC, datetime

from routemind.probe.compare import Comparison, ComparisonAttempt
from routemind.probe.matrix import TargetMatrix
from routemind.probe.repeat import RepeatResult
from routemind.store.local import DailyCoverage, HistoryPair, TargetHistory

LABELS = {'gstatic-http': 'Google HTTP', 'gstatic-https': 'Google HTTPS',
          'cloudflare-https': 'Cloudflare HTTPS'}


def format_target_history(history: tuple[TargetHistory, ...], days: int) -> str:
    lines = [f'过去 {days} 天，所选节点的已保存测量（按目标分别统计）：']
    for row in history:
        label = LABELS.get(row.target_key, '未知目标')
        if row.runs == 0:
            lines.append(f'{label}：没有已保存测量')
            continue
        median = f'{row.latest_median_ms:g} 毫秒' if row.latest_median_ms is not None else '无成功样本'
        when = (datetime.fromtimestamp(row.latest_at, UTC).strftime('%Y-%m-%d %H:%M UTC')
                if row.latest_at is not None else '时间未知')
        lines.append(f'{label}：{row.runs} 组，成功 {row.successes}/{row.attempts}；'
                     f'最近 {when} 成功样本中位数 {median}')
    lines.append('中位数只包含成功请求；各目标不可混合排名，旧记录可能使用保存时间，超时未知。')
    return '\n'.join(lines)


def format_history_pair(pair: HistoryPair, target_label: str) -> str:
    lines = [f'过去 {pair.a.days} 天，目标：{target_label}（已保存的完成测量）']
    for label, summary in (('A', pair.a), ('B', pair.b)):
        if summary.runs == 0:
            lines.append(f'节点 {label}：没有已保存测量')
            continue
        when = (datetime.fromtimestamp(summary.latest_at, UTC).strftime('%Y-%m-%d %H:%M UTC')
                if summary.latest_at is not None else '时间未知')
        median = (f'{summary.latest_median_ms:g} 毫秒' if summary.latest_median_ms is not None
                  else '无成功样本')
        lines.append(f'节点 {label}：{summary.runs} 组，成功 {summary.successes}/{summary.attempts}，'
                     f'HTTP 408/504 {summary.timeout_responses} 次；最近 {when} 成功样本中位数 {median}')
    lines.append('两边可能在不同时间测得，并非配对实验；只含已保存批次，旧记录可能使用保存时间，超时未知。')
    lines.append('中位数只包含成功请求，HTTP 408/504 不等于节点故障。')
    lines.append('不作排名或自动选路；结果不能代表下载速度或长期表现。')
    return '\n'.join(lines)


def format_comparison_rounds(comparison: Comparison) -> str:
    """Show completed rounds without names, rankings, or inferred winners."""
    def attempt(value: ComparisonAttempt) -> str:
        if value.delay_ms is not None:
            return f'{value.delay_ms} 毫秒'
        return f'HTTP {value.timeout_status}' if value.timeout_status in (408, 504) else '无结果'

    lines = []
    for index, round_result in enumerate(comparison.rounds, 1):
        order = 'A → B' if round_result.first == 'A' else 'B → A'
        lines.append(f'第 {index} 轮（{order}）：A {attempt(round_result.a)}；B {attempt(round_result.b)}')
    if lines:
        lines.append('同轮请求先后进行，并非同时；短时网络波动可能影响结果。')
    return '\n'.join(lines)


def format_sample_attempts(result: RepeatResult) -> str:
    """Show ordered in-memory evidence, without reconstructing old aggregates."""
    if not result.attempts:
        return ''
    lines = ['本次各次结果（按顺序，仅本次显示）：']
    for index, attempt in enumerate(result.attempts, 1):
        if attempt.delay_ms is not None:
            value = f'{attempt.delay_ms} 毫秒'
        elif attempt.timeout_status in (408, 504):
            value = f'HTTP {attempt.timeout_status}'
        else:
            value = '无结果'
        lines.append(f'第 {index} 次：{value}')
    lines.append('保存仅包含汇总，不包含各次结果。')
    return '\n'.join(lines)


def format_matrix_attempts(matrix: TargetMatrix) -> str:
    """Display the actual cross-target order; never infer it from aggregates."""
    if not matrix.attempts:
        return ''
    lines = ['本次各次结果（按实际顺序，仅本次显示）：']
    for index, item in enumerate(matrix.attempts, 1):
        attempt = item.result
        if attempt.delay_ms is not None:
            value = f'{attempt.delay_ms} 毫秒'
        elif attempt.timeout_status in (408, 504):
            value = f'HTTP {attempt.timeout_status}'
        else:
            value = '无结果'
        lines.append(f"第 {index} 次：{LABELS.get(item.target_key, '未知目标')}，{value}")
    lines.append('各目标依次测量，并非同时；本次多目标检查不保存。')
    return '\n'.join(lines)


def format_measurement_caveats(results: tuple[RepeatResult, ...]) -> str:
    """Explain what the controller reports without inferring target or node faults."""
    lines = [
        '延迟是内核返回的测速值，并非下载速度或对目标网页内容的独立验证。',
        'HTTP 408/504 是控制接口的响应状态，不等同于目标网站的 HTTP 状态。',
    ]
    if any(result.failures for result in results):
        lines.append('存在超时响应：中位数排除了这些请求，成功次数不同时不宜直接比较中位数。')
    return '\n'.join(lines)


def format_daily_coverage(rows: tuple[DailyCoverage, ...], target_label: str) -> str:
    lines = [f'节点 A，目标：{target_label}；按 UTC 日期，今天尚未结束：']
    for row in rows:
        day = datetime.fromtimestamp(row.day_start, UTC).strftime('%Y-%m-%d')
        if row.runs == 0:
            lines.append(f'{day}：无已保存记录（不代表失败）')
        else:
            lines.append(f'{day}：{row.runs} 组，成功 {row.successes}/{row.attempts}，'
                         f'控制接口 HTTP 408/504 {row.timeout_responses} 次')
    lines.append('仅含主动保存的完整测量，未测或未保存不可视为成功或失败；不代表全天可用性。')
    lines.append('旧记录可能使用保存时间且超时未知；系统时间不准也会影响日期。')
    return '\n'.join(lines)
