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

import diagnosis
import routemind as rm
import shell_integration
import updater

DATA = Path(os.environ['LOCALAPPDATA']) / 'RouteMind'
BG, INK, MUTED, TEAL = '#f3f6fa', '#142c43', '#536980', '#006f68'
FONT = 'Microsoft YaHei UI'
VERSION = '26.5'
PAUSE_VERSIONS = ('24.1', '24.2', '24.3', '24.4', '24.5', '24.6', '24.7', '24.8', '24.9', '24.10', '24.11', '25.0', '25.1', '25.2', '26.0', '26.1', '26.2', '26.3', VERSION)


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
            stamp = item.get('last_success')
            if not item.get('success_time_known') and (not stamp or stamp.startswith('0001-')):
                stamp = item.get('last_tested')
            last = datetime.fromisoformat(stamp)
            speed = float(item['ewma'])
            recent = float(item.get('last_mbps', 0))
            if not last.tzinfo or not math.isfinite(speed) or speed <= 0 or 0 < recent < speed / 4:
                continue
            age = now - last.timestamp()
            if 0 <= age <= 86400 and item['samples'] > 0 and not item['fails']:
                results[name] = speed * (0.75 if age > 21600 else 1)
        except (KeyError, TypeError, ValueError, OSError, OverflowError, AttributeError):
            continue
    return results


def helper_status():
    try:
        path = DATA / 'status.txt'
        modified = path.stat().st_mtime
        stamp = datetime.fromtimestamp(modified).strftime('%m-%d %H:%M')
    except (OSError, ValueError):
        return '暂无助手报告'
    return f'助手报告 {stamp}'


OVERRIDE_MAJOR = 26
OVERRIDE_REVISION = 'v26.4'
OVERRIDE_MARKER = ['PASS', 'REJECT', 'DIRECT']
OVERRIDE_REFRESH = '覆写需要更新：请在 Clash Party「覆写」页刷新 RouteMind.js 卡片（右上角圆形箭头）。'


def override_version(proxies):
    versions = [int(key.split('-')[-1]) for key in proxies if re.fullmatch('RM-覆写版本-[1-9][0-9]*', key)]
    # 单一 v26 标记且形状为 PASS,REJECT,DIRECT；26.0–26.3 的旧标记均需刷新。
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


def load(diagnose=False):
    version, proxies, providers = rm.read_core()
    nodes = rm.inventory(proxies, providers)
    groups = {}
    DATA.mkdir(exist_ok=True, parents=True)
    now = time.time_ns() // 1000
    marker = override_version(proxies)
    download = speeds(DATA / 'state.json', now / 1e6) if marker == OVERRIDE_REVISION else {}
    members = set(proxies.get('RM-测速', {}).get('all') or [])
    with closing(sqlite3.connect(DATA / 'history.sqlite3')) as db, db:
        salt = rm.initialize(db)
        db.execute('DELETE FROM samples WHERE observed_us < ?', (now - 3600_000_000,))
        for group in proxies.values():
            if group['type'] != 'Smart':
                continue
            rows = rm.evaluate(db, salt, 'default', group, nodes, now, True)
            for row in rows:
                info = nodes.get(row.name, ())
                if row.name in members and len(info) == 1 and info[0][1].get('alive') is not False:
                    row.speed = download.get(row.name, 0)
            groups[group['name']] = rows
    result = version, proxies, groups, marker, helper_status()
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


def label(parent, text='', size=10, fg=INK, bold=False, **options):
    return tk.Label(parent, text=text, font=(FONT, size, 'bold' if bold else 'normal'),
                    anchor='w', fg=fg, bg=parent['bg'], **options)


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
        self.mode = ttk.Combobox(bar, state='readonly', width=14, values=('综合稳定性', '低延迟优先', '下载评分', '排查异常'))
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
        columns = ('节点', '健康状态', '成功率', '中位 ms', 'P90 ms', '评分 Mbps', '样本', '距今')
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

        def worker():
            try:
                self.events.put(load(diagnose))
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
            version, self.proxies, self.groups, self.marker, metrics = result[:5]
            if self.diagnostic and len(result) == 6:
                self.snapshot = result[5]
            if self.diagnostic and self.snapshot is None:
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
        # metrics label is refreshed in poll(); do not mutate it here.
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
        elif mode == 2:
            text = '评分按测速时效折算，不是文件下载速度。过期、离线、失败或严重掉速时显示 —。'
        elif mode == 3:
            text = f'共 {len(rows)} 个未达标节点，点击任意一行查看最近记录。'
        elif mode != 2 and not rm.sufficient(good, len(rows)):
            text = '健康检查覆盖不足，等待核心积累样本。'
        else:
            text = '核心分组选择    ' + '     ·     '.join(f'{g}   {self.route(g)}' for g in ('测速第1名', 'RM-下载池', '下载优选'))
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
        win = self.manager = tk.Toplevel(self, bg=BG, padx=22, pady=12)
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
        line.pack(fill='x', pady=5)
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
                for btn, title in ((copy_btn, '复制地址'), (dns_btn, '复制 DNS 关闭地址'),
                                   (shell_btn, '复制当前代理命令')):
                    btn.config(state='normal' if serving else 'disabled')
                    if not serving or btn['text'] == '服务未就绪':
                        btn.config(text=title)
                notice.config(text='' if serving else unavailable)
                win.after(1000, refresh_copy)
        else:
            label(line, f'启动 {VERSION} 助手后可复制 DNS 关闭地址。', fg=MUTED).pack(side='left')
        ttk.Separator(win).pack(fill='x', pady=8)
        shell_line = tk.Frame(win, bg=BG)
        shell_line.pack(fill='x')
        label(shell_line, 'PowerShell 代理', 11, TEAL, True).pack(side='left')

        def copy_shell(btn):
            if not can_copy_override():
                btn.config(state='disabled', text='服务未就绪')
                return
            try:
                port = shell_integration.fetch_active_port()
                script = shell_integration.session_script_for_port(port)
            except shell_integration.ShellIntegrationError as error:
                messagebox.showerror('读取 PowerShell 代理端口失败', str(error), parent=win)
                return
            try:
                win.clipboard_clear()
                win.clipboard_append(script)
            except tk.TclError as error:
                messagebox.showerror('复制 PowerShell 代理命令失败', str(error), parent=win)
                return
            btn.config(text='已复制 · 在 PowerShell 粘贴执行')

        shell_btn = button(shell_line, '复制当前代理命令', lambda: copy_shell(shell_btn))
        shell_btn.config(state='disabled')
        if version == VERSION and live:
            refresh_copy()
        label(win, '执行策略限制加载 profile（如 Restricted）时，复制命令粘贴到当前窗口执行。\n仅设置会话代理，不改系统代理、TUN 或执行策略。', fg=MUTED, justify='left').pack(fill='x', pady=4)
        integration = tk.Frame(win, bg=BG)
        integration.pack(fill='x', pady=(0, 8))
        profile_note = ('写入 PowerShell 5.1 / 7 用户 profile，新窗口自动读取端口' if version == VERSION
                        else f'请先安装 {VERSION} 助手。撤销自动接入无需助手。')
        label(integration, profile_note, fg=MUTED).pack(side='left')

        def shell_profile(action):
            try:
                if action == 'enable':
                    detail = shell_integration.enable() + '\n若执行策略禁止加载 profile，请改用「复制当前代理命令」。'
                else:
                    detail = shell_integration.disable()
                messagebox.showinfo('PowerShell 代理配置', detail, parent=win)
            except shell_integration.ShellIntegrationError as error:
                messagebox.showerror('PowerShell 代理配置失败', str(error), parent=win)

        if version == VERSION:
            button(integration, '启用自动接入', lambda: shell_profile('enable'))
        button(integration, '撤销自动接入', lambda: shell_profile('disable'))
        label(win, '安装会开启登录自启，后台测速会消耗流量。关闭面板后助手继续运行。\n网页、视频和图片遵循现有用户规则和系统兜底；IDM 使用测速后的下载池。', fg='#884420').pack(fill='x')
        actions = tk.Frame(win, bg=BG)
        actions.pack(fill='x', pady=(8, 0))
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
        if action == '--uninstall' and not messagebox.askyesno('卸载助手', '先关闭 RouteMind 和 DNS-off 覆写。\n卸载不会改动 PowerShell 配置，可在助手管理中单独撤销自动接入。\n确定停止助手并移除自启？本地历史会保留。', parent=self.manager):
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
        self.ready = False
        self.heading = label(self, '正在读取当前连接…', 14, TEAL, True)
        self.heading.pack(fill='x')
        self.nodes = self.paragraph()
        self.activity = self.paragraph()
        self.dns = self.paragraph()
        ttk.Separator(self).pack(fill='x', pady=8)
        self.guide = self.paragraph()
        bar = tk.Frame(self, bg=BG)
        bar.pack(fill='x', pady=(8, 0))
        button(bar, '刷新诊断', panel.update_data)
        button(bar, '助手管理', panel.manage)

    def paragraph(self, text=''):
        obj = label(self, text, fg=INK)
        obj.configure(wraplength=625, justify='left')
        obj.pack(fill='x', pady=5)
        return obj

    def close(self):
        self.panel.diagnostic = None
        self.panel.snapshot = None
        self.destroy()

    def render(self):
        panel = self.panel
        self.ready = False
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
            guide = f'请在助手管理中升级并启动 {VERSION}，以启用测速和 IDM 下载池。'
        elif panel.marker != OVERRIDE_REVISION:
            guide = override_warning(panel.marker) or f'请检查 {OVERRIDE_REVISION} 覆写。'
        elif mode != 'rule':
            guide = '当前未处于规则模式，无法代表正常分流路径。'
        else:
            self.ready = True
            guide = 'v26 已移除 AI 专线、网站分档和网页竞速；网页、视频、图片遵循用户规则和系统兜底，IDM 按国内直连/国外下载池分流。'
        self.guide.config(text=guide)


if __name__ == '__main__':
    Panel().mainloop()
