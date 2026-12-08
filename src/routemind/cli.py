"""Explicit, local-only command line interface."""
import argparse
import sys

from routemind.adapter.client import ApiError, MihomoClient
from routemind.adapter.pipe import PipeError

TARGET = 'http://www.gstatic.com/generate_204'


def main() -> int:
    parser = argparse.ArgumentParser(prog='routemind', description='Mihomo 只读诊断（Windows 命名管道）')
    sub = parser.add_subparsers(dest='command', required=True)
    sub.add_parser('version', help='读取内核版本')
    nodes = sub.add_parser('nodes', help='列出节点名称和类型（仅在本机显示）')
    nodes.add_argument('--show-names', action='store_true', help='明确允许在终端显示节点名')
    delay = sub.add_parser('delay', help='手动发起一次节点延迟测试')
    delay.add_argument('name', help='节点名称，不要包含订阅地址或凭据')
    delay.add_argument('--timeout', type=int, default=5000, help='超时毫秒，100–30000，默认 5000')
    args = parser.parse_args()
    client = MihomoClient()
    try:
        if args.command == 'version':
            value = client.version()
            print(f"版本: {value.get('version', '未知')}")
        elif args.command == 'nodes':
            proxies = client.proxies()
            print(f'条目数: {len(proxies)}')
            if args.show_names:
                for name, value in sorted(proxies.items()):
                    if isinstance(value, dict):
                        print(f"{name}\t{value.get('type', '未知')}")
        else:
            print(f'测试目标: {TARGET}（会产生少量代理流量）')
            print(f'延迟: {client.delay(args.name, TARGET, args.timeout)} ms')
        return 0
    except (ApiError, PipeError, ValueError) as exc:
        print(f'失败: {exc}', file=sys.stderr)
        return 1


if __name__ == '__main__':
    raise SystemExit(main())
