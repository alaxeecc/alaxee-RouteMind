"""Small local desktop preview. No background scheduling or route changes."""
import queue
import threading
from collections.abc import Callable
from typing import Any

from routemind.adapter.client import ApiError, MihomoClient
from routemind.adapter.pipe import PipeError
from routemind.desktop import tasks


class GuiError(Exception):
    pass


def launch() -> int:
    # Delay importing Tk until explicitly requested; headless CLI remains usable.
    try:
        import tkinter as tk
        from tkinter import ttk
        root = tk.Tk()
    except (ImportError, RuntimeError) as exc:
        raise GuiError('无法启动桌面界面，请确认 Python 安装了 Tk 支持。') from exc
    except Exception as exc:
        # Tk raises TclError on machines with no display; do not leak environment paths.
        raise GuiError('无法打开桌面界面，请确认图形桌面可用。') from exc

    root.title('RouteMind · 只读预览')
    root.geometry('720x500')
    root.minsize(610, 460)
    root.columnconfigure(0, weight=1)
    root.rowconfigure(0, weight=1)
    frame = ttk.Frame(root, padding=24)
    frame.grid(row=0, column=0, sticky='nsew')
    frame.columnconfigure(0, weight=1)
    frame.columnconfigure(1, weight=1)
    ttk.Label(frame, text='节点对照', font=('Segoe UI', 18, 'bold')).grid(
        row=0, column=0, columnspan=2, sticky='w')
    ttk.Label(frame, text='手动比较两个节点；不会切换代理组，也不会自动保存。',
              wraplength=650).grid(row=1, column=0, columnspan=2, sticky='w', pady=(8, 6))
    ttk.Label(frame, text='每个节点测 2 次，测试间隔 5 秒；会产生少量代理流量。',
              wraplength=650).grid(row=2, column=0, columnspan=2, sticky='w')

    a_var, b_var = tk.StringVar(), tk.StringVar()
    ttk.Label(frame, text='节点 A').grid(row=3, column=0, sticky='w', pady=(20, 4))
    ttk.Label(frame, text='节点 B').grid(row=3, column=1, sticky='w', pady=(20, 4))
    select_a = ttk.Combobox(frame, textvariable=a_var, state='disabled')
    select_b = ttk.Combobox(frame, textvariable=b_var, state='disabled')
    select_a.grid(row=4, column=0, sticky='ew', padx=(0, 8))
    select_b.grid(row=4, column=1, sticky='ew', padx=(8, 0))
    status = tk.StringVar(value='请先读取候选节点。')
    result = tk.StringVar(value='这里会显示本次测量结果。')
    events: queue.Queue[tuple[str, Any]] = queue.Queue()
    busy = False
    candidates: list[str] = []

    actions = ttk.Frame(frame)
    actions.grid(row=5, column=0, columnspan=2, sticky='w', pady=(18, 12))
    load_button = ttk.Button(actions, text='读取候选节点')
    load_button.grid(row=0, column=0, padx=(0, 10))
    compare_button = ttk.Button(actions, text='开始对照', state='disabled')
    compare_button.grid(row=0, column=1)
    ttk.Label(frame, textvariable=status, wraplength=650).grid(
        row=6, column=0, columnspan=2, sticky='w', pady=(0, 12))
    ttk.Separator(frame).grid(row=7, column=0, columnspan=2, sticky='ew')
    ttk.Label(frame, textvariable=result, wraplength=650, justify='left').grid(
        row=8, column=0, columnspan=2, sticky='nw', pady=(16, 0))
    ttk.Label(frame, text='候选按类型初筛；未知类型和本地入口不自动测速。',
              wraplength=650).grid(row=9, column=0, columnspan=2, sticky='sw', pady=(24, 0))
    frame.rowconfigure(9, weight=1)

    def set_busy(value: bool) -> None:
        nonlocal busy
        busy = value
        load_button.configure(state='disabled' if value else 'normal')
        compare_button.configure(state='normal' if not value and len(candidates) >= 2 else 'disabled')
        combobox_state = 'readonly' if not value and candidates else 'disabled'
        select_a.configure(state=combobox_state)
        select_b.configure(state=combobox_state)

    def start(kind: str, operation: Callable[[], Any]) -> None:
        if busy:
            return
        set_busy(True)
        status.set('读取节点中…' if kind == 'inventory' else '正在测量，请稍候…')
        if kind == 'inventory':
            result.set('读取后请选择节点，之前的结果已清除。')
        if kind == 'compare':
            result.set('测量进行中，完成后显示结果。')

        def worker() -> None:
            try:
                events.put((kind, operation()))
            except (ApiError, PipeError, ValueError) as exc:
                events.put(('error', str(exc)))
            except Exception:  # noqa: BLE001 - keep UI responsive without leaking errors
                events.put(('error', '操作失败，请确认 Clash Party 运行正常。'))
        threading.Thread(target=worker, daemon=True).start()

    def load() -> None:
        start('inventory', lambda: tasks.candidate_names(MihomoClient()))

    def compare() -> None:
        a, b = a_var.get(), b_var.get()
        if a not in candidates or b not in candidates or a == b:
            status.set('请选择两个不同的候选节点。')
            return
        start('compare', lambda: tasks.compare(MihomoClient(), a, b))

    def poll() -> None:
        nonlocal candidates
        try:
            while True:
                kind, data = events.get_nowait()
                if kind == 'inventory':
                    candidates = data
                    select_a.configure(values=candidates)
                    select_b.configure(values=candidates)
                    a_var.set(candidates[0] if candidates else '')
                    b_var.set(candidates[1] if len(candidates) > 1 else '')
                    status.set(f'找到 {len(candidates)} 个候选节点。' if len(candidates) >= 2
                               else f'找到 {len(candidates)} 个候选节点；对照至少需要两个。')
                elif kind == 'compare':
                    result.set(tasks.format_comparison(data))
                    status.set('对照完成；结果仅保留在本窗口。')
                else:
                    status.set(f'操作未完成：{data}')
                    result.set('没有完整结果。')
                set_busy(False)
        except queue.Empty:
            pass
        root.after(100, poll)

    def selection_changed(_event: object) -> None:
        result.set('节点选择已改变，请重新测量。')

    select_a.bind('<<ComboboxSelected>>', selection_changed)
    select_b.bind('<<ComboboxSelected>>', selection_changed)
    load_button.configure(command=load)
    compare_button.configure(command=compare)
    root.after(100, poll)
    root.mainloop()
    return 0
