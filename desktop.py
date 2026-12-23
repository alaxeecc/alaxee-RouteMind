"""Desktop companion for Clash Party and RouteMind helper."""
from contextlib import closing
import ctypes
from datetime import datetime
import hashlib
import http.client
import json
import math
import os
from pathlib import Path
import queue
import re
import sqlite3
import subprocess
import sys
import threading
import time
import tkinter as tk
from tkinter import ttk, messagebox

import ai_pools
import diagnosis
import routemind as rm
import updater

DATA = Path(os.environ['LOCALAPPDATA']) / 'RouteMind'
BG, INK, MUTED, TEAL = '#f3f6fa', '#142c43', '#536980', '#006f68'
FONT = 'Microsoft YaHei UI'
VERSION = '25.2'
AB_VERSIONS = ('24.2', '24.3', '24.4', '24.5', '24.6', '24.7', '24.8', '24.9', '24.10', '24.11')
PAUSE_VERSIONS = ('24.1', *AB_VERSIONS)


def speeds(path, now):
    results = {}
    try:
        nodes = json.loads(path.read_text(encoding='utf-8-sig'))['nodes']
    except (OSError, ValueError, KeyError, TypeError):
        return results
    if not isinstance(nodes, dict):
        return results
    for name, item in nodes.items():
        try:
            stamp = item.get('last_success') if item.get('success_time_known') else item.get('last_tested')
            last = datetime.fromisoformat(stamp)
            speed = float(item['ewma'])
            if last.tzinfo and 0 <= now - last.timestamp() <= 86400 and item['samples'] > 0:
                if math.isfinite(speed) and speed > 0 and not item['fails']:
                    results[name] = speed
        except (KeyError, TypeError, ValueError, OSError, OverflowError, AttributeError):
            continue
    return results


def helper_status():
    try:
        path = DATA / 'status.txt'
        lines = path.read_text(encoding='utf-8-sig').splitlines()
        modified = path.stat().st_mtime
        stamp = datetime.fromtimestamp(modified).strftime('%m-%d %H:%M')
    except (OSError, ValueError):
        return '暂无助手报告'
    if installed() in AB_VERSIONS:
        if not running() or time.time() - modified > 1200:
            return f'网页 A/B · 等待助手更新    |    上次报告 {stamp}'
        for line in lines:
            if line.startswith('网页 A/B'):
                return f'{line}    |    {stamp}'
        return '网页 A/B · 等待首份报告'
    metrics = []
    for line in lines:
        if line.strip().startswith(('现在实际', '同批连接的 Smart')):
            match = re.search(r'90% 在 ([\d.]+) 秒内', line)
            if match:
                metrics.append(match[1])
    if len(metrics) == 2:
        return f'网页握手 P90    实际 {metrics[0]} 秒    ·    同批 Smart {metrics[1]} 秒    |    助手报告 {stamp}'
    return f'助手报告 {stamp}    ·    暂无网页握手对比'


OVERRIDE_MAJOR = 25
OVERRIDE_REVISION = f'v{OVERRIDE_MAJOR}.2'
OVERRIDE_MARKER = ['REJECT', 'DIRECT', 'PASS']
OVERRIDE_REFRESH = '覆写需要更新：请在 Clash Party「覆写」页刷新 RouteMind.js 卡片（右上角圆形箭头）。'


def override_version(proxies):
    versions = [int(key.split('-')[-1]) for key in proxies if re.fullmatch('RM-覆写版本-[1-9][0-9]*', key)]
    # 单一 v25 标记且形状为 REJECT,DIRECT；旧 v25.0（DIRECT）和 v24（DIRECT,REJECT）都需刷新。
    group = proxies.get(f'RM-覆写版本-{OVERRIDE_MAJOR}')
    if (versions == [OVERRIDE_MAJOR] and isinstance(group, dict) and group.get('type') == 'Selector'
            and group.get('hidden') is True and group.get('all') == OVERRIDE_MARKER):
        return OVERRIDE_REVISION
    return f'v{min(versions)}' if versions else ''


def override_warning(marker, *, management=False):
    if not marker or marker == OVERRIDE_REVISION:
        return ''
    if int(marker[1:]) > OVERRIDE_MAJOR:
        return f'覆写 {marker} 比当前助手支持的版本新，请先更新面板和助手。'
    if management:
        return OVERRIDE_REFRESH + '\n如有重复的 RouteMind.js 卡片，请关闭旧卡片并从原始配置重载。'
    return OVERRIDE_REFRESH


def load(diagnose=False, inspect_ai=False):
    version, proxies, providers = rm.read_core()
    nodes = rm.inventory(proxies, providers)
    groups = {}
    DATA.mkdir(exist_ok=True, parents=True)
    now = time.time_ns() // 1000
    marker = override_version(proxies)
    download = speeds(DATA / 'state.json', now / 1e6) if marker else {}
    with closing(sqlite3.connect(DATA / 'history.sqlite3')) as db, db:
        salt = rm.initialize(db)
        db.execute('DELETE FROM samples WHERE observed_us < ?', (now - 3600_000_000,))
        for group in proxies.values():
            if group['type'] != 'Smart':
                continue
            rows = rm.evaluate(db, salt, 'default', group, nodes, now, True)
            for row in rows:
                row.speed = download.get(row.name, 0)
            groups[group['name']] = rows
    ports = set() if inspect_ai else None
    if inspect_ai:
        for name in MAGPIE_PORTS:
            group = 'RM-Magpie-' + name
            if ai_pools.has_pool(proxies, group) and group in proxies:
                ai_pools.attach(proxies, group, nodes, DATA)
    if inspect_ai and any('RM-Magpie-' + name + suffix in proxies
                          for name in MAGPIE_PORTS for suffix in ('-v1', '-v2', '-v3', '-v4')):
        try:
            ports = rm.read_core(lambda pipe: diagnosis.core_listeners(pipe, MAGPIE_PORTS.values()))
        except (OSError, RuntimeError, AttributeError):
            pass  # An unavailable port check must not hide the main panel.
    result = version, proxies, groups, marker, helper_status(), ports
    if not diagnose:
        return result
    try:
        snapshot = rm.read_core(diagnosis.inspect_core)
    except (OSError, ValueError, RuntimeError, KeyError, http.client.HTTPException):
        snapshot = ('无法读取核心配置，请稍后重试。', None, None, None)
    return *result, snapshot


PAUSE = DATA / 'pause-probes'
HELPER = Path(__file__).with_name('routemind-helper.exe')
INSTALLED = DATA / HELPER.name
OVERRIDE = 'http://127.0.0.1:47891/RouteMind.js'
DNS_OFF = 'http://127.0.0.1:47891/DNS-off.js'
MAGPIE_URL = 'http://127.0.0.1:47891/Magpie.js'
MAGPIE_PORTS = {'Claude': 47898, 'OpenAI': 47899}


def magpie_status(proxies, service, ports, display):
    group = 'RM-Magpie-' + service
    marker = proxies.get(group + '-v1')
    if not proxies:
        return '请检查 Clash Party 连接', False
    if ai_pools.has_pool(proxies, group):
        return ai_pools.status(proxies, group, MAGPIE_PORTS[service] in ports, display)
    if marker is None:
        return '未检测到 Magpie 覆写，请导入并重载', False
    slots = [group + '-主', group + '-备']
    outer = proxies.get(group, {})
    active = outer.get('now')
    if (marker.get('type') != 'Selector' or not marker.get('hidden') or marker.get('all') != ['REJECT']
            or outer.get('type') != 'Selector' or outer.get('all') != slots or active not in slots):
        return '请检查分组并重载覆写', False
    for slot in slots:
        item = proxies.get(slot, {})
        choices = item.get('all')
        if (item.get('type') != 'Selector' or not isinstance(choices, list) or choices[:1] != ['REJECT']
                or not item.get('now') or item['now'] not in choices):
            return '请检查分组并重载覆写', False
    if MAGPIE_PORTS[service] not in ports:
        return '未确认核心监听，请检查端口冲突后刷新', False
    current = proxies[active]['now']
    if current == 'REJECT':
        return f'请在 {active} 选节点，当前拒绝连接', False
    other = slots[1 - slots.index(active)]
    backup = proxies[other]['now']
    tip = '，无独立备用' if backup in ('REJECT', current) else ''
    return f'{active}：{display(active)}{tip}', True


def route_color(proxies, group, usable):
    if not usable:
        return '#884420'
    outer = proxies.get(group, {})
    if outer.get('now') not in (group + ai_pools.AUTO, group + ai_pools.GEO_AUTO):
        return MUTED  # A manual selection is not a probe result.
    health = outer.get('_healthy')
    return TEAL if health is True else '#884420' if health is False else MUTED


def _mutex_exists(name):
    kernel = ctypes.WinDLL('kernel32')
    kernel.OpenMutexW.restype = ctypes.c_void_p
    handle = kernel.OpenMutexW(0x00100000, False, name)
    if handle:
        kernel.CloseHandle(ctypes.c_void_p(handle))
    return bool(handle)


def _run_marker():
    # Match the Windows volume serial and file index in helperRunMarker.
    def identity(path):
        info = path.stat()
        return f'{info.st_dev & 0xffffffff:08x}-{info.st_ino & 0xffffffffffffffff:016x}'

    return rf'Local\RouteMindHelperRun-{identity(DATA)}-{identity(INSTALLED)}'


def _session_busy():
    # The session lock is shared with other copies, older builds and --once.
    try:
        return _mutex_exists(r'Local\RouteMindHelper')
    except (OSError, AttributeError):
        return False


def running():
    try:
        return _session_busy() and _mutex_exists(_run_marker())
    except (OSError, AttributeError):
        return False


def helper_state(version, live):
    if not version:
        return '助手未安装'
    if live:
        return f'助手 {version} 运行中'
    if _session_busy():
        return f'助手 {version} 会话占用，实例未确认'
    return f'助手 {version} 已停止'


def override_ready():
    # A session-local process lock alone says nothing about who owns the TCP port.
    try:
        pid = diagnosis.loopback_owners((47891,)).get(47891)
        return bool(pid) and _mutex_exists(rf'Local\RouteMindHelperOverride47891-{pid}')
    except (OSError, AttributeError):
        return False


def can_copy_override():
    return installed() == VERSION and running() and override_ready()


def helper_build_matches():
    # Compare once on opening management, not on every readiness poll.
    try:
        with HELPER.open('rb') as bundled, INSTALLED.open('rb') as current:
            return hashlib.file_digest(bundled, 'sha256').digest() == hashlib.file_digest(current, 'sha256').digest()
    except OSError:
        return False


def installed():
    if not INSTALLED.is_file():
        return ''
    try:
        return (DATA / 'version.txt').read_text(encoding='utf-8-sig').strip()
    except (OSError, ValueError):
        return '未知'


def label(parent, text='', size=10, fg=INK, bold=False):
    return tk.Label(parent, text=text, font=(FONT, size, 'bold' if bold else 'normal'),
                    anchor='w', fg=fg, bg=parent['bg'])


def button(parent, text, action, primary=False):
    obj = tk.Button(parent, text=text, command=action, font=(FONT, 10), cursor='hand2',
                    bg=TEAL if primary else 'white', fg='white' if primary else INK,
                    relief='flat', padx=14, pady=6, bd=0)
    obj.pack(side='right', padx=(8, 0))
    return obj


class Panel(tk.Tk):
    def __init__(self):
        super().__init__()
        self.title('RouteMind · 自动选路')
        self.geometry('1060x730')
        self.minsize(930, 600)
        self.configure(bg=BG, padx=24, pady=16)
        self.option_add('*Font', (FONT, 10))
        self.groups = {}
        self.proxies = {}
        self.marker = ''
        self.rows = {}
        self.manager = None
        self.ai_window = None
        self.ai_ports = set()
        self.diagnostic = None
        self.snapshot = None
        self.operation = None
        self.timer = None
        self.busy = False
        self.events = queue.Queue()
        top = tk.Frame(self, bg=BG)
        top.pack(fill='x')
        label(top, 'RouteMind', 18, TEAL, True).pack(side='left')
        self.connection = label(top, '连接中…', fg=MUTED)
        self.connection.pack(side='left', padx=16)
        self.refresh = button(top, '立即刷新', self.update_data, True)
        self.pause = button(top, '暂停测速', self.toggle)
        self.pause.config(state='disabled')
        self.manage_button = button(top, '助手管理', self.manage)
        button(top, '网络诊断', self.diagnose)
        banner = tk.Frame(self, bg='#10354a', padx=20, pady=13)
        banner.pack(fill='x', pady=16)
        self.head = label(banner, '正在读取 Clash Party', 15, 'white', True)
        self.head.pack(fill='x')
        self.detail = label(banner, fg='#acf3d8')
        self.detail.pack(fill='x', pady=(5, 0))
        self.metrics = label(banner, fg='#d3e2f3')
        self.metrics.pack(fill='x', pady=(5, 0))
        bar = tk.Frame(self, bg=BG)
        bar.pack(fill='x', pady=(0, 10))
        self.group = ttk.Combobox(bar, state='readonly', width=20)
        self.group.pack(side='left')
        self.group.bind('<<ComboboxSelected>>', self.draw)
        self.mode = ttk.Combobox(bar, state='readonly', width=14, values=('综合稳定性', '低延迟优先', '下载实测', '排查异常'))
        self.mode.current(0)
        self.mode.pack(side='left', padx=10)
        self.mode.bind('<<ComboboxSelected>>', self.draw)
        self.hide_names = tk.BooleanVar(value=False)
        tk.Checkbutton(bar, text='隐藏节点名', variable=self.hide_names, command=self.toggle_names, bg=BG, fg=INK).pack(side='right')
        self.search = ttk.Entry(bar, width=18)
        self.search.pack(side='right')
        self.search.bind('<KeyRelease>', self.draw)
        label(bar, '搜索  ', fg=MUTED).pack(side='right')
        style = ttk.Style(self)
        style.theme_use('clam')
        style.configure('Treeview', rowheight=33, borderwidth=0, foreground=INK, font=(FONT, 10))
        style.configure('Treeview.Heading', padding=7, background='#e4ecf4', relief='flat', foreground=INK)
        style.map('Treeview', background=[('selected', '#c9ede8')], foreground=[('selected', INK)])
        frame = tk.Frame(self)
        frame.pack(fill='both', expand=True)
        columns = ('节点', '健康状态', '成功率', '中位 ms', 'P90 ms', '下载 Mbps', '样本', '距今')
        self.table = ttk.Treeview(frame, show='headings', columns=columns, selectmode='browse')
        for col, width in zip(columns, (280, 102, 78, 86, 78, 103, 60, 78)):
            self.table.heading(col, text=col)
            self.table.column(col, width=width, anchor='w' if col == '节点' else 'center', stretch=col == '节点')
        scroll = ttk.Scrollbar(frame, command=self.table.yview)
        self.table.configure(yscrollcommand=scroll.set)
        scroll.pack(side='right', fill='y')
        self.table.pack(fill='both', expand=True)
        self.table.tag_configure('stripe', background='#f5f9fc')
        self.table.tag_configure('bad', foreground='#a05028')
        self.table.bind('<<TreeviewSelect>>', self.history)
        footer = tk.Frame(self, bg=BG)
        footer.pack(fill='x', pady=(10, 0))
        self.release = None
        if getattr(sys, 'frozen', False):
            self.update_button = button(footer, f'{VERSION} · 检查更新', self.update_panel)
            self.after(1500, lambda: self.update_panel(automatic=True))
        button(footer, 'AI 专线', self.ai_routes)
        self.note = label(footer, fg=MUTED)
        self.note.pack(side='left', fill='x', expand=True)
        self.after(20, self.update_data)

    def update_panel(self, automatic=False):
        if self.update_button['state'] == 'disabled' or (automatic and self.release):
            return
        release = self.release
        if release:
            if self.operation and self.operation.poll() is None:
                self.wait_for_install()
                return
            if not messagebox.askokcancel('更新面板', f'下载并重启至 {release.tag}？\n后台助手保持不变，可稍后在助手管理中升级。', parent=self):
                return
            self.manage_button.config(state='disabled')
            if self.manager and self.manager.winfo_exists():
                self.manager.destroy()
            self.protocol('WM_DELETE_WINDOW', lambda: messagebox.showinfo('更新面板', '请等待下载完成。', parent=self))
        self.update_button.config(state='disabled', text='下载中…' if release else '检查中…')
        results = queue.Queue()

        def worker():
            try:
                results.put(updater.download(release, Path(sys.executable).parent) if release else updater.latest(VERSION))
            except Exception as error:
                results.put(error)

        def finish():
            try:
                result = results.get_nowait()
            except queue.Empty:
                self.after(150, finish)
                return
            if release:
                self.protocol('WM_DELETE_WINDOW', self.destroy)
                self.manage_button.config(state='normal')
                if not isinstance(result, Exception):
                    try:
                        updater.restart(result, release)
                    except OSError as error:
                        result = error
                    else:
                        self.destroy()
                        return
            if isinstance(result, Exception):
                self.release = None
                if not automatic:
                    messagebox.showerror('更新失败', '请确认已安装并登录新版 GitHub CLI、有私有仓库读取权限且程序目录可写。\n未通过下载校验的文件不会运行。', parent=self)
            else:
                self.release = result
                if not result and not automatic:
                    messagebox.showinfo('检查更新', f'当前面板 {VERSION}，暂无更高正式版本。', parent=self)
            text = f'更新至 {self.release.tag}' if self.release else f'{VERSION} · 检查更新'
            self.update_button.config(state='normal', text=text)

        threading.Thread(target=worker, daemon=True).start()
        self.after(150, finish)

    def update_data(self):
        if self.busy:
            return
        if self.timer:
            self.after_cancel(self.timer)
        self.busy = True
        self.refresh.config(state='disabled', text='刷新中…')
        diagnose = self.diagnostic is not None
        inspect_ai = bool(self.ai_window and self.ai_window.winfo_exists())

        def worker():
            try:
                self.events.put(load(diagnose, inspect_ai))
            except Exception as exc:
                self.events.put(exc)

        threading.Thread(target=worker, daemon=True).start()
        self.after(80, self.poll)

    def poll(self):
        try:
            result = self.events.get_nowait()
        except queue.Empty:
            self.after(80, self.poll)
            return
        self.busy = False
        self.refresh.config(state='normal', text='立即刷新')
        self.timer = self.after(30000, self.update_data)
        self.pause.config(text='恢复测速' if PAUSE.exists() else '暂停测速',
                          state='normal' if installed() in PAUSE_VERSIONS else 'disabled')
        self.snapshot = None
        self.ai_ports = set()
        if isinstance(result, Exception):
            self.groups = {}
            self.proxies = {}
            self.marker = ''
            self.connection.config(text='连接中断 · 30 秒后重试')
            self.head.config(text=str(result) if isinstance(result, RuntimeError) else '暂时无法读取本机数据')
            self.detail.config(text='请检查 Clash Party 是否正在运行，并确认仅启动一个核心。')
            self.metrics.config(text='')
            self.group.set('')
            self.group.config(values=())
        else:
            version, self.proxies, self.groups, self.marker, metrics, ports = result[:6]
            self.ai_ports = ports or set()
            if self.diagnostic and len(result) == 7:
                self.snapshot = result[6]
            if ((self.diagnostic and self.snapshot is None) or
                    (ports is None and self.ai_window and self.ai_window.winfo_exists())):
                self.update_data()
            self.updated = time.strftime('%H:%M:%S')
            self.connection.config(text=f'{version}   ·   {self.updated} 更新')
            self.group.config(values=list(self.groups))
            if not self.groups:
                self.group.set('')
                self.head.config(text='还没有 Smart 组')
                self.detail.config(text='请打开助手管理，按说明启用 Smart 内核和 RouteMind 覆写。')
            elif self.group.get() not in self.groups:
                self.group.current(0)
            self.metrics.config(text=metrics)
        self.draw()

    def toggle_names(self):
        self.search.delete(0, 'end')
        self.draw()
        if self.ai_window and self.ai_window.winfo_exists():
            self.ai_window.refresh_routes()

    def display(self, row):
        return row.alias if self.hide_names.get() else row.name

    def route(self, group):
        target = self.proxies.get(group, {}).get('now')
        if not target:
            return '待选'
        if self.proxies.get(target, {}).get('type') == 'Smart':
            return 'Smart'
        if not self.hide_names.get():
            return target[:32]
        return next((n.alias for n in self.groups.get(self.group.get(), []) if n.name == target), '其他分组或节点')

    def draw(self, event=None):
        if self.diagnostic:
            self.diagnostic.render()
        self.table.delete(*self.table.get_children())
        self.rows.clear()
        self.note.config(text='')
        if self.group.get() not in self.groups:
            return
        rows = self.groups[self.group.get()]
        good = sum(n.status == '达标' for n in rows)
        measured = sum(n.speed > 0 for n in rows)
        mode = self.mode.current()
        if mode == 1:
            rows = sorted(rows, key=lambda n: (n.status != '达标', n.middle or math.inf, n.p90))
        elif mode == 2:
            rows = sorted(rows, key=lambda n: -n.speed)
        elif mode == 3:
            rows = [n for n in rows if n.status != '达标']
        version = installed()
        state = helper_state(version, running())
        if version in PAUSE_VERSIONS and PAUSE.exists():
            state += ' · 测速已暂停'
        if version and version != VERSION:
            state += ' · 可升级'
        self.head.config(text=f'{good} / {len(self.groups[self.group.get()])} 个节点达标     ·     {measured} 个有下载成绩     ·     {state}')
        if not self.marker or 'RM-测速' not in self.proxies:
            text = '当前仅显示 Smart 健康检查，打开助手管理查看启用步骤。'
        elif mode == 2 and not measured:
            text = '暂无近 24 小时有效下载成绩，助手会在空闲时分批测速。'
        elif mode == 3:
            text = f'共 {len(rows)} 个未达标节点，点击任意一行查看最近记录。'
        elif mode != 2 and not rm.sufficient(good, len(rows)):
            text = '健康检查覆盖不足，等待核心积累样本。'
        else:
            text = '核心分组选择    ' + '     ·     '.join(f'{g}   {self.route(g)}' for g in ('均衡优选', '大流量优选', '测速第1名'))
        self.detail.config(text=text)
        query = self.search.get().strip().casefold()
        for n in rows:
            title = self.display(n)
            if query not in title.casefold():
                continue
            tags = ['stripe'] if len(self.rows) % 2 else []
            if n.status not in ('达标', '观察中'):
                tags.append('bad')
            values = (title, n.status, f'{n.rate:.0%}' if n.history else '—',
                      f'{n.middle:g}' if n.middle else '—', n.p90 or '—',
                      f'{n.speed:.1f}' if n.speed else '—', len(n.history),
                      f'{n.age // 60} 分' if n.history else '—')
            key = self.table.insert('', 'end', values=values, tags=tags)
            self.rows[key] = n
        self.note.config(text=f'显示 {len(self.rows)} 个节点    ·    近 1 小时健康检查    ·    点击行查看历史    ·    切换视图只影响列表')

    def history(self, event):
        selected = self.table.selection()
        if not selected or selected[0] not in self.rows:
            return
        n = self.rows[selected[0]]
        samples = []
        for stamp, delay in n.history[-6:]:
            clock = datetime.fromtimestamp(stamp / 1e6).strftime('%H:%M')
            samples.append(f'{clock}  {str(delay) + " ms" if delay else "失败"}')
        self.note.config(text=n.status + '    ·    ' + ('     '.join(samples) or '暂无可用历史'))

    def toggle(self):
        try:
            if PAUSE.exists():
                PAUSE.unlink(missing_ok=True)
            else:
                PAUSE.touch()
        except OSError as error:
            messagebox.showerror('测速设置失败', str(error), parent=self)
            return
        self.pause.config(text='恢复测速' if PAUSE.exists() else '暂停测速')
        self.draw()

    def edit_target(self, service):
        path = DATA / ('RM-Magpie-' + service + '.json')
        win = tk.Toplevel(self.ai_window, bg=BG, padx=20, pady=16)
        win.title(service + ' · 专线设置')
        win.transient(self.ai_window)
        win.grab_set()
        label(win, '检测地址（留空自动学习专线目标）', bold=True).pack(fill='x', pady=(0, 4))
        entry = ttk.Entry(win, font=(FONT, 10))
        entry.insert(0, ai_pools.read_target(path))
        entry.pack(fill='x')
        label(win, '可手动指定 https://域名。只检测根路径，不发送密钥。', fg=MUTED).pack(fill='x', pady=(4, 12))
        group = self.proxies['RM-Magpie-' + service]
        available = group.get('_eligible', {})
        excluded = list(group.get('_excluded', []))
        names = list(available)
        aliases = {n.name: n.alias for rows in self.groups.values() for n in rows if n.alias != '—'}
        titles = {n: (aliases.get(n, f'节点 {i+1}') if self.hide_names.get() else n) for i, n in enumerate(names)}
        fixed = None
        if 'RM-Magpie-' + service + '-v4' in self.proxies:
            label(win, '出口（固定也须通过地区和联网检测）', bold=True).pack(fill='x')
            pins, options = [None], ['自动优选']
            for name in names:
                if name in (group.get('_pool') or ()):
                    pins.append(available[name])
                    options.append(titles[name] + ' · ' + group['_regions'][name][:2])
            pin = group.get('_pin')
            if pin not in pins:
                pins.append(pin)
                options.append('原固定节点不可用（保留设置）')
            fixed = ttk.Combobox(win, values=options, state='readonly')
            fixed.current(pins.index(pin))
            fixed.pack(fill='x', pady=(4, 10))
        label(win, '节点核验结果 · 点击选中即可排除', bold=True).pack(fill='x')
        label(win, '地区未知或不符的节点不参与优选。排除仅影响本专线。', fg=MUTED).pack(fill='x')
        wrap = tk.Frame(win, bg=BG)
        wrap.pack(fill='both', expand=True, pady=6)
        box = tk.Listbox(wrap, selectmode=tk.MULTIPLE, exportselection=False, width=52,
                         height=8, font=(FONT, 10), selectbackground=TEAL, relief='flat')
        scroll = ttk.Scrollbar(wrap, command=box.yview)
        box.configure(yscrollcommand=scroll.set)
        scroll.pack(side='right', fill='y')
        box.pack(fill='both', expand=True)
        for i, name in enumerate(names):
            note = group.get('_regions', {}).get(name, '地区未知')
            if available[name] in excluded:
                note = '手动排除'
            box.insert('end', f'{note}    {titles[name]}')
            if available[name] in excluded:
                box.selection_set(i)
        bar = tk.Frame(win, bg=BG)
        bar.pack(fill='x')

        def save():
            # Keep exclusions for temporarily absent subscriptions.
            blocked = [n for n in excluded if n not in available.values()]
            blocked.extend(available[names[i]] for i in box.curselection())
            try:
                ai_pools.save_target(path, entry.get(), blocked, pins[fixed.current()] if fixed is not None else None)
            except (ValueError, OSError) as exc:
                messagebox.showerror('未保存', str(exc), parent=win)
                return
            win.destroy()
            if not self.busy:
                self.update_data()

        def reset():
            box.selection_clear(0, 'end')
            excluded.clear()

        button(bar, '清除排除', reset)
        button(bar, '保存', save, True)
        button(bar, '取消', win.destroy)

    def ai_routes(self):
        if self.ai_window and self.ai_window.winfo_exists():
            self.ai_window.lift()
            return
        win = self.ai_window = tk.Toplevel(self, bg=BG, padx=22, pady=18)
        win.title('AI 专线')
        win.transient(self)
        self.ai_ports = set()
        title = tk.Frame(win, bg=BG)
        title.pack(fill='x')
        label(title, 'Magpie 供应商专线', 14, TEAL, True).pack(side='left')
        notice = label(win, fg='#884420')
        notice.pack(fill='x', pady=(6, 0))
        label(win, '1. 在 Clash Party 启用并重载 Magpie.js。旧版请先更新这张覆写。').pack(fill='x', pady=(8, 2))
        label(win, '2. 按供应商支持地区筛选出口，在「专线设置」查看核验结果或固定合格节点。').pack(fill='x')
        label(win, '3. 刷新状态，复制到 Magpie 对应供应商的「代理」，不要改 API 地址。').pack(fill='x', pady=(2, 10))

        def copy_url(url, what):
            if url == MAGPIE_URL and not can_copy_override():
                feedback.config(text='覆写服务未就绪，未复制', fg='#884420')
                return
            win.clipboard_clear()
            win.clipboard_append(url)
            feedback.config(text=f'已复制{what}', fg=TEAL)

        install = button(title, '复制覆写地址', lambda: copy_url(MAGPIE_URL, '覆写地址'), True)
        states = {}
        for service, port in MAGPIE_PORTS.items():
            url = f'http://127.0.0.1:{port}'
            row = tk.Frame(win, bg='white', padx=12, pady=8)
            row.pack(fill='x', pady=1)
            btn = button(row, '复制代理', lambda u=url, s=service: copy_url(u, s + ' 代理'), True)
            edit = button(row, '专线设置', lambda s=service: self.edit_target(s))
            info = tk.Frame(row, bg='white')
            info.pack(side='left', fill='x', expand=True)
            label(info, f'{service}     {url}', 11, INK, True).pack(fill='x')
            state = label(info, fg=MUTED)
            state.configure(justify='left')
            state.pack(fill='x', pady=(2, 0))
            states[service] = (state, btn, edit)

        label(win, 'DeepSeek、Qwen 和浏览器不变。仅对应供应商的模型、账号及密钥代理需继承。', fg=MUTED).pack(fill='x', pady=(10, 2))
        label(win, '出口地区由 Cloudflare 检测，不代表账号授权、API 可用或中转上游地区。', fg=MUTED).pack(fill='x')
        bar = tk.Frame(win, bg=BG)
        bar.pack(fill='x', pady=(10, 0))
        refresh_btn = button(bar, '刷新状态', self.update_data)
        manage_btn = button(bar, '助手管理', self.manage)
        feedback = label(bar, fg=TEAL)
        feedback.pack(side='left')

        def refresh_routes():
            ready = installed() == VERSION and running()
            serving = ready and override_ready()
            install.config(state='normal' if serving else 'disabled')
            manage_btn.config(state=self.manage_button['state'])
            refresh_btn.config(state='disabled' if self.busy else 'normal', text='刷新中…' if self.busy else '刷新状态')
            warnings = []
            if not ready:
                warnings.append(f'请先在助手管理中升级并启动 {VERSION} 助手。')
            elif not serving:
                warnings.append('覆写服务未就绪，请检查核心连接和 47891 端口占用。')
            if ready and PAUSE.exists():
                warnings.append('测速已暂停，专线不自动切换。')
            if any('RM-AI-' + s + '-v1' in self.proxies for s in ('Claude', 'OpenAI', 'OpenCode')):
                warnings.append('仅需 Magpie 时，请停用旧 AI 域名覆写，避免影响浏览器。')
            notice.config(text='\n'.join(warnings) or '每分钟检测。地区不符或未知时停用该出口，不主动断开旧连接。',
                          justify='left', fg='#884420' if warnings else MUTED)
            for service, (state, btn, edit) in states.items():
                group = 'RM-Magpie-' + service
                editable = group + '-v4' in self.proxies and '_eligible' in self.proxies.get(group, {})
                edit.config(state='normal' if ready and editable and not self.busy else 'disabled')
                text, usable = magpie_status(self.proxies, service, self.ai_ports, self.route)
                if group in self.proxies and group + '-v4' not in self.proxies:
                    text, usable = '旧卡片无地区核验，请更新原 Magpie.js 并重载', False
                state.config(text=text, fg=route_color(self.proxies, group, usable))
                btn.config(state='normal' if ready and usable and not self.busy else 'disabled')

        def refresh():
            refresh_routes()
            win.after(1000, refresh)

        win.refresh_routes = refresh_routes
        if not self.busy:
            self.update_data()
        refresh()

    def diagnose(self):
        if self.diagnostic:
            self.diagnostic.lift()
            return
        self.diagnostic = Diagnostic(self)
        self.update_data()

    def manage(self):
        # The AI window can receive a click before its next button-state refresh.
        if self.manage_button['state'] == 'disabled':
            return
        if self.manager and self.manager.winfo_exists():
            self.manager.lift()
            return
        win = self.manager = tk.Toplevel(self, bg=BG, padx=22, pady=18)
        win.title('助手管理')
        win.transient(self)
        win.resizable(False, False)
        version = installed()
        live = running()
        reinstall = version == VERSION and not helper_build_matches()
        state = helper_state(version, live)
        marker = self.marker or '未检测到'
        label(win, f'{state}      ·      覆写 {marker}', 14, TEAL, True).pack(fill='x')
        group = self.proxies.get(self.group.get(), {})
        flags = {True: '开启', False: '关闭'}
        if group:
            label(win, '当前核心    LightGBM ' + flags.get(group.get('useLightGBM'), '未知') +
                  '    数据采集 ' + flags.get(group.get('collectData'), '未知'), fg=MUTED).pack(fill='x', pady=8)
        if not self.marker:
            guide = '先启动助手，在 Clash Party 的「覆写」页导入下方地址，\n全局启用 RouteMind.js。已有旧版请刷新原卡片。'
        elif self.marker == OVERRIDE_REVISION:
            guide = (f'已检测到 {OVERRIDE_REVISION} 覆写和测速分组。' if 'RM-测速' in self.proxies
                     else '未检测到测速分组，请检查基础配置是否包含 Smart 组并重载。')
        else:
            guide = override_warning(self.marker, management=True)
        label(win, guide).pack(fill='x', pady=8)
        label(win, '内核选择 Smart，关闭「使用自动 Smart 规则覆写」，避免重复覆写。\n面板显示核心实际值，可能与设置页的保存值不同。', fg=MUTED).pack(fill='x')
        line = tk.Frame(win, bg=BG)
        line.pack(fill='x', pady=10)
        label(line, OVERRIDE).pack(side='left')

        def copy(address, btn):
            if not can_copy_override():
                btn.config(state='disabled', text='服务未就绪')
                return
            win.clipboard_clear()
            win.clipboard_append(address)
            btn.config(text='已复制')

        copy_btn = button(line, '复制地址', lambda: copy(OVERRIDE, copy_btn))
        copy_btn.config(state='disabled')
        ttk.Separator(win).pack(fill='x', pady=6)
        label(win, 'DNS 自动开启', 11, TEAL, True).pack(fill='x')
        label(win, 'Clash Party 2.0.5 开 TUN 时会打开 DNS。先开 TUN，再关闭 DNS。\n如需持续关闭，可在「覆写」中导入下方地址，仅为当前本地配置启用并重载。\n解析将交给系统，可能影响域名分流。侧栏仍可能显示开启，停用该覆写即可恢复。').pack(fill='x', pady=5)
        line = tk.Frame(win, bg=BG)
        line.pack(fill='x', pady=(0, 10))
        if version == VERSION and live:
            unavailable = ('覆写服务未就绪，请重装助手以匹配当前面板。' if reinstall else
                           '覆写服务未就绪，请检查核心连接和 47891 端口占用。')
            label(line, DNS_OFF).pack(side='left')
            dns_btn = button(line, '复制 DNS 关闭地址', lambda: copy(DNS_OFF, dns_btn))
            notice = label(win, fg='#884420')
            notice.pack(fill='x')

            def refresh_copy():
                serving = can_copy_override()
                for btn, title in ((copy_btn, '复制地址'), (dns_btn, '复制 DNS 关闭地址')):
                    btn.config(state='normal' if serving else 'disabled')
                    if not serving or btn['text'] == '服务未就绪':
                        btn.config(text=title)
                notice.config(text='' if serving else unavailable)
                win.after(1000, refresh_copy)

            refresh_copy()
        else:
            label(line, f'启动 {VERSION} 助手后可复制 DNS 关闭地址。', fg=MUTED).pack(side='left')
        label(win, '安装会开启登录自启，后台测速会消耗流量。关闭面板后助手继续运行。\n默认关闭助手直连竞速，回退旧版可能让网站看到真实 IP。', fg='#884420').pack(fill='x')
        actions = tk.Frame(win, bg=BG)
        actions.pack(fill='x', pady=(20, 0))
        if reinstall or version != VERSION or not live:
            if version == VERSION:
                action = '重装助手' if reinstall else '启动助手'
            else:
                action = f'升级至 {VERSION}' if version else '安装并启动'
            button(actions, action, lambda: self.execute('--install'), True)
        if version in PAUSE_VERSIONS and (DATA / 'routemind-helper.exe.previous').is_file():
            button(actions, '回退旧版', lambda: self.execute('--rollback'))
        if (DATA / 'status.txt').exists():
            button(actions, '打开报告', self.open_report)
        if version:
            button(actions, '卸载助手', lambda: self.execute('--uninstall'))

    def open_report(self):
        try:
            os.startfile(DATA / 'status.txt')
        except OSError as error:
            messagebox.showerror('打开失败', str(error), parent=self.manager)

    def execute(self, action):
        if action == '--uninstall' and not messagebox.askyesno('卸载助手', '若使用 Magpie，请先恢复供应商代理。再关闭 RouteMind、AI 专线及 DNS-off 覆写。\n确定停止助手并移除自启？本地历史会保留。', parent=self.manager):
            return
        if not HELPER.exists():
            messagebox.showerror('缺少助手', '请运行打包好的 RouteMind.exe。', parent=self.manager)
            return
        env = os.environ.copy()
        env.pop('RM_DATA_DIR', None)
        try:
            self.operation = subprocess.Popen([str(HELPER), action], env=env)
        except OSError as error:
            messagebox.showerror('启动失败', str(error), parent=self.manager)
            return
        self.manager.destroy()
        self.manage_button.config(state='disabled', text='处理中…')
        self.protocol('WM_DELETE_WINDOW', self.wait_for_install)
        self.after(300, self.check_operation)

    def wait_for_install(self):
        messagebox.showinfo('助手管理', '请在助手操作结束后关闭面板。', parent=self)

    def check_operation(self):
        if self.operation.poll() is None:
            self.after(300, self.check_operation)
            return
        self.protocol('WM_DELETE_WINDOW', self.destroy)
        self.manage_button.config(state='normal', text='助手管理')
        self.update_data()
        self.manage()


class Diagnostic(tk.Toplevel):
    def __init__(self, panel):
        super().__init__(panel, bg=BG, padx=22, pady=18)
        self.panel = panel
        self.title('网络诊断')
        self.transient(panel)
        self.protocol('WM_DELETE_WINDOW', self.close)
        self.cancel = threading.Event()
        self.messages = queue.Queue()
        self.testing = False
        self.ready = False
        self.heading = label(self, '正在读取当前连接…', 14, TEAL, True)
        self.heading.pack(fill='x')
        self.nodes = self.paragraph()
        self.activity = self.paragraph()
        self.dns = self.paragraph()
        ttk.Separator(self).pack(fill='x', pady=8)
        label(self, '网页路径对照', 13, TEAL, True).pack(fill='x')
        self.paragraph('同一时刻分别通过原兜底组和 RouteMind 网页入口请求两个 HTTPS 检测站点。\n共 6 组，测到收到响应头为止。两路共享网络和后台负载，实际出口可能不同。')
        self.guide = self.paragraph()
        self.outcome = self.paragraph()
        bar = tk.Frame(self, bg=BG)
        bar.pack(fill='x', pady=(8, 0))
        self.start = button(bar, '开始对照', self.compare, True)
        self.start.config(state='disabled')
        button(bar, '刷新诊断', panel.update_data)
        button(bar, '助手管理', panel.manage)

    def paragraph(self, text=''):
        obj = label(self, text, fg=INK)
        obj.configure(wraplength=625, justify='left')
        obj.pack(fill='x', pady=5)
        return obj

    def close(self):
        self.cancel.set()
        self.panel.diagnostic = None
        self.panel.snapshot = None
        self.destroy()

    def render(self):
        panel = self.panel
        self.ready = False
        self.start.config(state='disabled')
        if panel.snapshot is None:
            self.heading.config(text='正在读取当前连接…' if panel.busy else '无法读取核心，请检查 Clash Party。')
            for item in (self.nodes, self.activity, self.dns, self.guide):
                item.config(text='')
            return
        dns, counts, probes, mode = panel.snapshot
        self.heading.config(text=f'在用节点  ·  {panel.updated} 更新')
        rows = panel.groups.get(panel.group.get(), [])
        self.nodes.config(text=diagnosis.node_summary(rows, counts, time.time_ns() // 1000,
                                                      hide_names=panel.hide_names.get()))
        self.dns.config(text=dns)
        activity = '测速状态未知' if probes is None else '此刻未观察到助手测速连接'
        if probes:
            activity = f'检测到 {probes} 条测速连接。可在主面板暂停测速后复测。'
        self.activity.config(text=activity)
        if not running() or installed() != VERSION:
            guide = f'请在助手管理中升级并启动 {VERSION}，以便将对照请求排除在日常统计之外。'
        elif panel.marker != OVERRIDE_REVISION:
            guide = override_warning(panel.marker) or f'请检查 {OVERRIDE_REVISION} 覆写。'
        elif mode != 'rule':
            guide = '当前未处于规则模式，无法代表正常分流路径。'
        else:
            self.ready = True
            guide = 'v25 已取消网页竞速对照；此功能仅用于旧版诊断，升级后无需使用。'
        self.guide.config(text=guide)
        if self.ready and not self.testing:
            self.start.config(state='normal')

    def compare(self):
        self.testing = True
        self.start.config(state='disabled')
        self.outcome.config(text='准备检测…')

        def worker():
            try:
                text = diagnosis.compare(self.cancel, lambda msg: self.messages.put((False, msg)))
            except Exception:
                text = '对照检测未完成，请检查助手和核心状态。'
            self.messages.put((True, text))

        threading.Thread(target=worker, daemon=True).start()
        self.after(100, self.poll)

    def poll(self):
        try:
            finished, text = self.messages.get_nowait()
        except queue.Empty:
            self.after(100, self.poll)
            return
        if finished:
            self.testing = False
            if self.ready and running() and installed() == VERSION:
                self.start.config(state='normal')
                text = time.strftime('%H:%M:%S  ') + text
            else:
                text = '助手或核心状态变化，请刷新诊断后重试。'
        else:
            self.after(100, self.poll)
        self.outcome.config(text=text)


if __name__ == '__main__':
    Panel().mainloop()
