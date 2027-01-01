"""Manage the PowerShell session proxy and Mihomo routing through the local helper."""

from __future__ import annotations

import ctypes
import hashlib
import os
from pathlib import Path
import subprocess
import threading
import tkinter as tk
from tkinter import messagebox

import shell_integration


DATA = Path(os.environ.get("LOCALAPPDATA", Path.home() / "AppData/Local")) / "RouteMind"
HELPER = Path(__file__).with_name("routemind-helper.exe")
INSTALLED = DATA / HELPER.name
VERSION = "26.13"
BG, INK, MUTED, TEAL = "#f3f6fa", "#142c43", "#536980", "#006f68"
FONT = "Microsoft YaHei UI"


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


def strategy_summary(status):
    if status.get("failure"):
        if "请重新启用" in status["failure"]:
            return "Mihomo 策略已丢失 · 请点击「启用自动接入」重新应用"
        return f"Mihomo 策略异常 · {status['failure']}"
    if status.get("applied") is False:
        return "Mihomo 网页和 IDM 策略未启用"
    if status.get("applied") is not True:
        return "Mihomo 策略状态未知"

    nodes = []
    for key, name in (("web", "网页"), ("idm", "IDM")):
        group = status.get(key)
        if not isinstance(group, dict):
            return "Mihomo 策略状态未知"
        current = group.get("failure") or group.get("current") or "节点未知"
        nodes.append(f"{name}：{current}")
    return "Mihomo 策略已启用 · " + "  ".join(nodes)


class Panel(tk.Tk):
    def __init__(self):
        super().__init__()
        self.title(f"RouteMind {VERSION}")
        self.configure(bg=BG, padx=20, pady=16)
        self.manager = None

        top = tk.Frame(self, bg=BG)
        top.pack(fill="x")
        self.status = label(top, "检测中…", 12, INK, True)
        self.status.pack(side="left")
        self.connection = label(top, fg=MUTED)
        self.connection.pack(side="left", padx=12)
        refresh = button(top, "立即刷新", self.refresh)
        manage = button(top, "助手管理", self.manage)

        body = tk.Frame(self, bg="white", padx=16, pady=12)
        body.pack(fill="x", pady=14)
        self.port = label(body, fg=TEAL, bold=True)
        self.strategy = label(body, wraplength=540, justify="left")
        self.detail = label(body, fg=MUTED, wraplength=540, justify="left")
        self.detail.pack(fill="x")

        actions = tk.Frame(self, bg=BG)
        actions.pack(fill="x")
        self.disable = button(actions, "撤销自动接入", lambda: self.profile_action("disable"))
        self.enable = button(actions, "启用自动接入", lambda: self.profile_action("enable"), True)
        self.copy = button(actions, "复制当前代理命令", self.copy_session)
        self.controls = (refresh, manage, self.copy, self.enable, self.disable)
        self.after_idle(self.refresh)

    def refresh(self):
        version = installed()
        self.port.pack_forget()
        self.strategy.pack_forget()
        self.port.config(text="")
        self.strategy.config(text="")
        self.connection.config(text="未连接")
        self.copy.config(state="disabled")
        self.enable.config(state="disabled")
        self.disable.config(state="disabled")
        if not version:
            self.status.config(text="助手未安装")
            self.detail.config(text="请在「助手管理」中安装并启动助手。")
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
        self.disable.config(state="normal")
        try:
            port = shell_integration.fetch_active_port(timeout=0.25)
        except shell_integration.ShellIntegrationError as error:
            self.connection.config(text="端口暂不可用")
            self.detail.config(text=str(error))
            return
        self.connection.config(text="核心已连接")
        self.copy.config(state="normal")
        self.enable.config(state="normal")
        self.port.config(text=f"当前 PowerShell 代理：127.0.0.1:{port}")
        self.port.pack(fill="x", before=self.detail)
        try:
            summary = strategy_summary(shell_integration.strategy_status(timeout=1.0))
        except shell_integration.ShellIntegrationError:
            summary = "Mihomo 策略状态暂不可用，请刷新或在「助手管理」中检查版本。"
        self.strategy.config(text=summary)
        self.strategy.pack(fill="x", pady=6, before=self.detail)
        self.detail.config(
            text="复制命令仅作用于当前窗口。自动接入会写入 PowerShell 5.1 / 7 profile，"
                 "并在 Mihomo 中启用国内直连和网页、IDM 分流。"
        )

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
        if not installed() or helper_state() != "live":
            self.refresh()
            messagebox.showerror("自动接入", "请先在「助手管理」中启动当前助手。", parent=self)
            return
        if action == "enable":
            self.run_operation(shell_integration.enable, "正在探测节点并启用自动接入…")
        else:
            self.run_operation(shell_integration.disable, "正在恢复原策略并撤销自动接入…")

    def manage(self):
        if self.manager and self.manager.winfo_exists():
            self.manager.lift()
            return
        win = self.manager = tk.Toplevel(self, bg=BG, padx=20, pady=16)
        win.title("助手管理")
        win.transient(self)
        win.resizable(False, False)
        version = installed()
        label(win, f"当前助手：{version or '未安装'}", 12, TEAL, True).pack(fill="x")
        controls = tk.Frame(win, bg=BG)
        controls.pack(fill="x", pady=(12, 0))
        if not version or not helper_build_matches():
            label(win, "安装或升级会启用助手登录自启。", fg=MUTED).pack(fill="x", pady=(8, 0))
            button(controls, "安装/升级并启动", lambda: self.execute("--install"), True)
        elif helper_state() == "stopped":
            button(controls, "启动助手", lambda: self.execute("--install"), True)
        if (DATA / "routemind-helper.exe.previous").is_file():
            button(controls, "回退上一版本", lambda: self.execute("--rollback"))
        if version:
            button(controls, "卸载助手", lambda: self.execute("--uninstall"))
        win.grab_set()

    def execute(self, action):
        if action == "--uninstall" and not messagebox.askyesno(
            "卸载助手", "卸载会停止助手并移除登录自启。如需恢复原策略和 profile，请先撤销自动接入。继续卸载？",
            parent=self.manager,
        ):
            return
        if not HELPER.is_file():
            messagebox.showerror("缺少助手", "请运行打包好的 RouteMind.exe。", parent=self.manager)
            return
        self.manager.destroy()
        self.run_operation(lambda: subprocess.run([str(HELPER), action], check=True), "正在处理助手…")

    def run_operation(self, task, progress):
        # Health checks can take much longer than a Tk event. Keep the UI responsive
        # and serialize changes until the helper and profile rollback work is done.
        for control in self.controls:
            control.config(state="disabled")
        self.protocol("WM_DELETE_WINDOW", self.bell)
        self.strategy.pack_forget()
        self.detail.config(text=progress)

        def worker():
            try:
                result = task()
            except Exception as error:
                self.after(0, self.finish_operation, None, error)
            else:
                self.after(0, self.finish_operation, result, None)

        threading.Thread(target=worker, daemon=True).start()

    def finish_operation(self, result, error):
        self.protocol("WM_DELETE_WINDOW", self.destroy)
        for control in self.controls:
            control.config(state="normal")
        self.refresh()
        if error is not None:
            messagebox.showerror("操作失败", str(error), parent=self)
        elif isinstance(result, str):
            messagebox.showinfo("自动接入", result, parent=self)


if __name__ == "__main__":
    Panel().mainloop()
