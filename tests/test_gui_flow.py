"""Exercise Tk orchestration with fake widgets; not a Windows visual/integration test."""
import sys
from contextlib import nullcontext
from types import SimpleNamespace
from unittest.mock import Mock

import pytest

from routemind.desktop import app
from routemind.probe.repeat import RepeatResult


class FakeVar:
    def __init__(self, value=''):
        self.value = value
        self.callbacks = []

    def get(self):
        return self.value

    def set(self, value):
        self.value = value
        for callback in self.callbacks:
            callback('', '', 'write')

    def trace_add(self, mode, callback):
        assert mode == 'write'
        self.callbacks.append(callback)


class FakeWidget:
    def __init__(self, registry, kind, *args, **kwargs):
        self.kind = kind
        self.config = dict(kwargs)
        self.bindings = {}
        self.text = ''
        if kind == 'Text':
            registry['output'] = self
        if kind == 'Canvas':
            registry['canvas'] = self
        if kind == 'Button':
            registry[kwargs['text']] = self
        if kind == 'Combobox':
            registry.setdefault('combos', []).append(self)
        if kind == 'Label' and 'textvariable' in kwargs:
            registry.setdefault('text_labels', []).append(self)

    def grid(self, **kwargs):
        pass

    def columnconfigure(self, *args, **kwargs):
        pass

    def rowconfigure(self, *args, **kwargs):
        pass

    def configure(self, **kwargs):
        self.config.update(kwargs)

    def delete(self, *args):
        self.text = ''

    def insert(self, index, text):
        self.text = text

    def get(self, *args):
        return self.text

    def yview(self, *args):
        pass

    def yview_moveto(self, *args):
        pass

    def xview(self, *args):
        pass

    def yview_scroll(self, *args):
        pass

    def bbox(self, *args):
        return (0, 0, 100, 100)

    def itemconfigure(self, *args, **kwargs):
        pass

    def create_window(self, *args, **kwargs):
        return 1

    def winfo_reqwidth(self):
        return 100

    def set(self, *args):
        pass

    def bind(self, event, callback):
        self.bindings[event] = callback

    def invoke(self):
        assert self.config.get('state') != 'disabled'
        self.config['command']()


class FakeRoot:
    def __init__(self, scenario):
        self.scheduled = []
        self.scenario = scenario
        self.protocols = {}
        self.destroyed = False

    def title(self, *args):
        pass

    def geometry(self, *args):
        pass

    def minsize(self, *args):
        pass

    def columnconfigure(self, *args, **kwargs):
        pass

    def rowconfigure(self, *args, **kwargs):
        pass

    def after(self, _delay, callback):
        self.scheduled.append(callback)

    def tick(self):
        self.scheduled.pop(0)()

    def bind_all(self, name, callback, add=None):
        self.protocols[name] = callback

    def protocol(self, name, callback):
        self.protocols[name] = callback

    def destroy(self):
        self.destroyed = True

    def mainloop(self):
        self.scenario(self)


class ImmediateThread:
    def __init__(self, target, daemon):
        self.target = target
        assert daemon

    def start(self):
        self.target()


def prepare(monkeypatch, scenario):
    registry = {}
    root = FakeRoot(lambda r: scenario(r, registry))
    ttk = SimpleNamespace(**{kind: (lambda *a, _kind=kind, **kw: FakeWidget(registry, _kind, *a, **kw))
                             for kind in ('Frame', 'Label', 'Combobox', 'Button', 'Separator', 'Scrollbar')})
    tk = SimpleNamespace(Tk=lambda: root, StringVar=FakeVar, ttk=ttk,
                         Text=lambda *a, **kw: FakeWidget(registry, 'Text', *a, **kw),
                         Canvas=lambda *a, **kw: FakeWidget(registry, 'Canvas', *a, **kw),
                         messagebox=SimpleNamespace(askyesno=lambda *a, **kw: registry.get('confirm', False),
                                                    showinfo=lambda *a, **kw: registry.setdefault(
                                                        'help_calls', []).append((a, kw))))
    monkeypatch.setitem(sys.modules, 'tkinter', tk)
    monkeypatch.setattr(app.threading, 'Thread', ImmediateThread)
    monkeypatch.setattr(app, 'active_probe', nullcontext)
    monkeypatch.setattr(app, 'MihomoClient', Mock())
    return registry


def test_gui_sample_requires_separate_save_and_clears_on_selection(monkeypatch):
    saved = Mock()
    measured = Mock(return_value=RepeatResult((10, 20, 30), 0))
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'sample', measured)
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        measured.assert_not_called()
        saved.assert_not_called()
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        saved.assert_not_called()
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        saved.assert_called_once_with('local-db', 'a', RepeatResult((10, 20, 30), 0))
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'
        buttons['测量节点 A'].invoke()
        root.tick()
        buttons['confirm'] = True
        buttons['combos'][0].config['textvariable'].set('b')
        buttons['combos'][0].bindings['<<ComboboxSelected>>'](None)
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'
        assert saved.call_count == 1

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_cancel_discards_queued_result_without_saving(monkeypatch):
    saved = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((1, 2, 3), 0))
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        buttons['取消测量'].invoke()
        root.tick()
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'
        saved.assert_not_called()

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_failed_save_preserves_result_for_retry(monkeypatch):
    from routemind.store.local import StoreError

    saved = Mock(side_effect=[StoreError('保存失败'), None])
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((1, 2, 3), 0))
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        assert saved.call_count == 2
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_selection_of_target_clears_stale_results(monkeypatch):
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((1, 2, 3), 0))

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        buttons['confirm'] = True
        buttons['combos'][2].config['textvariable'].set('Cloudflare 204（HTTPS）')
        buttons['combos'][2].bindings['<<ComboboxSelected>>'](None)
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_target_propagates_to_sample_save_and_history(monkeypatch):
    from routemind.probe.targets import TARGETS
    from routemind.store.local import NodeSummary

    saved = Mock()
    result = RepeatResult((1, 2, 3), 0, TARGETS['cloudflare-https'])
    measured = Mock(return_value=result)
    summary = Mock(return_value=NodeSummary(7, 0, 0, 0, 0, None, None))
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'sample', measured)
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'save_run', saved)
    monkeypatch.setattr(app, 'summarize_node', summary)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['combos'][2].config['textvariable'].set('Cloudflare 204（HTTPS）')
        buttons['combos'][2].bindings['<<ComboboxSelected>>'](None)
        buttons['测量节点 A'].invoke()
        root.tick()
        assert measured.call_args.args[3] == 'cloudflare-https'
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        saved.assert_called_once_with('local-db', 'a', result)
        buttons['查看 A 的历史'].invoke()
        root.tick()
        summary.assert_called_once_with('local-db', 'a', target='cloudflare-https')

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_overview_is_explicit_and_displays_only_aggregates(monkeypatch):
    client = Mock()
    client.connections.return_value = {
        'connections': [{'metadata': {'host': 'private.invalid'}}], 'downloadTotal': 1024,
    }
    save = Mock()
    monkeypatch.setattr(app, 'save_run', save)

    def scenario(root, buttons):
        client.connections.assert_not_called()
        buttons['连接概况'].invoke()
        root.tick()
        client.connections.assert_called_once()
        texts = [w.config['textvariable'].get() for w in buttons['text_labels']] + [buttons['output'].get()]
        assert any('当前连接数：1' in text for text in texts)
        assert all('private.invalid' not in text for text in texts)
        save.assert_not_called()

    prepare(monkeypatch, scenario)
    monkeypatch.setattr(app, 'MihomoClient', lambda: client)
    assert app.launch() == 0


def test_gui_clear_history_requires_confirmation(monkeypatch):
    clear = Mock(return_value=2)
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'clear_history', clear)

    def scenario(root, buttons):
        buttons['清空本地历史'].invoke()
        clear.assert_not_called()
        buttons['confirm'] = True
        buttons['清空本地历史'].invoke()
        root.tick()
        clear.assert_called_once_with('local-db')
        texts = [w.config['textvariable'].get() for w in buttons['text_labels']] + [buttons['output'].get()]
        assert any('2 条' in text for text in texts)
        assert any('备份可能仍存在' in text for text in texts)

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_check_runs_only_when_requested_and_does_not_expose_names(monkeypatch):
    from routemind.diagnostics.selftest import Check, DiagnosticReport

    checker = Mock(return_value=DiagnosticReport((Check('节点盘点', 'ok', '识别到 2 个候选节点。'),)))
    def scenario(root, buttons):
        checker.assert_not_called()
        buttons['检查环境'].invoke()
        root.tick()
        checker.assert_called_once()
        text = '\n'.join([w.config['textvariable'].get() for w in buttons['text_labels']] + [buttons['output'].get()])
        assert '识别到 2 个候选节点' in text

    prepare(monkeypatch, scenario)
    monkeypatch.setattr(app, 'check_environment', checker)
    assert app.launch() == 0


def test_matrix_requires_confirmation_and_never_saves(monkeypatch):
    from routemind.probe.matrix import TargetMatrix

    matrix = Mock(return_value=TargetMatrix(()))
    saved = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'matrix', matrix)
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['多目标检查 A'].invoke()
        matrix.assert_not_called()
        buttons['confirm'] = True
        buttons['多目标检查 A'].invoke()
        root.tick()
        matrix.assert_called_once()
        saved.assert_not_called()
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_target_history_is_user_triggered_and_does_not_probe(monkeypatch):
    from routemind.store.local import TargetHistory

    history = Mock(return_value=(TargetHistory('gstatic-http', 1, 3, 3, 0, 1000, 14),))
    measured = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'sample', measured)
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'summarize_targets', history)

    def scenario(root, buttons):
        history.assert_not_called()
        buttons['读取节点'].invoke()
        root.tick()
        buttons['全部目标历史 A'].invoke()
        root.tick()
        history.assert_called_once_with('local-db', 'a')
        measured.assert_not_called()
        text = '\n'.join([w.config['textvariable'].get() for w in buttons['text_labels']] + [buttons['output'].get()])
        assert 'Google HTTP' in text and '未发起测速' in text

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_close_warns_about_unsaved_result(monkeypatch):
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((10,), 0))

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        root.protocols['WM_DELETE_WINDOW']()
        assert not root.destroyed
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        buttons['confirm'] = True
        root.protocols['WM_DELETE_WINDOW']()
        assert root.destroyed

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_close_during_measurement_requests_cancel_and_waits(monkeypatch):
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((10,), 0))

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.protocols['WM_DELETE_WINDOW']()
        assert not root.destroyed
        assert buttons['取消测量'].config['state'] == 'disabled'
        root.tick()
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'
        root.protocols['WM_DELETE_WINDOW']()
        assert root.destroyed

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_close_during_save_waits_and_does_not_discard(monkeypatch):
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((10,), 0))
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    save = Mock()
    monkeypatch.setattr(app, 'save_run', save)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        buttons['保存本次 A 的结果'].invoke()
        root.protocols['WM_DELETE_WINDOW']()
        assert not root.destroyed
        assert '操作尚未完成' in buttons['text_labels'][0].config['textvariable'].get()
        root.tick()
        save.assert_called_once()
        root.protocols['WM_DELETE_WINDOW']()
        assert root.destroyed

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_close_after_declining_can_still_save(monkeypatch):
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((10,), 0))
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    saved = Mock()
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        root.protocols['WM_DELETE_WINDOW']()
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        saved.assert_called_once_with('local-db', 'a', RepeatResult((10,), 0))
        root.protocols['WM_DELETE_WINDOW']()
        assert root.destroyed

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_close_when_idle_without_pending_needs_no_confirmation(monkeypatch):
    def scenario(root, buttons):
        root.protocols['WM_DELETE_WINDOW']()
        assert root.destroyed

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_result_widget_is_read_only_and_updates_with_diagnostics(monkeypatch):
    from routemind.diagnostics.selftest import Check, DiagnosticReport

    monkeypatch.setattr(app, 'check_environment', lambda client: DiagnosticReport((
        Check('测试', 'ok', '结果一'), Check('测试二', 'warning', '结果二'))))

    def scenario(root, buttons):
        output = buttons['output']
        assert output.config['state'] == 'disabled'
        assert '这里会显示' in output.get()
        buttons['检查环境'].invoke()
        root.tick()
        assert '结果一' in output.get() and '结果二' in output.get()
        assert output.config['state'] == 'disabled'

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


@pytest.mark.parametrize('index,new_value', [
    (0, 'b'), (1, 'a'), (2, 'Cloudflare 204（HTTPS）'),
])
def test_selection_change_declined_preserves_measurement_and_selection(monkeypatch, index, new_value):
    saved = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((10,), 0))
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        combo = buttons['combos'][index]
        original = combo.config['textvariable'].get()
        combo.config['textvariable'].set(new_value)
        combo.bindings['<<ComboboxSelected>>'](None)
        assert combo.config['textvariable'].get() == original
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        assert '10' in buttons['output'].get()
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        saved.assert_called_once_with('local-db', 'a', RepeatResult((10,), 0))

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


@pytest.mark.parametrize('action', ['读取节点', '测量节点 A', '查看 A 的历史', '检查环境', '连接概况'])
def test_declined_new_action_preserves_pending_and_does_not_run(monkeypatch, action):
    candidate = Mock(return_value=['a'])
    measured = Mock(return_value=RepeatResult((10,), 0))
    check = Mock()
    overview = Mock()
    history = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', candidate)
    monkeypatch.setattr(app.tasks, 'sample', measured)
    monkeypatch.setattr(app, 'check_environment', check)
    monkeypatch.setattr(app, 'get_overview', overview)
    monkeypatch.setattr(app, 'summarize_node', history)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        buttons[action].invoke()
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        assert '10' in buttons['output'].get()
        assert candidate.call_count == 1 and measured.call_count == 1
        check.assert_not_called()
        overview.assert_not_called()
        history.assert_not_called()

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_confirming_new_action_discards_pending(monkeypatch):
    from routemind.adapter.overview import Overview

    checker = Mock(return_value=Overview(None, None, None, None))
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])
    monkeypatch.setattr(app.tasks, 'sample', lambda client, name, stop, target, **kwargs: RepeatResult((10,), 0))
    monkeypatch.setattr(app, 'get_overview', checker)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        buttons['confirm'] = True
        buttons['连接概况'].invoke()
        root.tick()
        checker.assert_called_once()
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_pair_history_is_explicit_local_only_and_scoped_to_target(monkeypatch):
    from routemind.store.local import HistoryPair, NodeSummary

    empty = NodeSummary(7, 0, 0, 0, 0, None, None)
    summary = Mock(return_value=HistoryPair(empty, empty))
    client = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a', 'b'])
    monkeypatch.setattr(app, 'MihomoClient', lambda: client)
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'summarize_pair', summary)

    def scenario(root, buttons):
        summary.assert_not_called()
        buttons['读取节点'].invoke()
        root.tick()
        buttons['combos'][2].config['textvariable'].set('Cloudflare 204（HTTPS）')
        buttons['combos'][2].bindings['<<ComboboxSelected>>'](None)
        buttons['历史并列 A/B'].invoke()
        root.tick()
        summary.assert_called_once_with('local-db', 'a', 'b', target='cloudflare-https')
        assert '并非配对实验' in buttons['output'].get()
        assert '没有已保存测量' in buttons['output'].get()
        client.proxies.assert_not_called()
        client.delay.assert_not_called()
        client.connections.assert_not_called()

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_main_wheel_scrolls_page_but_not_text_or_combobox(monkeypatch):
    def scenario(root, buttons):
        canvas = buttons['canvas']
        canvas.yview_scroll = Mock()
        handler = root.protocols['<MouseWheel>']
        handler(SimpleNamespace(widget=SimpleNamespace(winfo_class=lambda: 'TButton'), delta=-120))
        canvas.yview_scroll.assert_called_once_with(1, 'units')
        handler(SimpleNamespace(widget=SimpleNamespace(winfo_class=lambda: 'Text'), delta=120))
        handler(SimpleNamespace(widget=SimpleNamespace(winfo_class=lambda: 'TCombobox'), delta=120))
        handler(SimpleNamespace(widget=SimpleNamespace(winfo_class=lambda: 'Listbox'), delta=120))
        assert canvas.yview_scroll.call_count == 1

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_gui_escapes_node_names_but_probes_and_saves_original(monkeypatch):
    raw = '节点\u202e\n'
    literal = r'节点\u202e\u000a'
    measured = Mock(return_value=RepeatResult((10,), 0))
    saved = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: [raw, literal, ''])
    monkeypatch.setattr(app.tasks, 'sample', measured)
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        displayed = buttons['combos'][0].config['values']
        assert displayed == [r'节点\u202e\u000a', r'节点\\u202e\\u000a']
        assert '\u202e' not in displayed[0] and '\n' not in displayed[0]
        assert buttons['combos'][0].config['textvariable'].get() == displayed[0]
        buttons['测量节点 A'].invoke()
        root.tick()
        assert measured.call_args.args[1] == raw
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        assert saved.call_args.args[1] == raw
        buttons['combos'][0].config['textvariable'].set(displayed[1])
        buttons['combos'][0].bindings['<<ComboboxSelected>>'](None)
        buttons['测量节点 A'].invoke()
        root.tick()
        assert measured.call_args.args[1] == literal

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_progress_does_not_end_busy_state_and_cancel_waits_for_worker(monkeypatch):
    import threading

    real_thread = threading.Thread
    started, release = threading.Event(), threading.Event()
    enqueue, queued = threading.Event(), threading.Event()
    launched = []
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])

    def sample(client, name, stop, target, *, progress):
        progress(1, 3)
        started.set()
        assert enqueue.wait(5)
        progress(2, 3)
        queued.set()
        assert release.wait(5)
        return RepeatResult((10,), 0)

    monkeypatch.setattr(app.tasks, 'sample', sample)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        launched[-1].join(timeout=5)
        root.tick()
        buttons['测量节点 A'].invoke()
        assert started.wait(5)
        root.tick()  # Progress alone must not mark the work complete.
        assert buttons['测量节点 A'].config['state'] == 'disabled'
        assert buttons['取消测量'].config['state'] == 'normal'
        assert buttons['使用说明'].config['state'] == 'disabled'
        assert '第 1/3 次请求' in buttons['text_labels'][0].config['textvariable'].get()
        enqueue.set()
        assert queued.wait(5)
        buttons['取消测量'].invoke()
        root.tick()  # A queued progress event must not prematurely finish cancellation.
        assert buttons['测量节点 A'].config['state'] == 'disabled'
        assert '已请求取消' in buttons['text_labels'][0].config['textvariable'].get()
        release.set()
        launched[-1].join(timeout=5)
        assert not launched[-1].is_alive()
        root.tick()
        assert buttons['测量节点 A'].config['state'] == 'normal'
        assert buttons['保存本次 A 的结果'].config['state'] == 'disabled'
        assert '已取消' in buttons['text_labels'][0].config['textvariable'].get()

    prepare(monkeypatch, scenario)

    def thread_factory(*args, **kwargs):
        thread = real_thread(*args, **kwargs)
        launched.append(thread)
        return thread

    monkeypatch.setattr(app.threading, 'Thread', thread_factory)
    try:
        assert app.launch() == 0
    finally:
        enqueue.set()
        release.set()
        for thread in launched:
            thread.join(timeout=5)


def test_help_is_available_without_core_and_preserves_unsaved_result(monkeypatch):
    client = Mock()
    measured = Mock(return_value=RepeatResult((10,), 0))
    saved = Mock()
    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])
    monkeypatch.setattr(app.tasks, 'sample', measured)
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    monkeypatch.setattr(app, 'save_run', saved)

    def scenario(root, buttons):
        buttons['使用说明'].invoke()
        assert '测量节点 A' in buttons['help_calls'][0][0][1]
        assert '不会自动测速或切换代理组' in buttons['help_calls'][0][0][1]
        measured.assert_not_called()
        saved.assert_not_called()
        client.proxies.assert_not_called()
        client.delay.assert_not_called()
        client.connections.assert_not_called()
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        before = buttons['output'].get()
        buttons['使用说明'].invoke()
        assert buttons['output'].get() == before
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        saved.assert_not_called()
        buttons['保存本次 A 的结果'].invoke()
        root.tick()
        saved.assert_called_once_with('local-db', 'a', RepeatResult((10,), 0))

    prepare(monkeypatch, scenario)
    monkeypatch.setattr(app, 'MihomoClient', lambda: client)
    assert app.launch() == 0


def test_daily_history_respects_unsaved_confirmation_and_uses_selected_target(monkeypatch):
    from routemind.store.local import DailyCoverage

    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['private'])
    monkeypatch.setattr(app.tasks, 'sample', lambda *a, **kw: RepeatResult((10,), 0))
    monkeypatch.setattr(app, 'default_path', lambda: 'local-db')
    reader = Mock(return_value=(DailyCoverage(86400, 0, 0, 0, 0),))
    monkeypatch.setattr(app, 'summarize_daily', reader)

    def scenario(root, buttons):
        buttons['读取节点'].invoke()
        root.tick()
        buttons['combos'][2].config['textvariable'].set('Cloudflare 204（HTTPS）')
        buttons['combos'][2].bindings['<<ComboboxSelected>>'](None)
        buttons['测量节点 A'].invoke()
        root.tick()
        buttons['每日记录 A'].invoke()  # default answer declines losing the unsaved result
        reader.assert_not_called()
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        buttons['confirm'] = True
        buttons['每日记录 A'].invoke()
        root.tick()
        reader.assert_called_once_with('local-db', 'private', target='cloudflare-https')
        assert '无已保存记录（不代表失败）' in buttons['output'].text
        assert 'private' not in buttons['output'].text

    prepare(monkeypatch, scenario)
    assert app.launch() == 0


def test_baseline_requires_consent_and_preserves_pending_when_declined(monkeypatch):
    from routemind.adapter.baseline import BaselineSnapshot, GroupSelection

    monkeypatch.setattr(app.tasks, 'candidate_names', lambda client: ['a'])
    monkeypatch.setattr(app.tasks, 'sample', lambda *a, **kw: RepeatResult((10,), 0))
    reader = Mock(return_value=BaselineSnapshot((GroupSelection('group', 'Selector', 'node'),), 1))
    monkeypatch.setattr(app, 'get_baseline', reader)

    def scenario(root, buttons):
        buttons['查看当前代理组'].invoke()
        reader.assert_not_called()
        buttons['读取节点'].invoke()
        root.tick()
        buttons['测量节点 A'].invoke()
        root.tick()
        buttons['查看当前代理组'].invoke()
        reader.assert_not_called()
        assert buttons['保存本次 A 的结果'].config['state'] == 'normal'
        buttons['confirm'] = True
        buttons['查看当前代理组'].invoke()
        root.tick()
        reader.assert_called_once()
        assert 'group（Selector）：内核上报当前项 node' in buttons['output'].text
        assert '不证明实际流量经过' in buttons['output'].text

    prepare(monkeypatch, scenario)
    assert app.launch() == 0
