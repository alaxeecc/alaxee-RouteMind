"""On-demand Clash Party diagnostics. Never persist connection metadata."""
from collections import Counter
from concurrent.futures import ThreadPoolExecutor
import ctypes
import http.client
import os
from pathlib import Path
import socket
import ssl
import struct
from statistics import median
import time

import yaml


def core_pid(pipe):
    import msvcrt

    kernel = ctypes.WinDLL('kernel32')
    pid = ctypes.c_ulong()
    with pipe.makefile('rb') as stream:
        handle = ctypes.c_void_p(msvcrt.get_osfhandle(stream.fileno()))
        if kernel.GetNamedPipeServerProcessId(handle, ctypes.byref(pid)):
            return pid.value


def core_listeners(pipe, ports):
    """Only trust loopback listeners owned by the process serving the core pipe."""
    pid = core_pid(pipe)
    if not pid:
        return set()
    return {port for port, owner in loopback_owners(ports).items() if owner == pid}


def loopback_owners(ports):
    """Map each unambiguous 127.0.0.1 listener to its PID; reject wildcard bindings."""
    table = ctypes.WinDLL('iphlpapi').GetExtendedTcpTable
    size = ctypes.c_ulong()
    # AF_INET, TCP_TABLE_OWNER_PID_LISTENER. No connection addresses or active probes.
    for _ in range(3):
        buf = ctypes.create_string_buffer(size.value) if size.value else None
        rc = table(buf, ctypes.byref(size), False, socket.AF_INET, 3, 0)
        if rc == 122 and 0 < size.value <= 8 * 1024 * 1024:
            continue  # ERROR_INSUFFICIENT_BUFFER, also possible if listeners changed
        if rc or not buf or len(buf) < 4:
            return {}
        count, = struct.unpack_from('<I', buf)
        if count > (len(buf) - 4) // 24:
            return {}
        found, conflicts = {}, set()
        for i in range(count):
            _, addr, raw, _, _, owner = struct.unpack_from('<I4sIIII', buf, 4 + i * 24)
            port = socket.ntohs(raw & 0xffff)
            if port not in ports or addr not in (b'\x7f\0\0\1', b'\0' * 4):
                continue
            if owner and addr == b'\x7f\0\0\1' and port not in found:
                found[port] = owner
            else:
                conflicts.add(port)
        return {port: owner for port, owner in found.items() if port not in conflicts}
    return {}


def party_directory(pipe):
    """Resolve portable installs from the process serving this specific pipe."""
    pid = core_pid(pipe)
    if not pid:
        return None
    kernel = ctypes.WinDLL('kernel32')
    kernel.OpenProcess.restype = ctypes.c_void_p
    process = ctypes.c_void_p(kernel.OpenProcess(0x1000, False, pid))
    if not process:
        return None
    try:
        buf = ctypes.create_unicode_buffer(32768)
        size = ctypes.c_ulong(len(buf))
        if not kernel.QueryFullProcessImageNameW(process, 0, buf, ctypes.byref(size)):
            return None
    finally:
        kernel.CloseHandle(process)
    exe = Path(buf.value)
    if exe.parent.name != 'sidecar' or exe.parent.parent.name != 'resources':
        return None
    root = exe.parents[2]
    if (root / 'PORTABLE').exists():
        return root / 'data'
    paths = [Path(os.environ['APPDATA']) / name for name in ('mihomo-party', 'Clash Party', 'clash-party')]
    found = [p for p in paths if (p / 'profile.yaml').is_file()]
    return found[0] if len(found) == 1 else None


def local_dns(directory):
    if directory is None:
        return None, None

    def read(name):
        with (directory / name).open('rb') as stream:
            return yaml.safe_load(stream)

    profiles = read('profile.yaml')
    current = profiles.get('current')
    if not current or current == 'default' or not any(
        p.get('id') == current and p.get('type') == 'local' and not p.get('pluginId')
        for p in profiles['items']
    ):
        return None, None
    saved = read('local-config.generated.yaml').get('dns', {}).get('enable')
    generated = read('work/config.yaml').get('dns', {}).get('enable')
    return saved, generated


def dns_summary(pipe, tun):
    try:
        saved, generated = local_dns(party_directory(pipe))
    except (OSError, ValueError, KeyError, TypeError, AttributeError, yaml.YAMLError):
        saved, generated = None, None

    def flag(value):
        return '开' if value is True else '关' if value is False else '未知'

    intercept = bool(tun['dns-hijack']) if 'dns-hijack' in tun else None
    result = (f'本地配置 DNS {flag(saved)}  ·  生成配置 DNS {flag(generated)}  ·  核心 TUN {flag(tun.get("enable"))}'
              f'  ·  TUN DNS 劫持配置 {flag(intercept)}')
    if saved is True and generated is False:
        return result + '\n生成配置已关闭 DNS，侧栏显示的是覆写前的设置。'
    if tun.get('enable'):
        return result + '\nClash Party 2.0.5 开启 TUN 时会打开 DNS。持续关闭方法见「助手管理」。'
    return result


def inspect_core(pipe):
    config = pipe.get('/configs')
    dns = dns_summary(pipe, config.get('tun') or {})
    counts = Counter()
    probes = 0
    try:
        connections = pipe.get('/connections')['connections'] or []
    except (OSError, RuntimeError, ValueError, KeyError, http.client.HTTPException):
        return dns, None, None, config.get('mode')
    for conn in connections:
        chain = conn.get('chains') or []
        if (conn.get('metadata') or {}).get('inboundName') == 'rm-probe' or 'RM-测速' in chain:
            probes += 1
        elif chain:
            counts[chain[0]] += 1
    return dns, counts, probes, config.get('mode')


def node_summary(rows, counts, now_us, *, hide_names=False):
    if counts is None:
        return '核心连接信息不可用，无法定位在用节点。'
    active = [n for n in rows if counts[n.name] and n.alias != '—']
    if not active:
        return '当前连接未匹配到所选组的节点。请在卡顿时刷新诊断。'
    recent = {n.name: n.history[-1] for n in rows if n.history and n.status != '缺少记录'
              and 0 <= now_us - n.history[-1][0] <= 1200_000_000}
    prefix = f'当前连接匹配 {len(active)} 个节点，近 20 分钟有记录 {len(recent)} 个。'
    evidence = []
    compared = 0
    for node in sorted(active, key=lambda n: -counts[n.name]):
        if node.name not in recent:
            continue
        stamp, delay = recent[node.name]
        peers = [d for name, (t, d) in recent.items() if name != node.name and abs(stamp - t) <= 120_000_000]
        good = [d for d in peers if d > 0]
        if len(good) < 3 or len(good) < len(peers) * .8:
            continue
        compared += 1
        baseline = median(good)
        if not delay or delay >= max(2 * baseline, baseline + 300):
            value = f'{delay} ms' if delay else '失败'
            name = node.alias if hide_names else node.name
            evidence.append(f'{name}  {value}，同组中位 {baseline:.0f} ms，{(now_us - stamp) // 60_000_000} 分钟前')
    if evidence:
        return f'疑似节点或其线路异常（{len(evidence)}/{compared} 个可比在用节点）\n' + '\n'.join(evidence[:3])
    if len(recent) >= 5 and sum(d == 0 for _, d in recent.values()) >= len(recent) / 2:
        return prefix + '\n至少半数有记录节点最近检测失败，检查共同网络、订阅线路或检测目标。'
    if not compared:
        return prefix + '\n同一目标、相近时间的可比样本不足。'
    return prefix + f'\n{compared} 个可比在用节点未见明显异常。检测目标与实际访问站点可能不同。'


def measure(port, host, context):
    conn = http.client.HTTPSConnection('127.0.0.1', port, timeout=5, context=context)
    conn.set_tunnel(host, 443, headers={'X-RouteMind-Diagnostic': '1'} if port == 47892 else {})
    start = time.monotonic()
    try:
        conn.request('GET', '/generate_204', headers={'Connection': 'close'})
        with conn.getresponse() as response:
            if response.status == 204:
                return (time.monotonic() - start) * 1000
    except (OSError, http.client.HTTPException):
        pass
    finally:
        conn.close()
    return None


def compare(cancel, progress):
    return 'v25 已移除网页竞速对照；确定性分流下无需此诊断。'


def legacy_compare(cancel, progress):
    context = ssl.create_default_context()
    pairs = []
    with ThreadPoolExecutor(max_workers=2) as pool:
        for i, host in enumerate(('www.gstatic.com', 'cp.cloudflare.com') * 3):
            if cancel.is_set():
                return None
            progress(f'正在对照第 {i + 1}/6 组…')
            # Alternate submission order across rounds for each target.
            ports = (47893, 47892) if i // 2 != 1 else (47892, 47893)
            jobs = {port: pool.submit(measure, port, host, context) for port in ports}
            pairs.append((jobs[47893].result(), jobs[47892].result()))
    return comparison_summary(pairs)


def comparison_summary(pairs):
    def stats(values):
        ok = [v for v in values if v is not None]
        middle = f'{median(ok):.0f} ms' if ok else '无成功响应'
        return f'{middle}，失败 {len(values) - len(ok)}/{len(values)}'

    def slower(a, b):
        return b is not None and (a is None or a >= max(b * 1.3, b + 150))

    base, race = zip(*pairs)
    slow = sum(slower(r, b) for b, r in pairs)
    fast = sum(slower(b, r) for b, r in pairs)
    if slow >= 5:
        verdict = 'RouteMind 网页路径疑似拖慢，建议复测并核对首页 A/B。'
    elif fast >= 5 and race.count(None) <= base.count(None):
        verdict = '本轮 RouteMind 网页路径更快。'
    elif sum((b is None or b >= 2000) and (r is None or r >= 2000) for b, r in pairs) >= 4:
        verdict = '两路都慢或失败，先排查节点、共同网络及测试站点。'
    else:
        verdict = '差异不稳定或较小，暂时无法归因。'
    return (f'{verdict}\n成功中位耗时    原路径 {stats(base)}    ·    RouteMind {stats(race)}'
            f'\nRouteMind 明显较慢 {slow} 组，明显较快 {fast} 组。仅反映本轮两个站点。')
