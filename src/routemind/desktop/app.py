"""Local desktop preview. No background scheduling or route changes."""
import queue
import threading
from collections.abc import Callable
from typing import Any

from routemind.adapter.baseline import format_baseline, get_baseline
from routemind.adapter.client import ApiError, MihomoClient
from routemind.adapter.overview import format_overview, get_overview
from routemind.adapter.pipe import PipeError
from routemind.desktop import tasks
from routemind.diagnostics.selftest import check_environment, format_report
from routemind.probe.activity import ActivityError
from routemind.probe.guard import ProbeGuardError, active_probe
from routemind.probe.repeat import RepeatResult
from routemind.reporting import format_daily_coverage, format_history_pair, format_target_history
from routemind.store.local import (
    StoreError,
    clear_history,
    default_path,
    save_run,
    summarize_daily,
    summarize_node,
    summarize_pair,
    summarize_targets,
)
from routemind.terminal import safe_terminal_text


class GuiError(Exception):
    pass


def launch() -> int:
    try:
        import tkinter as tk
        from tkinter import messagebox, ttk
        root = tk.Tk()
    except (ImportError, RuntimeError) as exc:
        raise GuiError('无法启动桌面界面，请确认 Python 安装了 Tk 支持。') from exc
    except Exception as exc:
        raise GuiError('无法打开桌面界面，请确认图形桌面可用。') from exc

    root.title('RouteMind · 手动测量预览')
    root.geometry('760x700')
    root.minsize(660, 640)
    root.columnconfigure(0, weight=1)
    root.rowconfigure(0, weight=1)
    canvas = tk.Canvas(root, highlightthickness=0)
    vertical = ttk.Scrollbar(root, orient='vertical', command=canvas.yview)
    horizontal = ttk.Scrollbar(root, orient='horizontal', command=canvas.xview)
    canvas.configure(yscrollcommand=vertical.set, xscrollcommand=horizontal.set)
    canvas.grid(row=0, column=0, sticky='nsew')
    vertical.grid(row=0, column=1, sticky='ns')
    horizontal.grid(row=1, column=0, sticky='ew')
    frame = ttk.Frame(canvas, padding=24)
    frame_window = canvas.create_window((0, 0), window=frame, anchor='nw')

    def update_scrollregion(_event: object) -> None:
        canvas.configure(scrollregion=canvas.bbox('all'))

    def resize_content(event: Any) -> None:
        # Preserve natural widget widths at high DPI; the horizontal bar gives
        # access instead of clipping wide controls on smaller windows.
        canvas.itemconfigure(frame_window, width=max(event.width, frame.winfo_reqwidth()))

    def scroll_page(event: Any) -> None:
        # Text and combobox widgets keep their own native wheel handling.
        if event.widget.winfo_class() in ('Text', 'TCombobox', 'Listbox'):
            return
        if event.delta:
            canvas.yview_scroll(-1 if event.delta > 0 else 1, 'units')

    frame.bind('<Configure>', update_scrollregion)
    canvas.bind('<Configure>', resize_content)
    root.bind_all('<MouseWheel>', scroll_page, add='+')
    frame.columnconfigure(0, weight=1)
    frame.columnconfigure(1, weight=1)
    ttk.Label(frame, text='节点测量', font=('Segoe UI', 18, 'bold')).grid(
        row=0, column=0, columnspan=2, sticky='w')
    ttk.Label(frame, text='所有测量均手动启动，不会切换代理组。保存必须另行点击。',
              wraplength=690).grid(row=1, column=0, columnspan=2, sticky='w', pady=(8, 6))
    ttk.Label(frame, text='单节点 3 次、对照各 2 次；测前在内存读取连接信息判断是否忙碌，会产生少量代理流量。',
              wraplength=690).grid(row=2, column=0, columnspan=2, sticky='w')
    a_var, b_var = tk.StringVar(), tk.StringVar()
    ttk.Label(frame, text='节点 A（单节点测量及历史使用）').grid(row=3, column=0, sticky='w', pady=(20, 4))
    ttk.Label(frame, text='节点 B（仅对照使用）').grid(row=3, column=1, sticky='w', pady=(20, 4))
    select_a = ttk.Combobox(frame, textvariable=a_var, state='disabled')
    select_b = ttk.Combobox(frame, textvariable=b_var, state='disabled')
    select_a.grid(row=4, column=0, sticky='ew', padx=(0, 8))
    select_b.grid(row=4, column=1, sticky='ew', padx=(8, 0))
    target_map = {
        'Google 204（HTTP）': 'gstatic-http',
        'Google 204（HTTPS）': 'gstatic-https',
        'Cloudflare 204（HTTPS）': 'cloudflare-https',
    }
    target_var = tk.StringVar(value='Google 204（HTTP）')
    ttk.Label(frame, text='测量与历史目标（仅限内置地址）').grid(
        row=5, column=0, sticky='w', pady=(12, 4))
    target_selector = ttk.Combobox(frame, textvariable=target_var, values=list(target_map),
                                   state='readonly')
    target_selector.grid(row=5, column=1, sticky='ew', padx=(8, 0), pady=(12, 4))
    status = tk.StringVar(value='请先读取候选节点。')
    result = tk.StringVar(value='这里会显示测量或历史统计。')
    events: queue.Queue[tuple[str, Any]] = queue.Queue()
    busy = False
    candidates: list[str] = []  # Display labels, never used as raw controller names.
    candidate_names: dict[str, str] = {}
    stop = threading.Event()
    pending: tuple[str, RepeatResult] | None = None
    active_kind = ''
    last_selection = (a_var.get(), b_var.get(), target_var.get())

    actions = ttk.Frame(frame)
    actions.grid(row=6, column=0, columnspan=2, sticky='w', pady=(18, 4))
    load_button = ttk.Button(actions, text='读取节点')
    sample_button = ttk.Button(actions, text='测量节点 A', state='disabled')
    compare_button = ttk.Button(actions, text='对照 A 和 B', state='disabled')
    history_button = ttk.Button(actions, text='查看 A 的历史', state='disabled')
    for index, button in enumerate((load_button, sample_button, compare_button, history_button)):
        button.grid(row=0, column=index, padx=(0, 8), pady=(0, 8))
    save_button = ttk.Button(actions, text='保存本次 A 的结果', state='disabled')
    save_button.grid(row=1, column=0, columnspan=2, sticky='w', padx=(0, 8))
    cancel_button = ttk.Button(actions, text='取消测量', state='disabled')
    cancel_button.grid(row=1, column=2, sticky='w')
    overview_button = ttk.Button(actions, text='连接概况')
    overview_button.grid(row=1, column=3, sticky='w')
    clear_button = ttk.Button(actions, text='清空本地历史')
    clear_button.grid(row=2, column=0, columnspan=2, sticky='w', pady=(8, 0))
    check_button = ttk.Button(actions, text='检查环境')
    check_button.grid(row=2, column=2, columnspan=2, sticky='w', pady=(8, 0))
    matrix_button = ttk.Button(actions, text='多目标检查 A', state='disabled')
    matrix_button.grid(row=3, column=0, columnspan=2, sticky='w', pady=(8, 0))
    target_history_button = ttk.Button(actions, text='全部目标历史 A', state='disabled')
    target_history_button.grid(row=3, column=2, columnspan=2, sticky='w', pady=(8, 0))
    pair_history_button = ttk.Button(actions, text='历史并列 A/B', state='disabled')
    pair_history_button.grid(row=4, column=0, columnspan=2, sticky='w', pady=(8, 0))
    help_button = ttk.Button(actions, text='使用说明')
    help_button.grid(row=4, column=2, columnspan=2, sticky='w', pady=(8, 0))
    daily_button = ttk.Button(actions, text='每日记录 A', state='disabled')
    daily_button.grid(row=5, column=0, columnspan=2, sticky='w', pady=(8, 0))
    baseline_button = ttk.Button(actions, text='查看当前代理组')
    baseline_button.grid(row=5, column=2, columnspan=2, sticky='w', pady=(8, 0))
    ttk.Label(frame, textvariable=status, wraplength=690).grid(
        row=7, column=0, columnspan=2, sticky='w', pady=(12, 12))
    ttk.Separator(frame).grid(row=8, column=0, columnspan=2, sticky='ew')
    output_frame = ttk.Frame(frame)
    output_frame.grid(row=9, column=0, columnspan=2, sticky='nsew', pady=(12, 0))
    output_frame.columnconfigure(0, weight=1)
    output_frame.rowconfigure(0, weight=1)
    output = tk.Text(output_frame, wrap='word', height=5, font=('Segoe UI', 10),
                     state='disabled', relief='solid', borderwidth=1)
    scrollbar = ttk.Scrollbar(output_frame, orient='vertical', command=output.yview)
    output.configure(yscrollcommand=scrollbar.set)
    output.grid(row=0, column=0, sticky='nsew')
    scrollbar.grid(row=0, column=1, sticky='ns')

    def update_output(*_args: object) -> None:
        output.configure(state='normal')
        output.delete('1.0', 'end')
        output.insert('1.0', result.get())
        output.configure(state='disabled')
        output.yview_moveto(0)

    result.trace_add('write', update_output)
    update_output()
    ttk.Label(frame, text='结果可滚动查看。连接信息仅在内存中处理；保存时清理超过 30 天的记录。',
              wraplength=690).grid(row=10, column=0, columnspan=2, sticky='sw', pady=(12, 0))
    frame.rowconfigure(9, weight=1)

    def set_busy(value: bool) -> None:
        nonlocal busy
        busy = value
        load_button.configure(state='disabled' if value else 'normal')
        overview_button.configure(state='disabled' if value else 'normal')
        clear_button.configure(state='disabled' if value else 'normal')
        check_button.configure(state='disabled' if value else 'normal')
        help_button.configure(state='disabled' if value else 'normal')
        baseline_button.configure(state='disabled' if value else 'normal')
        sample_button.configure(state='normal' if not value and candidates else 'disabled')
        history_button.configure(state='normal' if not value and candidates else 'disabled')
        compare_button.configure(state='normal' if not value and len(candidates) >= 2 else 'disabled')
        matrix_button.configure(state='normal' if not value and candidates else 'disabled')
        target_history_button.configure(state='normal' if not value and candidates else 'disabled')
        pair_history_button.configure(state='normal' if not value and len(candidates) >= 2 else 'disabled')
        daily_button.configure(state='normal' if not value and candidates else 'disabled')
        save_button.configure(state='normal' if not value and pending else 'disabled')
        cancel_button.configure(state='normal' if value and active_kind in ('sample', 'compare', 'matrix')
                                else 'disabled')
        state = 'readonly' if not value and candidates else 'disabled'
        select_a.configure(state=state)
        select_b.configure(state=state)
        target_selector.configure(state='disabled' if value else 'readonly')

    def start(kind: str, operation: Callable[[], Any]) -> None:
        nonlocal active_kind, pending
        if busy:
            return
        if (kind not in ('save', 'clear') and pending is not None and
                not messagebox.askyesno(
                    '确认丢弃未保存结果', '继续此操作会丢弃本次尚未保存的测量。确定继续吗？', parent=root)):
            return
        if kind != 'save':
            pending = None
        stop.clear()
        active_kind = kind
        set_busy(True)
        status.set({'inventory': '读取节点中…', 'sample': '正在测量，请稍候…',
                    'compare': '正在对照，请稍候…', 'history': '读取本地历史中…',
                    'save': '保存本地汇总中…', 'overview': '读取一次连接概况中…',
                    'clear': '清空本地历史中…', 'check': '正在只读检查环境…',
                    'matrix': '正在逐一检查三个目标，约半分钟以上…',
                    'target_history': '读取各目标的本地历史中…',
                    'pair_history': '读取两节点的本地历史中…',
                    'daily_history': '读取每日本地记录中…',
                    'baseline': '只读获取当前代理组快照…'}[kind])
        if kind != 'save':
            result.set('操作进行中，完成后显示结果。')

        def worker() -> None:
            try:
                if kind in ('sample', 'compare', 'matrix'):
                    with active_probe():
                        data = operation()
                else:
                    data = operation()
                events.put(('cancelled', None) if stop.is_set() and kind in ('sample', 'compare', 'matrix')
                           else (kind, data))
            except tasks.Cancelled:
                events.put(('cancelled', None))
            except (ActivityError, ApiError, PipeError, ProbeGuardError, StoreError, ValueError) as exc:
                events.put(('error', str(exc)))
            except Exception:  # noqa: BLE001 - keep UI responsive without leaking errors
                events.put(('error', '操作失败，请确认 Clash Party 和本地数据状态。'))
        threading.Thread(target=worker, daemon=True).start()

    def help_info() -> None:
        messagebox.showinfo(
            'RouteMind 使用说明',
            '1. 先打开 Clash Party，再点「读取节点」，选择节点 A。\n'
            '2. 点「测量节点 A」进行三次小流量测试，可能需要半分钟或更久。\n'
            '   完成后可选「保存本次 A 的结果」；不点就不会保存。\n'
            '3. 选择不同的节点 B 后，可手动「对照 A 和 B」。\n'
            '   「多目标检查 A」会分别访问三个地址，启动前会再次确认。\n'
            '4. 历史按钮只查看已经保存的记录，不发起测速。\n'
            '5. 「检查环境」和「连接概况」会临时读取内核信息，不会测速。\n\n'
            '测速会产生少量网络流量；网络忙碌或检查失败时会停止。\n'
            '程序不会自动测速或切换代理组。不要分享节点名称或本地数据库。', parent=root)

    def load() -> None:
        start('inventory', lambda: tasks.candidate_names(MihomoClient()))

    def baseline() -> None:
        confirmed = messagebox.askyesno(
            '查看当前代理组',
            '将读取一次内核代理列表，在本窗口显示代理组名称和内核上报的当前项。\n'
            '这些名称可能敏感，请勿分享截图；不会测速、保存或切换。继续吗？', parent=root)
        if confirmed:
            start('baseline', lambda: get_baseline(MihomoClient()))

    def check() -> None:
        start('check', lambda: check_environment(MihomoClient()))

    def overview() -> None:
        start('overview', lambda: get_overview(MihomoClient()))

    def report_progress(current: int, total: int) -> None:
        events.put(('progress', (current, total)))

    def sample() -> None:
        name = candidate_names.get(a_var.get())
        if name is None:
            status.set('请选择候选节点 A。')
            return
        label = target_var.get()
        if label not in target_map:
            status.set('请选择内置测试目标。')
            return
        start('sample', lambda: (name, tasks.sample(MihomoClient(), name, stop, target_map[label],
                                                    progress=report_progress)))

    def compare() -> None:
        a, b = candidate_names.get(a_var.get()), candidate_names.get(b_var.get())
        if a is None or b is None or a == b:
            status.set('请选择两个不同的候选节点。')
            return
        label = target_var.get()
        if label not in target_map:
            status.set('请选择内置测试目标。')
            return
        start('compare', lambda: (label, tasks.compare(MihomoClient(), a, b, stop, target_map[label],
                                                      progress=report_progress)))

    def matrix() -> None:
        name = candidate_names.get(a_var.get())
        if name is None:
            status.set('请选择候选节点 A。')
            return
        confirmed = messagebox.askyesno(
            '确认多目标检查',
            '将通过节点 A 访问 Google HTTP、Google HTTPS 和 Cloudflare HTTPS，'
            '每个地址各两次，约半分钟以上，会产生少量代理流量。\n'
            '测速前会在内存读取连接信息以判断流量是否忙碌。\n'
            '本次不切换代理组，也不保存结果。继续吗？', parent=root)
        if confirmed:
            start('matrix', lambda: tasks.matrix(MihomoClient(), name, stop, progress=report_progress))

    def history() -> None:
        name = candidate_names.get(a_var.get())
        if name is None:
            status.set('请选择候选节点 A。')
            return
        label = target_var.get()
        if label not in target_map:
            status.set('请选择内置测试目标。')
            return
        start('history', lambda: (label, summarize_node(default_path(), name, target=target_map[label])))

    def daily_history() -> None:
        name = candidate_names.get(a_var.get())
        label = target_var.get()
        if name is None or label not in target_map:
            status.set('请选择候选节点 A 和内置测试目标。')
            return
        start('daily_history', lambda: (label, summarize_daily(default_path(), name, target=target_map[label])))

    def target_history() -> None:
        name = candidate_names.get(a_var.get())
        if name is None:
            status.set('请选择候选节点 A。')
            return
        start('target_history', lambda: summarize_targets(default_path(), name))

    def pair_history() -> None:
        a, b = candidate_names.get(a_var.get()), candidate_names.get(b_var.get())
        label = target_var.get()
        if a is None or b is None or a == b:
            status.set('请选择两个不同的候选节点。')
            return
        if label not in target_map:
            status.set('请选择内置测试目标。')
            return
        start('pair_history', lambda: (label, summarize_pair(default_path(), a, b, target=target_map[label])))

    def save() -> None:
        if pending is None:
            return
        name, sample_result = pending
        start('save', lambda: save_run(default_path(), name, sample_result))

    def clear() -> None:
        confirmed = messagebox.askyesno(
            '确认清空本地历史',
            '将删除所有节点和目标的单节点本地测量记录，无法在程序内撤销。\n影子实验记录位于独立数据库，此处不会清除。\n'
            '伪名密钥会保留；磁盘残留和备份可能仍存在。其他程序仍可能再次保存。\n'
            '当前未保存的结果也将清除。确定继续吗？', parent=root)
        if confirmed:
            start('clear', lambda: clear_history(default_path()))

    def cancel() -> None:
        if busy and active_kind in ('sample', 'compare', 'matrix'):
            stop.set()
            cancel_button.configure(state='disabled')
            status.set('已请求取消：正在等待当前请求结束，不会再开始下一次。')

    def close_window() -> None:
        if busy:
            if active_kind in ('sample', 'compare', 'matrix'):
                cancel()
                status.set('已请求取消，请等待当前请求结束后再关闭窗口。')
            else:
                status.set('操作尚未完成，请稍候再关闭窗口。')
            return
        if pending is not None and not messagebox.askyesno(
                '关闭窗口', '本次测量尚未保存，关闭后结果将丢失。确定关闭吗？', parent=root):
            return
        root.destroy()

    def poll() -> None:
        nonlocal candidates, candidate_names, pending, last_selection
        try:
            while True:
                kind, data = events.get_nowait()
                if kind == 'progress':
                    if busy and active_kind in ('sample', 'compare', 'matrix') and not stop.is_set():
                        status.set(f'准备第 {data[0]}/{data[1]} 次请求；这不代表已经成功。')
                    continue
                if stop.is_set() and active_kind in ('sample', 'compare', 'matrix'):
                    kind = 'cancelled'
                if kind == 'inventory':
                    candidate_names = {safe_terminal_text(name): name for name in data if name}
                    candidates = list(candidate_names)
                    select_a.configure(values=candidates)
                    select_b.configure(values=candidates)
                    a_var.set(candidates[0] if candidates else '')
                    b_var.set(candidates[1] if len(candidates) > 1 else '')
                    last_selection = (a_var.get(), b_var.get(), target_var.get())
                    status.set(f'找到 {len(candidates)} 个候选节点。')
                    result.set('请选择操作；候选按类型初筛，不是安全认证。')
                elif kind == 'sample':
                    pending = data
                    result.set(f'测量目标：{target_var.get()}\n' + tasks.format_sample(data[1]))
                    status.set('测量完成。可选择保存本次节点 A 的汇总。')
                elif kind == 'compare':
                    result.set(f'对照目标：{data[0]}\n' + tasks.format_comparison(data[1]))
                    status.set('对照完成；结果仅保留在本窗口。')
                elif kind == 'check':
                    result.set(format_report(data))
                    status.set('检查完成；未自动测速或保存诊断。')
                elif kind == 'baseline':
                    result.set(format_baseline(data, show_names=True))
                    status.set('已读取一次代理组快照；未测速或切换。')
                elif kind == 'overview':
                    result.set(format_overview(data))
                    status.set('本次连接概况已读取；不保存原始连接信息。')
                elif kind == 'matrix':
                    result.set(tasks.format_matrix(data))
                    status.set('多目标检查完成；结果仅保留在本窗口。')
                elif kind == 'pair_history':
                    result.set(format_history_pair(data[1], data[0]))
                    status.set('本地历史已并列显示；未发起测速。')
                elif kind == 'daily_history':
                    result.set(format_daily_coverage(data[1], data[0]))
                    status.set('每日记录已读取；未发起测速。')
                elif kind == 'target_history':
                    result.set(format_target_history(data, 7))
                    status.set('本地目标历史已读取；未发起测速。')
                elif kind == 'history':
                    result.set(f'历史目标：{data[0]}\n' + tasks.format_summary(data[1]))
                    status.set('本地统计读取完成。')
                elif kind == 'clear':
                    status.set(f'已删除 {data} 条本地测量记录。')
                    result.set('单节点历史已清空；影子实验记录未删除，磁盘残留或备份可能仍存在。')
                elif kind == 'save':
                    pending = None
                    status.set('已保存本次汇总到本机。')
                elif kind == 'cancelled':
                    status.set('已取消；不显示或保存部分结果。')
                    result.set('没有完整结果。')
                else:
                    status.set(f'操作未完成：{data}')
                    if active_kind != 'save':
                        result.set('没有完整结果。')
                set_busy(False)
        except queue.Empty:
            pass
        root.after(100, poll)

    def selection_changed(_event: object) -> None:
        nonlocal pending, last_selection
        if busy:
            return
        selection = (a_var.get(), b_var.get(), target_var.get())
        if selection == last_selection:
            return
        if pending is not None and not messagebox.askyesno(
                '确认丢弃未保存结果', '更改选择会丢弃本次尚未保存的测量。确定更改吗？', parent=root):
            a_var.set(last_selection[0])
            b_var.set(last_selection[1])
            target_var.set(last_selection[2])
            status.set('已保留未保存的测量和原来的选择。')
            return
        pending = None
        last_selection = selection
        result.set('节点或目标已改变，请重新测量或查看历史。')
        set_busy(False)

    select_a.bind('<<ComboboxSelected>>', selection_changed)
    select_b.bind('<<ComboboxSelected>>', selection_changed)
    target_selector.bind('<<ComboboxSelected>>', selection_changed)
    load_button.configure(command=load)
    overview_button.configure(command=overview)
    baseline_button.configure(command=baseline)
    check_button.configure(command=check)
    help_button.configure(command=help_info)
    clear_button.configure(command=clear)
    sample_button.configure(command=sample)
    compare_button.configure(command=compare)
    matrix_button.configure(command=matrix)
    history_button.configure(command=history)
    target_history_button.configure(command=target_history)
    pair_history_button.configure(command=pair_history)
    daily_button.configure(command=daily_history)
    save_button.configure(command=save)
    cancel_button.configure(command=cancel)
    root.protocol('WM_DELETE_WINDOW', close_window)
    root.after(100, poll)
    root.mainloop()
    return 0
