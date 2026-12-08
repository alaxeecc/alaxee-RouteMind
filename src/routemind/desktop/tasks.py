"""Desktop operations, separated from widgets to permit headless tests."""
from routemind.adapter.client import MihomoClient
from routemind.adapter.inventory import classify
from routemind.probe.compare import Comparison, compare_nodes

TARGET = 'http://www.gstatic.com/generate_204'


def candidate_names(client: MihomoClient) -> list[str]:
    return sorted(e.name for e in classify(client.proxies()) if e.category == 'candidate')


def compare(client: MihomoClient, a: str, b: str) -> Comparison:
    return compare_nodes(client, a, b, TARGET)


def format_comparison(comparison: Comparison) -> str:
    lines = []
    for label, result in [('节点 A', comparison.a), ('节点 B', comparison.b)]:
        attempted = len(result.delays_ms) + result.failures
        median = f'{result.median_ms:g} 毫秒' if result.median_ms is not None else '无成功样本'
        lines.append(f'{label}：成功 {len(result.delays_ms)}/{attempted}，'
                     f'HTTP 408/504 {result.failures} 次，中位数 {median}')
    lines.append('仅反映本次同一目标的延迟，不代表下载速度或长期排名。')
    return '\n'.join(lines)
