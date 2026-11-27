#!/usr/bin/env python3
# -*- coding: utf-8 -*-
"""
RouteMind 只读诊断 v0

只回答一个问题：Smart 现在到底在用哪些节点，还有多少候选节点它根本没在看。

特性：
  * 只发 GET 请求，绝不修改任何配置、绝不切换任何节点
  * 只用 Python 标准库，不需要 pip install
  * 输出里不会打印 Controller secret

用法（任选其一）：

  通常不需要任何参数（会自动从本机配置里找到 Controller 和 secret）：
    python tools\\diag_readonly.py

  只有自动查找失败时，才需要手动指定：
    python tools\\diag_readonly.py --url http://127.0.0.1:9090 --secret xxx

  其它参数:
    --url http://127.0.0.1:9090    指定 Controller 地址（默认即此）
    --secret xxx                   直接传 secret（不推荐，会留在命令历史里）
    --top 10                       列出的"从未被测"节点数量
    --json                         额外输出原始摘要，便于粘贴
"""

import argparse
import json
import os
import re
import sys
from datetime import datetime, timezone, timedelta
from urllib.error import HTTPError, URLError
from urllib.parse import quote
from urllib.request import Request, urlopen

# 这些类型不是真实出口节点，不参与覆盖率统计
NON_LEAF_TYPES = {
    "direct", "reject", "rejectdrop", "pass", "compatible", "dns",
    "rematch", "selector", "urltest", "fallback", "loadbalance",
}

STALE_HOURS = 24


# ---------------------------------------------------------------- HTTP

def api_get(base, secret, path, timeout=6):
    """返回 (status, data, error)。永不抛异常。"""
    url = base.rstrip("/") + path
    req = Request(url, headers={"Accept": "application/json"})
    if secret:
        req.add_header("Authorization", "Bearer " + secret)
    try:
        with urlopen(req, timeout=timeout) as resp:
            body = resp.read()
            data = json.loads(body.decode("utf-8", "replace")) if body else None
            return resp.status, data, None
    except HTTPError as exc:
        return exc.code, None, "HTTP %d" % exc.code
    except URLError as exc:
        return None, None, str(getattr(exc, "reason", exc))
    except Exception as exc:  # noqa: BLE001 - 诊断工具不应崩
        return None, None, "%s: %s" % (type(exc).__name__, exc)


DEFAULT_PORTS = (9090, 9097, 9091, 9099, 6170, 9080)


def _appdata_roots():
    roots = []
    for env in ("APPDATA", "LOCALAPPDATA"):
        path = os.environ.get(env)
        if path:
            roots.append(path)
    home = os.path.expanduser("~")
    roots.append(os.path.join(home, "AppData", "Roaming"))
    roots.append(os.path.join(home, "AppData", "Local"))
    roots.append(os.path.join(home, ".config"))
    roots.append(os.path.join(home, "Library", "Application Support"))
    out, seen = [], set()
    for root in roots:
        if root and os.path.isdir(root) and root not in seen:
            seen.add(root)
            out.append(root)
    return out


def _likely_dirs():
    """优先查看这些目录，命中率最高。"""
    names = ("Clash Party", "clash-party", "ClashParty", "Mihomo Party",
             "mihomo-party", "clash", "mihomo")
    out = []
    for root in _appdata_roots():
        for name in names:
            path = os.path.join(root, name)
            if os.path.isdir(path):
                out.append(path)
    return out


def _iter_config_files(max_files=4000, max_depth=4, deadline_secs=15):
    """有界地找可能包含控制器配置的文件。不打印内容，只读。"""
    import time
    deadline = time.time() + deadline_secs
    skip = {"node_modules", ".git", "Cache", "GPUCache", "Code Cache",
            "logs", "log", "Crashpad", "blob_storage"}
    exts = (".yaml", ".yml", ".json")
    seen = 0
    for base_dir in _likely_dirs() + _appdata_roots():
        base_depth = base_dir.rstrip(os.sep).count(os.sep)
        for cur, dirs, files in os.walk(base_dir):
            if cur.rstrip(os.sep).count(os.sep) - base_depth >= max_depth:
                dirs[:] = []
            dirs[:] = [d for d in dirs if d not in skip and not d.startswith(".")]
            for fn in files:
                if seen >= max_files or time.time() > deadline:
                    return
                if not fn.lower().endswith(exts):
                    continue
                path = os.path.join(cur, fn)
                try:
                    if os.path.getsize(path) > 2 * 1024 * 1024:
                        continue
                except OSError:
                    continue
                seen += 1
                yield path


def _normalize_addr(value):
    value = value.strip().strip('"\'')
    if value.startswith(":"):
        return "http://127.0.0.1" + value
    if value.startswith("//"):
        return "http:" + value
    if "://" not in value:
        return "http://" + value
    return value


def _parse_controller(path):
    """从一个配置文件里抠出 (base, secret)，抠不到返回 (None, None)。"""
    try:
        with open(path, "r", encoding="utf-8", errors="ignore") as fh:
            text = fh.read()
    except OSError:
        return None, None
    if "external-controller" not in text and "externalController" not in text:
        return None, None
    pats = [
        r'"?external-controller"?\s*[:=]\s*"?([^",\s#}]+)',
        r'"?external[_-]?controller"?\s*[:=]\s*"?([^",\s#}]+)',
    ]
    addr = None
    for pat in pats:
        m = re.search(pat, text, re.IGNORECASE)
        if m:
            addr = m.group(1)
            break
    if not addr:
        return None, None
    m = re.search(r'"?secret"?\s*[:=]\s*"?([^",\s#}]+)', text, re.IGNORECASE)
    secret = m.group(1) if m else ""
    return _normalize_addr(addr), secret


def resolve_controller(args):
    """依次尝试：命令行参数 → 本机配置文件 → 默认端口。返回 (base, secret, 来源, 线索)。"""
    candidates = []
    if args.url:
        candidates.append((args.url.rstrip("/"), (args.secret or "").strip(), "命令行/环境变量"))
    for path in _iter_config_files():
        base, secret = _parse_controller(path)
        if base:
            candidates.append((base, secret, path))
    hint = None
    for port in DEFAULT_PORTS:
        candidates.append(("http://127.0.0.1:%d" % port, "", "默认端口"))

    seen, uniq = set(), []
    for base, secret, src in candidates:
        key = (base, secret)
        if key in seen:
            continue
        seen.add(key)
        uniq.append((base, secret, src))

    for base, secret, src in uniq:
        status, _, _ = api_get(base, secret, "/version", timeout=1.2)
        if status == 200:
            return base, secret, src, None
        if status in (401, 403) and hint is None:
            hint = base
    return None, None, None, hint


def mask(secret):
    if not secret:
        return "无"
    return secret[:2] + "***" if len(secret) > 3 else "***"


# ------------------------------------------------------------ 解析工具

def is_group(obj):
    return isinstance(obj.get("all"), list)


def is_leaf(obj):
    t = str(obj.get("type", "")).lower()
    return not is_group(obj) and t not in NON_LEAF_TYPES


def parse_time(value):
    if not value or not isinstance(value, str):
        return None
    txt = value.replace("Z", "+00:00")
    try:
        dt = datetime.fromisoformat(txt)
    except Exception:  # noqa: BLE001
        return None
    if dt.tzinfo is None:
        dt = dt.replace(tzinfo=timezone.utc)
    return dt


def last_history(obj):
    """返回 (最近时间 datetime|None, 最近延迟 int|None)。"""
    hist = obj.get("history")
    if not isinstance(hist, list) or not hist:
        return None, None
    last = hist[-1] or {}
    return parse_time(last.get("time")), last.get("delay")


def human_age(dt, now):
    if dt is None:
        return "无记录"
    secs = (now - dt).total_seconds()
    if secs < 0:
        secs = 0
    if secs < 60:
        return "%d 秒前" % secs
    if secs < 3600:
        return "%d 分钟前" % (secs // 60)
    if secs < 86400:
        return "%.1f 小时前" % (secs / 3600)
    return "%.1f 天前" % (secs / 86400)


def looks_smart(name):
    return "smart" in str(name).lower()


def disp_width(text):
    """终端显示宽度：CJK / 全角字符按 2 计。"""
    import unicodedata
    return sum(2 if unicodedata.east_asian_width(ch) in "WF" else 1 for ch in str(text))


def pad(text, width):
    text = str(text)
    gap = width - disp_width(text)
    return text + " " * gap if gap > 0 else text


# ---------------------------------------------------------------- 主流程

def main():
    ap = argparse.ArgumentParser(add_help=True, description="RouteMind 只读诊断")
    ap.add_argument("--url", default=os.environ.get("ROUTEMIND_CONTROLLER", "http://127.0.0.1:9090"))
    ap.add_argument("--secret", default=os.environ.get("ROUTEMIND_SECRET", ""))
    ap.add_argument("--top", type=int, default=10)
    ap.add_argument("--json", action="store_true")
    args = ap.parse_args()

    now = datetime.now(timezone.utc)

    print("=" * 66)
    print("RouteMind 只读诊断 v0   （不会修改任何配置或节点）")
    print("=" * 66)

    # ---- 0. 自动找到 Controller（不需要你手动填 secret）
    print("\n[0] 正在查找本地 Controller ...")
    base, secret, source, hint = resolve_controller(args)
    if base is None:
        print("    没找到。")
        if hint:
            print("    %s 上有内核在跑，但需要密码，而配置文件里没找到对应 secret。" % hint)
            print("    可以手动指定：--url %s --secret 你的secret" % hint)
        else:
            print("    可能原因：Clash Party 没在运行，或 External Controller 被关掉了。")
            print("    打开 Clash Party 后重试；仍不行就用：--url http://127.0.0.1:端口")
        print("    提示：这个脚本只读，不需要修改任何设置。")
        return 2
    print("    找到: %s  (secret: %s)" % (base, mask(secret)))
    print("    来源: %s" % source)

    status, version, err = api_get(base, secret, "/version")
    if status != 200:
        print("    [!] 连上了但读不到版本信息：%s" % (err or status))
        return 2
    kernel = (version or {}).get("version", "?")
    print("    内核: mihomo %s" % kernel)

    status, data, err = api_get(base, secret, "/proxies")
    if status in (401, 403):
        print("\n[!] /proxies 鉴权失败（HTTP %d），请设置 ROUTEMIND_SECRET。" % status)
        return 2
    if status != 200 or not isinstance(data, dict):
        print("\n[!] 读不到 /proxies：%s" % (err or status))
        return 2
    proxies = data.get("proxies", data) or {}

    groups = {n: o for n, o in proxies.items() if is_group(o)}
    leaves = {n: o for n, o in proxies.items() if is_leaf(o)}

    # ---- 1. 组结构 + 是否真的走 Smart
    print("\n[1] 代理组与承载情况")
    if not groups:
        print("    （没有发现代理组）")

    smart_groups = [n for n in groups if looks_smart(n)]
    carrying = []  # (外层组名, 外层组当前选中)

    for name in sorted(groups):
        obj = groups[name]
        gtype = obj.get("type", "?")
        cur = obj.get("now")
        fixed = obj.get("fixed")
        line = '    %s 类型 %s 当前: %s' % (
            pad(name, 26), pad(gtype, 13), cur or "(空)")
        if fixed:
            line += "   固定: %s" % fixed
        print(line)
        if cur and (looks_smart(cur) or cur in smart_groups):
            carrying.append((name, cur))

    if smart_groups:
        print("\n    Smart 组: %s" % "、".join(smart_groups))
    else:
        print("\n    [!] 没有找到名字里带 smart 的组。可能未开启 Smart，或组名被改过。")

    if carrying:
        print("    承载判断: 正常 —— 有 %d 个组把流量交给 Smart" % len(carrying))
        for outer, target in carrying:
            print("              %s → %s" % (outer, target))
    else:
        print("    承载判断: [!] 没有组把流量交给 Smart。")
        print("              你日常用的那个组如果是手动选了具体节点，Smart 就是空转的。")

    # ---- 2. Smart 权重接口
    print("\n[2] Smart 权重接口")
    weights = {}
    if not smart_groups:
        print("    跳过（未发现 Smart 组）")
    for gname in smart_groups:
        path = "/group/%s/weights" % quote(gname, safe="")
        st, wdata, werr = api_get(base, secret, path)
        if st == 200 and isinstance(wdata, dict):
            pairs = []
            for key in ("weights", "data", "proxies"):
                if isinstance(wdata.get(key), dict):
                    pairs = list(wdata[key].items())
                    break
            if not pairs:
                pairs = [(k, v) for k, v in wdata.items() if isinstance(v, (int, float))]
            weights = dict(pairs)
            print("    %s → 200，%d 个节点有权重" % (gname, len(weights)))
            ranked = sorted(weights.items(), key=lambda kv: -float(kv[1]))[:5]
            for i, (k, v) in enumerate(ranked, 1):
                print("        #%d %s %s" % (i, pad(k, 30), v))
        else:
            print("    %s → %s" % (gname, werr or st))
            print("        读不到不影响后面的结论；说明该版本未暴露此接口。")

    # ---- 3. 关键：Smart 到底"看"了多少节点
    print("\n[3] 关键指标：Smart 的数据覆盖")
    if not leaves:
        print("    没有发现叶子节点。")
        return 0

    fresh, stale, never = [], [], []
    for name, obj in leaves.items():
        dt, delay = last_history(obj)
        if dt is None:
            never.append((name, dt, delay))
        elif (now - dt) > timedelta(hours=STALE_HOURS):
            stale.append((name, dt, delay))
        else:
            fresh.append((name, dt, delay))

    failed_recent = [x for x in fresh if not x[2]]   # 有记录但最后一次测速失败(0/空)
    total = len(leaves)
    print("    候选节点总数            %d" % total)
    print("    近 %d 小时内有延迟记录   %d  (%.0f%%)" % (STALE_HOURS, len(fresh), 100.0 * len(fresh) / total))
    print("    记录超过 %d 小时         %d  (%.0f%%)" % (STALE_HOURS, len(stale), 100.0 * len(stale) / total))
    print("    从无延迟记录            %d  (%.0f%%)" % (len(never), 100.0 * len(never) / total))
    if failed_recent:
        print("    其中最近一次测速失败    %d  （有记录但延迟为 0）" % len(failed_recent))

    blind = never + stale
    if blind:
        print("\n    它眼里的「盲区」（最多列 %d 个）:" % args.top)
        for name, dt, delay in sorted(blind, key=lambda x: x[0])[: args.top]:
            obj = leaves[name]
            print("        %s %s 上次: %s" % (
                pad(name, 34), pad(obj.get("type", "?"), 13), human_age(dt, now)))

    # ---- 4. 结论
    coverage = 100.0 * len(fresh) / total if total else 0.0
    print("\n" + "-" * 66)
    print("结论")
    print("-" * 66)
    if not carrying:
        print("  · Smart 没有被任何组使用 —— 先解决这个，其它优化都没有意义。")
        verdict = "smart_not_carrying"
    elif coverage >= 80:
        print("  · 数据覆盖 %.0f%%，Smart 看得已经比较全。" % coverage)
        print("    提升空间主要不在「补盲区」，而在它自己的参数与模型。")
        verdict = "coverage_good"
    elif coverage >= 50:
        print("  · 数据覆盖 %.0f%%，有明显盲区，但也谈不上完全瞎。" % coverage)
        print("    值得做一次「补盲区 + 写回策略优先级」的验证。")
        verdict = "coverage_partial"
    else:
        print("  · 数据覆盖只有 %.0f%%，大部分节点 Smart 根本没在看。" % coverage)
        print("    这是真实存在的提升空间，值得做主动探测。")
        verdict = "coverage_poor"
    print("  · 本脚本没有修改任何东西，可以放心重复运行。")

    if args.json:
        summary = {
            "controller": base,
            "kernel": kernel,
            "smart_groups": smart_groups,
            "carrying": [{"group": a, "target": b} for a, b in carrying],
            "weights_readable": bool(weights),
            "weights_top": dict(sorted(weights.items(), key=lambda kv: -float(kv[1]))[:10]) if weights else {},
            "nodes_total": total,
            "fresh_24h": len(fresh),
            "stale_24h": len(stale),
            "never_tested": len(never),
            "coverage_pct": round(coverage, 1),
            "blind_sample": [n for n, _, _ in blind[:30]],
            "verdict": verdict,
        }
        print("\n--- JSON ---")
        print(json.dumps(summary, ensure_ascii=False, indent=2))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except KeyboardInterrupt:
        sys.exit(130)
