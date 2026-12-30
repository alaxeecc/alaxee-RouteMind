"""Manage the PowerShell helper, isolated Edge windows and current-tab extension export."""

from __future__ import annotations

import ctypes
import hashlib
import os
from pathlib import Path
import subprocess
import sys
import threading
import tkinter as tk
from tkinter import filedialog, messagebox

import models_window
import shell_integration
import updater


DATA = Path(os.environ.get("LOCALAPPDATA", Path.home() / "AppData/Local")) / "RouteMind"
HELPER = Path(__file__).with_name("routemind-helper.exe")
INSTALLED = DATA / HELPER.name
VERSION = "26.12"
WEB_FILES = ('manifest.json', 'popup.html', 'popup.css', 'page.js', 'popup.js')
BG, INK, MUTED, TEAL = "#f3f6fa", "#142c43", "#536980", "#006f68"
FONT = "Microsoft YaHei UI"


def export_web_extension(parent: Path) -> Path:
    """Create a persistent unpacked extension outside the one-file bundle."""
    source = Path(__file__).with_name('browser')
    files = {name: (source / name).read_bytes() for name in WEB_FILES}
    destination = parent / f'RouteMind-Web-{VERSION}'
    destination.mkdir()  # Never replace another directory or merge with its contents.
    created = []
    try:
        for name, contents in files.items():
            target = destination / name
            with target.open('xb') as stream:
                created.append(target)
                stream.write(contents)
    except OSError:
        for target in created:
            target.unlink(missing_ok=True)
        destination.rmdir()
        raise
    return destination


def installed() -> str:
    if not INSTALLED.is_file():
        return ""
    try:
        return (DATA / "version.txt").read_text(encoding="utf-8-sig").strip()
    except OSError:
        return "未知"


def helper_build_matches() -> bool:
    try:
        with HELPER.open("rb") as bundled, INSTALLED.open("rb") as current:
            return hashlib.file_digest(bundled, "sha256").digest() == hashlib.file_digest(current, "sha256").digest()
    except OSError:
        return False


def _mutex_exists(name: str) -> bool:
    kernel = ctypes.WinDLL("kernel32")
    kernel.OpenMutexW.restype = ctypes.c_void_p
    kernel.OpenMutexW.argtypes = (ctypes.c_uint32, ctypes.c_int, ctypes.c_wchar_p)
    handle = kernel.OpenMutexW(0x00100000, False, name)  # SYNCHRONIZE only
    if handle:
        kernel.CloseHandle(ctypes.c_void_p(handle))
    return bool(handle)


def _run_marker() -> str:
    # Match helperRunMarker in platform_windows.go, including the parent directory.
    def identity(path: Path) -> str:
        info = path.stat()
        return f"{info.st_dev & 0xffffffff:08x}-{info.st_ino & 0xffffffffffffffff:016x}"

    return rf"Local\RouteMindHelperRun-{identity(DATA)}-{identity(INSTALLED)}"


def helper_state() -> str:
    # The process can be running while Mihomo is starting or unavailable.
    if not _mutex_exists(r"Local\RouteMindHelper"):
        return "stopped"
    try:
        if _mutex_exists(_run_marker()):
            return "live"
    except OSError:
        pass
    return "busy"


def label(parent, text="", size=10, fg=INK, bold=False, **options):
    return tk.Label(parent, text=text, font=(FONT, size, "bold" if bold else "normal"),
                    anchor="w", fg=fg, bg=parent["bg"], **options)


def button(parent, text, action, primary=False):
    obj = tk.Button(parent, text=text, command=action, font=(FONT, 10), cursor="hand2",
                    bg=TEAL if primary else "white", fg="white" if primary else INK,
                    relief="flat", padx=14, pady=6, bd=0)
    obj.pack(side="right", padx=(8, 0))
    return obj


class Panel(tk.Tk):
    def __init__(self):
        super().__init__()
        self.title("RouteMind · 会话代理与网页助手")
        # Let Tk expand with scaled fonts and status changes instead of clipping the toolbar.
        self.minsize(760, 510)
        self.configure(bg=BG, padx=24, pady=18)
        self.option_add("*Font", (FONT, 10))
        self.manager = None
        self.operation = None

        top = tk.Frame(self, bg=BG)
        top.pack(fill="x")
        label(top, "RouteMind", 18, TEAL, True).pack(side="left")
        self.connection = label(top, "检测中…", fg=MUTED)
        self.connection.pack(side="left", padx=16)
        button(top, "立即刷新", self.refresh, True)
        button(top, "助手管理", self.manage)
        button(top, "网页助手", self.web_assistant)

        banner = tk.Frame(self, bg="#10354a", padx=20, pady=16)
        banner.pack(fill="x", pady=18)
        label(banner, "PowerShell 会话代理", 16, "white", True).pack(fill="x")
        label(banner, "只读取 Clash 当前本地代理端口；不修改 Clash 配置、DNS、TUN、Smart 或 IDM。",
              fg="#d3e2f3", wraplength=650, justify="left").pack(fill="x", pady=(8, 0))

        body = tk.Frame(self, bg=BG)
        body.pack(fill="both", expand=True)
        self.status = label(body, "", 12, INK, True)
        self.status.pack(fill="x", pady=(4, 12))
        self.detail = label(body, "", fg=MUTED, wraplength=650, justify="left")
        self.detail.pack(fill="x", pady=4)
        self.port = label(body, "", fg=TEAL, bold=True)
        self.port.pack(fill="x", pady=4)

        actions = tk.Frame(body, bg=BG)
        actions.pack(fill="x", pady=18)
        button(actions, "撤销自动接入", lambda: self.profile_action("disable"))
        button(actions, "启用自动接入", lambda: self.profile_action("enable"), True)
        button(actions, "复制当前代理命令", self.copy_session)

        footer = tk.Frame(self, bg=BG)
        footer.pack(fill="x", pady=(10, 0))
        label(footer, "按需启用 PowerShell 5.1 / 7 的 profile，系统代理不变。", fg=MUTED).pack(side="left")
        self.update_button = tk.Button(
            footer, text=f"{VERSION} · 检查面板更新", command=self.check_panel_update,
            font=(FONT, 9), cursor="hand2", bg=BG, fg=TEAL, relief="flat", bd=0,
        )
        self.update_button.pack(side="right")
        self.after(100, self.refresh)

    def refresh(self):
        version = installed()
        self.port.config(text="")
        self.connection.config(text="未连接")
        if not version:
            self.status.config(text="助手未安装")
            self.detail.config(text="安装助手后，才能从 Clash 读取当前代理端口。")
            return
        state = helper_state()
        if state == "busy":
            self.status.config(text=f"助手 {version} · 会话已占用")
            self.detail.config(text="无法确认当前实例。请检查是否运行了其他副本或旧版助手。")
            return
        if state == "stopped":
            self.status.config(text=f"助手 {version} · 已停止")
            self.detail.config(text="请先启动 Clash Party 核心和 RouteMind 助手。")
            return
        self.status.config(text=f"助手 {version} · 运行中")
        try:
            port = shell_integration.fetch_active_port(timeout=0.25)
        except shell_integration.ShellIntegrationError as error:
            self.connection.config(text="端口暂不可用")
            self.detail.config(text=str(error))
            return
        self.connection.config(text="核心已连接")
        self.port.config(text=f"当前 PowerShell 代理：127.0.0.1:{port}")
        self.detail.config(text="复制命令可只为当前窗口设置代理；启用自动接入会写入用户 PowerShell profile。")

    def copy_session(self):
        try:
            if not installed() or helper_state() != 'live':
                raise shell_integration.ShellIntegrationError(
                    '未确认当前安装的助手正在运行。请刷新状态，在「助手管理」中检查安装和启动情况。'
                )
            port = shell_integration.fetch_active_port()
            script = shell_integration.session_script_for_port(port)
            self.clipboard_clear()
            self.clipboard_append(script)
            messagebox.showinfo("PowerShell 代理", "命令已复制，在 PowerShell 窗口粘贴执行即可。", parent=self)
        except (shell_integration.ShellIntegrationError, tk.TclError) as error:
            messagebox.showerror("复制失败", str(error), parent=self)

    def profile_action(self, action):
        try:
            result = shell_integration.enable() if action == "enable" else shell_integration.disable()
            messagebox.showinfo("PowerShell 代理配置", result, parent=self)
        except shell_integration.ShellIntegrationError as error:
            messagebox.showerror("PowerShell 代理配置失败", str(error), parent=self)

    def web_assistant(self):
        win = tk.Toplevel(self, bg=BG, padx=22, pady=18)
        win.title('网页助手 · Edge / Chrome')
        win.transient(self)
        win.resizable(False, False)
        width = min(win.winfo_screenwidth() - 100, win.winfo_pixels('390p'))
        label(win, 'Hugging Face · 独立 Edge 窗口', 13, TEAL, True).pack(fill='x', pady=(0, 4))
        label(win, '直达 Models 可跳过首页，沿用默认协议。从首页点击 Models 反复超时，'
                   '可试用兼容窗口。它会禁用 HTTP/2，首页可能更慢。',
              fg=MUTED, wraplength=width, justify='left').pack(fill='x', pady=3)
        label(win, '需要启动助手，无需扩展。仅影响新窗口，日常浏览器不变。',
              fg=MUTED, wraplength=width, justify='left').pack(fill='x', pady=3)
        controls = tk.Frame(win, bg=BG)
        controls.pack(fill='x', pady=(10, 0))
        button(controls, '直达 Models…', lambda: self.open_models_window(win, direct=True), True)
        button(controls, '用兼容窗口打开首页…', lambda: self.open_models_window(win, direct=False))

        label(win, '网页、图片与视频扩展', 13, TEAL, True).pack(fill='x', pady=(18, 4))
        for line in (
            '点击扩展查看耗时、重试图片或缓冲后续播。无需启动助手。',
            '1. 将扩展导出到长期保留的文件夹。',
            '2. 打开 edge://extensions 或 chrome://extensions。',
            '3. 开启开发者模式，点「加载解压缩的扩展」，选择该文件夹。',
            '只在点击时访问当前页。可在扩展管理页停用或移除。',
        ):
            label(win, line, fg=MUTED, wraplength=width, justify='left').pack(fill='x', pady=3)
        actions = tk.Frame(win, bg=BG)
        actions.pack(fill='x', pady=(10, 0))
        button(actions, '导出网页助手…', lambda: self.export_browser(win))
        button(actions, '关闭', win.destroy)
        win.grab_set()

    def open_models_window(self, win, *, direct: bool):
        mode = '跳过首页，使用 Edge 默认协议。' if direct else '在此进程禁用 HTTP/2，请在首页点击 Models。'
        if not messagebox.askokcancel(
            '打开独立 Edge 窗口',
            f'将通过助手当前的本地代理打开 {models_window.target(direct)}\n{mode}\n\n'
            '使用临时配置，请只浏览公开内容。此进程的所有标签页共用启动时的代理端口，'
            '不沿用日常登录状态。\n\n'
            '关闭该进程的全部窗口后，面板会尝试清理临时文件。提前退出面板可能留下文件。', parent=win,
        ):
            return
        try:
            if not installed() or helper_state() != 'live':
                raise shell_integration.ShellIntegrationError('请先在「助手管理」中确认助手已启动。')
            models_window.open_window(shell_integration.fetch_active_port(), direct=direct)
        except (shell_integration.ShellIntegrationError, OSError, ValueError) as error:
            messagebox.showerror('未能启动独立 Edge 窗口', str(error), parent=win)

    def export_browser(self, win):
        parent = filedialog.askdirectory(parent=win, title='选择保存网页助手的位置', mustexist=True)
        if not parent:
            return
        try:
            folder = export_web_extension(Path(parent))
        except FileExistsError:
            messagebox.showerror('未导出', '目标已存在。请选择其他位置，原文件已保留。', parent=win)
        except OSError as error:
            messagebox.showerror('导出失败', str(error), parent=win)
        else:
            messagebox.showinfo('已导出网页助手', f'在浏览器扩展管理页加载此文件夹：\n{folder}\n\n使用期间请保留此文件夹。', parent=win)

    def manage(self):
        if self.manager and self.manager.winfo_exists():
            self.manager.lift()
            return
        win = self.manager = tk.Toplevel(self, bg=BG, padx=22, pady=16)
        win.title("助手管理")
        win.transient(self)
        win.resizable(False, False)
        label(win, f"PowerShell 助手：{installed() or '未安装'}", 14, TEAL, True).pack(fill="x")
        label(win, "RouteMind 不再提供网络规则、DNS、测速、下载池、浏览器规则或 IDM 管理。",
              fg=MUTED, wraplength=560, justify="left").pack(fill="x", pady=10)
        label(win, "主面板顶部的「网页助手」可打开独立 Edge 窗口或导出扩展。",
              fg=MUTED, wraplength=560, justify="left").pack(fill="x", pady=(0, 12))
        line = tk.Frame(win, bg=BG)
        line.pack(fill="x", pady=5)
        button(line, "撤销自动接入", lambda: self.profile_action_from(win, "disable"))
        button(line, "启用自动接入", lambda: self.profile_action_from(win, "enable"), True)
        line2 = tk.Frame(win, bg=BG)
        line2.pack(fill="x", pady=5)
        button(line2, "复制当前代理命令", self.copy_session)
        button(line2, "打开状态日志", self.open_log)
        controls = tk.Frame(win, bg=BG)
        controls.pack(fill="x", pady=(18, 0))
        if not installed() or not helper_build_matches():
            button(controls, "安装/升级并启动", lambda: self.execute("--install"), True)
        elif helper_state() == "stopped":
            button(controls, "启动助手", lambda: self.execute("--install"), True)
        if (DATA / "routemind-helper.exe.previous").is_file():
            button(controls, "回退上一版本", lambda: self.execute("--rollback"))
        button(controls, "卸载助手", lambda: self.execute("--uninstall"))

    def profile_action_from(self, win, action):
        self.profile_action(action)
        if win.winfo_exists():
            win.lift()

    def open_log(self):
        path = DATA / "log.txt"
        try:
            path.parent.mkdir(parents=True, exist_ok=True)
            path.touch(exist_ok=True)
            os.startfile(path)
        except OSError as error:
            messagebox.showerror("打开失败", str(error), parent=self)

    def check_panel_update(self):
        self.update_button.config(state="disabled", text="检查中…")

        def worker():
            try:
                release = updater.latest(VERSION)
                error = None
            except Exception as exc:  # network, GitHub CLI, and malformed metadata
                release, error = None, exc
            self.after(0, lambda: self.finish_panel_update(release, error))

        threading.Thread(target=worker, daemon=True).start()

    def finish_panel_update(self, release, error):
        self.update_button.config(state="normal", text=f"{VERSION} · 检查面板更新")
        if error is not None:
            messagebox.showerror("检查更新失败", f"无法检查面板更新：{error}", parent=self)
            return
        if release is None:
            messagebox.showinfo("检查更新", f"当前面板 {VERSION}，暂无更高正式版本。", parent=self)
            return
        if not messagebox.askokcancel(
            "更新面板", f"下载并重启至 {release.tag}？\n后台 PowerShell 助手不会自动替换，可在助手管理中升级。", parent=self
        ):
            return
        self.update_button.config(state='disabled', text='下载并校验中…')
        self.protocol('WM_DELETE_WINDOW', self.bell)

        def worker():
            try:
                staged = updater.download(release, Path(sys.executable).parent)
            except Exception as exc:
                self.after(0, self.finish_download, release, None, exc)
            else:
                self.after(0, self.finish_download, release, staged, None)

        threading.Thread(target=worker, daemon=True).start()

    def finish_download(self, release, staged, error):
        try:
            if error is not None:
                raise error
            updater.restart(staged, release)
        except Exception as exc:
            self.protocol('WM_DELETE_WINDOW', self.destroy)
            self.update_button.config(state='normal', text=f'{VERSION} · 检查面板更新')
            messagebox.showerror('更新失败', f'面板更新未完成：{exc}', parent=self)
            return
        # Release the running one-file executable so the replacement can proceed.
        self.destroy()

    def execute(self, action):
        if action == "--uninstall" and not messagebox.askyesno(
            "卸载助手", "确定停止 PowerShell 助手并移除登录自启？不会修改 Clash、IDM 或 PowerShell profile。", parent=self
        ):
            return
        if not HELPER.exists():
            messagebox.showerror("缺少助手", "请运行打包好的 RouteMind.exe。", parent=self)
            return
        try:
            self.operation = subprocess.Popen([str(HELPER), action], env=dict(os.environ))
        except OSError as error:
            messagebox.showerror("启动失败", str(error), parent=self)
            return
        self.after(300, self.wait_operation)

    def wait_operation(self):
        if self.operation and self.operation.poll() is None:
            self.after(300, self.wait_operation)
        else:
            self.refresh()
            if self.manager and self.manager.winfo_exists():
                self.manager.destroy()
            self.manage()


if __name__ == "__main__":
    Panel().mainloop()
