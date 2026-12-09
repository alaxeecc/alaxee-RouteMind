"""Explicit, local-only command line interface."""
import argparse
import sys
import time
from datetime import UTC, datetime
from typing import Any

from routemind.adapter import pipe
from routemind.adapter.baseline import format_baseline, get_baseline
from routemind.adapter.client import ApiError, MihomoClient
from routemind.adapter.inventory import classify, require_candidate
from routemind.adapter.overview import format_overview, get_overview
from routemind.adapter.pipe import PipeError
from routemind.diagnostics.selftest import check_environment, format_report
from routemind.policy.corroboration import assess_pair, format_corroboration
from routemind.policy.group_baseline import BaselineError, format_group_comparison, read_selector
from routemind.policy.manual_advice import evaluate, format_advice
from routemind.policy.shadow import run_shadow
from routemind.policy.shadow_watch import format_watch, run_watch
from routemind.probe.activity import ActivityError, ActivityGate
from routemind.probe.compare import compare_nodes
from routemind.probe.guard import ProbeGuardError, active_probe
from routemind.probe.matrix import ROUNDS, check_targets
from routemind.probe.preflight import check_before_probe
from routemind.probe.repeat import repeat_delay
from routemind.probe.targets import DEFAULT_TARGET, TARGET_IDS, TARGETS
from routemind.reporting import (
    format_comparison_rounds,
    format_daily_coverage,
    format_history_pair,
    format_matrix_attempts,
    format_measurement_caveats,
    format_sample_attempts,
    format_target_history,
)
from routemind.store.local import (
    StoreError,
    clear_history,
    default_path,
    recent_runs,
    save_run,
    summarize_daily,
    summarize_node,
    summarize_pair,
    summarize_targets,
)
from routemind.store.shadow import (
    clear_shadow,
    default_shadow_path,
    read_pair,
    read_shadow,
    save_shadow,
)
from routemind.terminal import safe_terminal_text

TARGET = TARGETS[DEFAULT_TARGET]


def _shadow_client() -> MihomoClient:
    """Pin the pipe name only for the lifetime of one manual experiment."""
    return MihomoClient(pipe.pinned_transport())


def main() -> int:
    parser = argparse.ArgumentParser(prog='routemind', description='Mihomo 只读诊断（Windows 命名管道）')
    sub = parser.add_subparsers(dest='command', required=True)
    sub.add_parser('version', help='读取内核版本')
    sub.add_parser('gui', help='打开手动只读桌面预览')
    sub.add_parser('overview', help='读取一次连接数量和汇总，不存明文')
    baseline = sub.add_parser('routing-baseline', help='只读查看当前代理组快照，不测速或切换')
    baseline.add_argument('--show-names', action='store_true', help='仅在本机显示敏感组名和当前项')
    sub.add_parser('check', help='只读检查运行环境，不主动测速')
    nodes = sub.add_parser('nodes', help='列出节点名称和类型（仅在本机显示）')
    nodes.add_argument('--show-names', action='store_true', help='明确允许在终端显示节点名')
    inventory = sub.add_parser('inventory', help='保守分类代理条目，不发起测速')
    inventory.add_argument('--show-names', action='store_true', help='仅本机展示候选节点名')
    delay = sub.add_parser('delay', help='手动发起一次节点延迟测试')
    delay.add_argument('name', help='节点名称，不要包含订阅地址或凭据')
    delay.add_argument('--timeout', type=int, default=5000, help='超时毫秒，100–30000，默认 5000')
    delay.add_argument('--target', choices=tuple(TARGETS), default=DEFAULT_TARGET, help='固定测试目标')
    compare_parser = sub.add_parser('compare', help='手动比较两个候选节点，不保存、不切换')
    compare_parser.add_argument('node_a', help='第一个节点名称')
    compare_parser.add_argument('node_b', help='第二个节点名称')
    compare_parser.add_argument('--advice', action='store_true',
                                help='试验性仅建议：必须 --rounds 4、超时 5000，不切换')
    compare_parser.add_argument('--group', help='仅配合 --advice：只读核对 Selector 当前项（本机敏感名称）')
    compare_parser.add_argument('--rounds', type=int, default=2, help='每个节点次数，1–5，默认 2')
    compare_parser.add_argument('--interval', type=float, default=5, help='测量间隔秒，5–60，默认 5')
    compare_parser.add_argument('--timeout', type=int, default=5000, help='单次超时毫秒，默认 5000')
    compare_parser.add_argument('--target', choices=tuple(TARGETS), default=DEFAULT_TARGET,
                                help='固定测试目标，默认 gstatic-http')
    shadow = sub.add_parser('shadow', help='手动将当前节点与一个随机候选作只读试验，不切换')
    shadow.add_argument('group', help='Selector 组名称（敏感，不要分享）')
    shadow.add_argument('--target', choices=tuple(TARGETS), default=DEFAULT_TARGET, help='固定测试目标')
    shadow.add_argument('--save', action='store_true', help='显式保存本次伪名化成对实验到本机')
    shadow.add_argument('--show-names', action='store_true', help='仅在本机显示当前和候选节点名称')
    watch = sub.add_parser('shadow-watch', help='限时自动观察同一节点对，不保存、不切换')
    watch.add_argument('group', help='Selector 组名称（敏感，不要分享）')
    watch_mode = watch.add_mutually_exclusive_group()
    watch_mode.add_argument('--target', choices=tuple(TARGETS), help='三个批次使用同一个固定目标')
    watch_mode.add_argument('--multi-target', action='store_true', help='三个批次分别使用不同固定目标')
    review = sub.add_parser('shadow-history', help='只读查看同组已保存影子实验，不测速')
    review.add_argument('group', help='Selector 组名称（敏感，不要分享）')
    review.add_argument('--days', type=int, default=7, help='统计过去 1–30 天，默认 7 天')
    clear_shadow_parser = sub.add_parser('clear-shadow', help='清空独立的影子实验记录')
    clear_shadow_parser.add_argument('--confirm', action='store_true', help='确认清空影子实验记录')
    matrix = sub.add_parser('check-targets', help='手动检查同一节点对三个固定目标的延迟')
    matrix.add_argument('name', help='节点名称，不要包含订阅地址或凭据')
    sub.add_parser('history', help='读取本机最近的去标识化样本汇总')
    clear = sub.add_parser('clear-history', help='删除单节点历史（不含影子记录，不保证物理擦除）')
    clear.add_argument('--confirm', action='store_true', help='确认清空所有本地测量记录')
    target_history = sub.add_parser('target-history', help='分别查看一个节点各目标的本地历史')
    target_history.add_argument('name', help='节点名称，不要包含订阅地址或凭据')
    target_history.add_argument('--days', type=int, default=7, help='统计过去 1–30 天，默认 7 天')
    pair = sub.add_parser('compare-history', help='只读并列两个节点的已保存历史，不测速或排名')
    pair.add_argument('node_a', help='第一个节点名称')
    pair.add_argument('node_b', help='第二个节点名称')
    pair.add_argument('--days', type=int, default=7, help='统计过去 1–30 天，默认 7 天')
    pair.add_argument('--target', choices=tuple(TARGETS), default=DEFAULT_TARGET, help='固定测试目标')
    daily = sub.add_parser('daily-history', help='只读查看节点每天是否有已保存记录')
    daily.add_argument('name', help='节点名称，不要包含订阅地址或凭据')
    daily.add_argument('--days', type=int, default=7, help='UTC 日历天数 1–30，含今日，默认 7')
    daily.add_argument('--target', choices=tuple(TARGETS), default=DEFAULT_TARGET, help='固定测试目标')
    stats = sub.add_parser('stats', help='查看一个节点近期已保存的汇总')
    stats.add_argument('name', help='节点名称，不要包含订阅地址或凭据')
    stats.add_argument('--days', type=int, default=7, help='统计过去 1–30 天，默认 7 天')
    stats.add_argument('--target', choices=tuple(TARGETS), default=DEFAULT_TARGET, help='固定测试目标')
    sample = sub.add_parser('sample', help='手动对单个节点进行有限次数的顺序测量')
    sample.add_argument('name', help='节点名称，不要包含订阅地址或凭据')
    sample.add_argument('--count', type=int, default=3, help='次数，1–10，默认 3')
    sample.add_argument('--interval', type=float, default=5, help='间隔秒，2–60，默认 5')
    sample.add_argument('--timeout', type=int, default=5000, help='单次超时毫秒，默认 5000')
    sample.add_argument('--save', action='store_true', help='保存去标识化的本次汇总到本机数据库')
    sample.add_argument('--target', choices=tuple(TARGETS), default=DEFAULT_TARGET, help='固定测试目标')
    args = parser.parse_args()
    client = MihomoClient()
    try:
        if args.command == 'gui':
            from routemind.desktop.app import GuiError, launch
            try:
                return launch()
            except GuiError as exc:
                print(f'失败: {exc}', file=sys.stderr)
                return 1
        if args.command == 'version':
            value = client.version()
            version = value.get('version')
            print(f"版本: {safe_terminal_text(version) if isinstance(version, str) else '未知'}")
        elif args.command == 'check':
            report = check_environment(client)
            print(format_report(report))
            return 1 if report.has_errors else 0
        elif args.command == 'overview':
            print(format_overview(get_overview(client)))
        elif args.command == 'routing-baseline':
            print(format_baseline(get_baseline(client), show_names=args.show_names))
        elif args.command == 'nodes':
            proxies = client.proxies()
            print(f'条目数: {len(proxies)}')
            if args.show_names:
                for name, value in sorted(proxies.items()):
                    if isinstance(value, dict):
                        proxy_type = value.get('type')
                        label = safe_terminal_text(proxy_type) if isinstance(proxy_type, str) else '未知'
                        print(f'{safe_terminal_text(name)}\t{label}')
        elif args.command == 'inventory':
            entries = classify(client.proxies())
            counts = {kind: sum(e.category == kind for e in entries)
                      for kind in ('candidate', 'group', 'builtin', 'other')}
            print(f"候选节点: {counts['candidate']}；代理组: {counts['group']}；"
                  f"内置条目: {counts['builtin']}；其他/未识别: {counts['other']}")
            print('候选仅按类型初筛，并非安全或可用性认证；其他类型不会自动测速。')
            if args.show_names:
                for entry in sorted(entries, key=lambda e: e.name):
                    if entry.category == 'candidate':
                        print(f'{safe_terminal_text(entry.name)}\t{safe_terminal_text(entry.proxy_type)}')
        elif args.command == 'clear-history':
            if not args.confirm:
                raise ValueError('请确认要清空所有本地测量记录，再使用 --confirm。')
            count = clear_history(default_path())
            print(f'已删除 {count} 条单节点历史；影子实验记录未删除，磁盘残留或备份可能仍存在。')
        elif args.command == 'history':
            rows = recent_runs(default_path())
            if not rows:
                print('暂无已保存的汇总。')
            if rows:
                print('记录时间为 UTC；旧记录可能使用保存时间。')
            for observed, node_id, attempted, successes, timeouts, median_ms, target_id in rows:
                when = datetime.fromtimestamp(observed, UTC).isoformat(timespec='seconds')
                median_text = f'{median_ms:g} ms' if median_ms is not None else '无'
                target_name = next((k for k, v in TARGET_IDS.items() if v == target_id), '未知目标')
                print(f'{when}  目标 {target_name}  节点ID前缀 {node_id[:12]}  {successes}/{attempted} 成功  '
                      f'HTTP 408/504: {timeouts}  成功样本中位数: {median_text}')
        elif args.command == 'shadow-history':
            from routemind.policy.shadow_history import format_shadow_history
            print(format_shadow_history(read_shadow(default_shadow_path(), args.group, days=args.days), args.days))
        elif args.command == 'clear-shadow':
            if not args.confirm:
                raise ValueError('请确认清空影子实验记录，再使用 --confirm。')
            count = clear_shadow(default_shadow_path())
            print(f'已清空 {count} 条影子实验记录；伪名密钥保留，磁盘残留或备份可能仍存在。')
        elif args.command == 'shadow-watch':
            print('限时自动观察：三个批次，每批最多 8 次测速，批次间等待 15 分钟；'
                  '不保存、不切换。按 Ctrl+C 停止。', flush=True)
            shadow_client = _shadow_client()
            def report_batch(index: int, candidate: str | None) -> None:
                label = {'A': '当前项', 'B': '候选项', None: '弃权'}[candidate]
                print(f'第 {index}/3 批：{label}。', flush=True)
            if args.multi_target:
                print('各批次目标依次为 gstatic-http、gstatic-https、cloudflare-https；各只测一批。', flush=True)
            watch_summary = run_watch(shadow_client, args.group, args.target or DEFAULT_TARGET,
                                      multi_target=args.multi_target, report=report_batch)
            print(format_watch(watch_summary))
        elif args.command == 'shadow':
            retention = '本次完成后将伪名化保存至本机' if args.save else '不保存'
            print(f'手动影子实验：目标 {args.target}；随机选一个候选，共最多 8 次测速，不切换；{retention}。',
                  flush=True)
            with active_probe():
                shadow_client = _shadow_client()
                shadow_result = run_shadow(shadow_client, args.group, args.target,
                                           gate=ActivityGate(shadow_client))
            if args.save:
                save_shadow(default_shadow_path(), args.group, shadow_result)
                print('已将本次成对实验伪名化保存到本机；不要分享该数据库。')
                evidence_time = int(time.time())
                history = read_pair(default_shadow_path(), args.group, shadow_result.current,
                                    shadow_result.alternate, args.target, now=evidence_time)
                print(format_corroboration(assess_pair(history, evidence_time)))
            print('A 是内核上报的当前项；B 是从同组候选中随机抽取的一项，不代表最佳候选。')
            if args.show_names:
                for label, name in (('A', shadow_result.current), ('B', shadow_result.alternate)):
                    shown = safe_terminal_text(name[:120]) + ('…' if len(name) > 120 else '')
                    print(f'{label}：{shown}')
                print('节点名称可能敏感，请勿分享输出。')
            print(format_comparison_rounds(shadow_result.comparison))
            print(format_advice(shadow_result.advice, group_checked=True))
            if shadow_result.advice.candidate is not None:
                relation = '与当前项一致' if shadow_result.advice.candidate == 'A' else '与当前项不同'
                print(f'试验建议{relation}；不是自动切换指令。')
            print('只对照了一个随机候选，不代表已找到组内最佳节点。')
        elif args.command == 'compare':
            if args.group is not None and not args.advice:
                raise ValueError('指定代理组须同时启用 --advice；未发起测速。')
            if args.advice and (args.rounds != 4 or args.timeout != 5000):
                raise ValueError('试验建议须指定 --rounds 4 和超时 5000；未发起测速。')
            print(f'手动对照目标: {args.target}；每次测速前读取连接信息（仅使用流量汇总），最多 10 次，不切换、不保存。',
                  flush=True)
            with active_probe():
                before = (read_selector(client.proxies(), args.group, args.node_a, args.node_b)
                          if args.group is not None else None)
                gate = ActivityGate(client)

                def validate_group(proxies: dict[str, Any]) -> None:
                    if (before is not None and args.group is not None and
                            read_selector(proxies, args.group, args.node_a, args.node_b) != before):
                        raise BaselineError('代理组当前项或成员发生变化；本次对照已停止，不作建议。')

                comparison = compare_nodes(client, args.node_a, args.node_b, TARGETS[args.target],
                                           rounds=args.rounds, interval=args.interval,
                                           timeout_ms=args.timeout,
                                           before_each=lambda: check_before_probe(
                                               client, gate, args.node_a, args.node_b,
                                               validate_inventory=validate_group if before is not None else None))
                after = (read_selector(client.proxies(), args.group, args.node_a, args.node_b)
                         if args.group is not None else None)
            for label, result in [('A', comparison.a), ('B', comparison.b)]:
                median_text = (f'{result.median_ms:g} ms'
                               if result.median_ms is not None else '无成功样本')
                print(f'{label}: 成功 {len(result.delays_ms)}/{args.rounds}，'
                      f'HTTP 408/504 {result.failures} 次，成功样本中位数 {median_text}')
            round_text = format_comparison_rounds(comparison)
            if round_text:
                print(round_text)
            print('中位数只包含成功请求；HTTP 408/504 不等于节点故障。')
            print(format_measurement_caveats((comparison.a, comparison.b)))
            print('只反映本次同目标的延迟；样本少、目标单一，不代表速度或长期排名。')
            if args.advice:
                if before is not None and after is not None and before != after:
                    print(format_group_comparison(before, after, None))
                else:
                    advice = evaluate(comparison)
                    print(format_advice(advice, group_checked=before is not None))
                    if before is not None and after is not None:
                        print(format_group_comparison(before, after, advice.candidate))
        elif args.command == 'check-targets':
            print('将顺序访问三个固定目标各两次，约半分钟以上；每次测前读取连接信息，不切换、不保存。',
                  flush=True)
            with active_probe():
                gate = ActivityGate(client)
                matrix_result = check_targets(client, args.name, before_each=lambda: check_before_probe(
                    client, gate, args.name))
            for item in matrix_result.results:
                sample_result = item.result
                median_text = (f'{sample_result.median_ms:g} ms'
                               if sample_result.median_ms is not None else '无成功样本')
                print(f'{item.target_key}: 成功 {len(sample_result.delays_ms)}/{ROUNDS}，'
                      f'HTTP 408/504 {sample_result.failures} 次，成功样本中位数 {median_text}')
            print('中位数只包含成功请求；HTTP 408/504 不等于节点故障。')
            details = format_matrix_attempts(matrix_result)
            if details:
                print(details)
            print(format_measurement_caveats(tuple(item.result for item in matrix_result.results)))
            print('不同目标不可混为统一分数；结果不能代表下载速度或长期表现。')
        elif args.command == 'compare-history':
            pair_result = summarize_pair(default_path(), args.node_a, args.node_b, args.days, target=args.target)
            print(format_history_pair(pair_result, args.target))
        elif args.command == 'target-history':
            print(format_target_history(summarize_targets(default_path(), args.name, args.days), args.days))
        elif args.command == 'daily-history':
            print(format_daily_coverage(summarize_daily(default_path(), args.name, args.days,
                                                        target=args.target), args.target))
        elif args.command == 'stats':
            summary = summarize_node(default_path(), args.name, args.days, target=args.target)
            print(f'测试目标: {args.target}；方法版本: 1')
            print(f'过去 {summary.days} 天：{summary.runs} 组已保存测量，{summary.attempts} 次尝试')
            if summary.attempts:
                print(f'成功: {summary.successes}/{summary.attempts} '
                      f'({summary.successes / summary.attempts * 100:.1f}%，仅限已保存的完成测量)；'
                      f'HTTP 408/504: {summary.timeout_responses} 次')
                median_text = (f'{summary.latest_median_ms:g} ms'
                               if summary.latest_median_ms is not None else '无成功样本')
                when = (datetime.fromtimestamp(summary.latest_at, UTC).isoformat(timespec='seconds')
                        if summary.latest_at is not None else '未知')
                print(f'最近一组记录时间: {when}；该组成功样本中位数: {median_text}')
                print('最近的已保存测量组（UTC；旧记录可能使用保存时间）：')
                for run in summary.recent:
                    completed = datetime.fromtimestamp(run.observed_at, UTC).isoformat(timespec='seconds')
                    group_median = f'{run.median_ms:g} ms' if run.median_ms is not None else '无成功样本'
                    print(f'  {completed}  成功 {run.successes}/{run.attempts}  成功样本中位数: {group_median}')
                print('中位数只包含成功请求，HTTP 408/504 不等于节点故障。')
                print('提示：仅统计已保存的完成测量，旧记录未注明超时；不能代表长期表现或节点排名。')
            else:
                print('没有符合条件的已保存测量。')
        elif args.command == 'delay':
            print(f'测试目标: {args.target}；测速前读取连接信息（仅使用流量汇总），会产生少量代理流量。')
            with active_probe():
                require_candidate(client.proxies(), args.name)
                check_before_probe(client, ActivityGate(client), args.name)
                delay_ms = client.delay(args.name, TARGETS[args.target], args.timeout)
            print(f'延迟: {delay_ms} ms')
        else:
            if args.save and args.timeout != 5000:
                raise ValueError('保存测量时超时必须是 5000 毫秒；未发起测速。')
            print(f'测试目标: {args.target}；测速前读取连接信息（仅使用流量汇总），会产生少量代理流量。', flush=True)
            with active_probe():
                require_candidate(client.proxies(), args.name)
                gate = ActivityGate(client)
                result = repeat_delay(client, args.name, TARGETS[args.target], count=args.count,
                                      interval=args.interval, timeout_ms=args.timeout,
                                      before_each=lambda: check_before_probe(client, gate, args.name))
            print(f'完成: {len(result.delays_ms) + result.failures} 次，成功: '
                  f'{len(result.delays_ms)} 次，HTTP 408/504: {result.failures} 次')
            if args.save:
                save_run(default_path(), args.name, result)
                print('已保存本次汇总到本机数据库（不包含节点名称）。')
            if result.median_ms is not None:
                print(f'成功样本延迟中位数: {result.median_ms:g} ms')
            else:
                print('没有成功样本，无法计算中位数。')
            details = format_sample_attempts(result)
            if details:
                print(details)
            print('中位数只包含成功请求；HTTP 408/504 不等于节点故障。')
            print(format_measurement_caveats((result,)))
        return 0
    except KeyboardInterrupt:
        print('\n已取消；不保存结果。', file=sys.stderr)
        return 130
    except (ActivityError, ApiError, PipeError, ProbeGuardError, StoreError, ValueError) as exc:
        print(f'失败: {exc}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
