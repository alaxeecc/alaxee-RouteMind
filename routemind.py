"""Read-only Clash Party Smart group observer for Windows."""

import argparse
from collections import Counter, defaultdict
from contextlib import closing
from dataclasses import dataclass
from datetime import datetime
import errno
import hmac
import io
import http.client
import json
import math
import os
from pathlib import Path
import queue
import sqlite3
from statistics import median
import sys
import threading
import time


class Pipe:
    def __init__(self, name):
        self.path = '\\\\.\\pipe\\' + name

    def makefile(self, mode):
        # Back-to-back opens can hit ERROR_PIPE_BUSY, surfaced as EINVAL by
        # the Windows CRT. Retry only the open, never replay a request.
        for attempt in range(10):
            try:
                return open(self.path, 'r+b', buffering=0)
            except OSError as error:
                code = getattr(error, 'winerror', None)
                busy = code == 231 or (code is None and error.errno == errno.EINVAL)
                if not busy or attempt == 9:
                    raise
                time.sleep(0.05)

    def get(self, path):
        with http.client.HTTPResponse(self) as response:
            stream = response.fp
            stream.write(f'GET {path} HTTP/1.1\r\nHost: localhost\r\nConnection: close\r\n\r\n'.encode())
            stream.flush()
            response.fp = io.BufferedReader(stream, buffer_size=64 * 1024)
            response.begin()
            if response.status != 200:
                response.read(4096)
                raise RuntimeError(f'核心返回 HTTP {response.status}')
            limit = 32 * 1024 * 1024
            body = bytearray()
            while True:
                try:
                    chunk = response.read(min(64 * 1024, limit + 1 - len(body)))
                except http.client.IncompleteRead as error:
                    if error.partial:
                        body.extend(error.partial)
                    raise RuntimeError('核心响应被截断。') from error
                if not chunk:
                    break
                body.extend(chunk)
                if len(body) > limit:
                    raise RuntimeError('核心响应超过 32 MiB。')
            return json.loads(body)


def snapshot(inspect=None):
    names = [name for name in os.listdir(r'\\.\pipe')
             if name.startswith('MihomoParty\\mihomo-')]
    if len(names) != 1:
        raise RuntimeError('请确认本机恰有一个 Clash Party 核心正在运行。')
    pipe = Pipe(names[0])
    if inspect is not None:
        return inspect(pipe)
    version = pipe.get('/version')['version']
    proxies = pipe.get('/proxies')['proxies']
    providers = pipe.get('/providers/proxies')['providers']
    return version, proxies, providers


_pending = threading.Lock()


def read_core(inspect=None):
    # Windows synchronous pipe reads have no socket timeout. Exit on a stalled core.
    if not _pending.acquire(blocking=False):
        raise RuntimeError('上次读取仍在等待核心响应，请稍后刷新。')
    result = queue.Queue()

    def fetch():
        try:
            value = snapshot(inspect)
        except Exception as error:
            value = error
        finally:
            _pending.release()
        result.put(value)

    threading.Thread(target=fetch, daemon=True).start()
    try:
        data = result.get(timeout=10)
    except queue.Empty:
        raise RuntimeError('读取本地核心超时。') from None
    if isinstance(data, Exception):
        raise data
    return data


def inventory(proxies, providers):
    nodes = defaultdict(list)
    for name, node in proxies.items():
        nodes[name].append(('', node))
    for source, provider in providers.items():
        if provider['vehicleType'] == 'Compatible':
            continue  # Mirrors of existing groups
        for node in provider['proxies'] or []:
            nodes[node['name']].append((source, node))
    return nodes


def initialize(db):
    version = db.execute('PRAGMA user_version').fetchone()[0]
    if version not in (0, 1):
        raise RuntimeError('观测数据库版本不兼容。')
    db.execute('CREATE TABLE IF NOT EXISTS identity (id INTEGER PRIMARY KEY, salt BLOB)')
    db.execute('INSERT OR IGNORE INTO identity VALUES (1, randomblob(32))')
    db.execute('''CREATE TABLE IF NOT EXISTS samples (
        series BLOB, observed_us INTEGER, delay_ms INTEGER,
        PRIMARY KEY (series, observed_us)) WITHOUT ROWID''')
    db.execute('PRAGMA user_version = 1')
    return db.execute('SELECT salt FROM identity WHERE id=1').fetchone()[0]


def observe(db, series, history, now):
    for sample in history:
        try:
            stamp = datetime.fromisoformat(sample['time'])
            delay = sample['delay']
            if stamp.tzinfo is None or type(delay) is not int or not 0 <= delay <= 65535:
                continue
            observed = round(stamp.timestamp() * 1_000_000)
        except (KeyError, TypeError, ValueError, OverflowError):
            continue
        if now - 3600_000_000 <= observed <= now:
            db.execute('INSERT OR IGNORE INTO samples VALUES (?, ?, ?)', (series, observed, delay))
    return db.execute('''SELECT observed_us, delay_ms FROM samples
        WHERE series=? AND observed_us BETWEEN ? AND ? ORDER BY observed_us''',
        (series, now - 3600_000_000, now)).fetchall()


@dataclass
class Node:
    name: str
    status: str
    history: tuple = ()
    rate: float = 0
    p90: int = 0
    middle: float = 0
    age: int = 0
    speed: float = 0
    alias: str = '—'


def evaluate(db, salt, network, group, nodes, now, show_names=False):
    target = group.get('testUrl')
    results = []
    for name in dict.fromkeys(group['all']):
        label = name if show_names else '—'
        if not target:
            results.append(Node(label, '缺少测速目标'))
            continue
        matches = nodes.get(name, [])
        if len(matches) != 1:
            results.append(Node(label, '缺失或重名'))
            continue
        source, node = matches[0]
        if 'all' in node or node['type'] in ('Direct', 'Reject', 'RejectDrop', 'Pass', 'PassRule', 'Compatible'):
            results.append(Node(label, '非节点'))
            continue
        extra = (node.get('extra') or {}).get(target) or {}
        key = [network, group['name'], target, source, node['type'], name, node.get('interface')]
        series = hmac.digest(salt, json.dumps(key).encode(), 'sha256')
        rows = observe(db, series, extra.get('history') or [], now)
        good = sorted(delay for _, delay in rows if delay > 0)
        rate = len(good) / len(rows) if rows else 0
        age = (now - rows[-1][0]) // 1_000_000 if rows else 0
        if not rows or not extra:
            status = '缺少记录'
        elif age > 1200:
            status = '已过期'
        elif extra.get('alive') is not True or node.get('alive') is False or not rows[-1][1]:
            status = '最近不可用'
        elif rate < 0.8:
            status = '成功率低'
        elif len(good) < 3:
            status = '观察中'
        else:
            status = '达标'
        p90 = good[math.ceil(len(good) * 0.9) - 1] if good else 0
        label = name if show_names else series.hex()[:10]
        results.append(Node(label, status, tuple(rows), rate, p90, median(good) if good else 0, age,
                            alias=series.hex()[:10]))
    priority = {'达标': 0, '观察中': 1}
    results.sort(key=lambda n: (priority.get(n.status, 2), -n.rate, n.p90, n.middle, n.name))
    return results


def sufficient(qualified, total):
    return qualified >= max(2, math.ceil(total / 4))


def rank(db, salt, network, group, nodes, now, show_names=False):
    results = evaluate(db, salt, network, group, nodes, now, show_names)
    excluded = Counter(n.status for n in results if n.status != '达标')
    candidates = [(n.rate, n.p90, n.middle, n.name, len(n.history), n.age)
                  for n in results if n.status == '达标']
    return candidates, excluded


def report(db, network, show_names):
    version, proxies, providers = read_core()
    nodes = inventory(proxies, providers)
    groups = [node for node in proxies.values() if node['type'] == 'Smart']
    if not groups:
        raise RuntimeError('核心中没有 Smart 组。')
    now = time.time_ns() // 1000
    print(datetime.now().strftime('%Y-%m-%d %H:%M:%S'), 'Mihomo', version)
    with db:
        salt = initialize(db)
        db.execute('DELETE FROM samples WHERE observed_us < ?', (now - 3600_000_000,))
        for index, group in enumerate(groups, 1):
            ranked, excluded = rank(db, salt, network, group, nodes, now, show_names)
            title = repr(group['name']) if show_names else index
            print(f"Smart {title} | LightGBM={group.get('useLightGBM')} 采集={group.get('collectData')}")
            print('可选', len(ranked), '排除', dict(excluded))
            if not sufficient(len(ranked), len(set(group['all']))):
                print('达标节点覆盖不足，请等待核心更新测速历史。')
                continue
            print('成功率   P90(ms)  中位(ms)  样本  距今(s)  节点')
            for rate, p90, mid, label, count, age in ranked[:5]:
                print(f'{rate:6.1%} {p90:8} {mid:9g} {count:5} {age:7}  {label!r}')


def main():
    parser = argparse.ArgumentParser(description='只读分析 Clash Party Smart 组最近一小时的健康检查')
    parser.add_argument('--show-names', action='store_true', help='在终端显示真实组名和节点名')
    parser.add_argument('--watch', action='store_true', help='每 60 秒刷新，Ctrl+C 停止')
    parser.add_argument('--network', default='default', help='当前网络标签，例如 home')
    args = parser.parse_args()
    if sys.platform != 'win32':
        sys.exit('当前版本需要 Windows 命名管道。')
    directory = Path(os.environ['LOCALAPPDATA']) / 'RouteMind'
    directory.mkdir(parents=True, exist_ok=True)
    with closing(sqlite3.connect(directory / 'history.sqlite3')) as db:
        while True:
            report(db, args.network, args.show_names)
            if not args.watch:
                break
            time.sleep(60)


if __name__ == '__main__':
    try:
        main()
    except KeyboardInterrupt:
        pass
    except RuntimeError as error:
        sys.exit(str(error))
    except (OSError, http.client.HTTPException, sqlite3.Error, ValueError, KeyError, TypeError, AttributeError) as error:
        sys.exit(f'读取失败（{type(error).__name__}），请检查核心接口和本地数据库。')
