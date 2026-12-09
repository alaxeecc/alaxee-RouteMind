from unittest.mock import Mock

from routemind.desktop.tasks import candidate_names, format_comparison
from routemind.probe.compare import Comparison
from routemind.probe.repeat import RepeatResult


def test_candidates_only_realistic_known_types():
    client = Mock()
    client.proxies.return_value = {'Z': {'type': 'Vless'}, 'A': {'type': 'VMess'},
                                   'group': {'type': 'Selector', 'all': ['Z']},
                                   'local': {'type': 'Http'}}
    assert candidate_names(client) == ['A', 'Z']


def test_format_without_node_names_or_invented_speed():
    text = format_comparison(Comparison(RepeatResult((10, 20), 0), RepeatResult((), 2)))
    assert '节点 A：成功 2/2' in text
    assert '节点 B：成功 0/2' in text and '无成功样本' in text
    assert '不代表下载速度或长期排名' in text


def test_single_sample_rejects_non_candidate_without_probing():
    import threading

    import pytest

    from routemind.desktop import tasks

    client = Mock()
    client.proxies.return_value = {'group': {'type': 'Selector', 'all': []}}
    with pytest.raises(ValueError):
        tasks.sample(client, 'group', threading.Event())
    client.delay.assert_not_called()


def test_cancel_during_inflight_sample_discards_partial_result(monkeypatch):
    import threading

    import pytest

    from routemind.desktop import tasks

    stop = threading.Event()
    client = Mock()
    client.proxies.return_value = {'node': {'type': 'Vless'}}
    def delayed(*args):
        stop.set()
        return 12
    client.delay.side_effect = delayed
    monkeypatch.setattr(tasks, 'ActivityGate', lambda *args, **kwargs: Mock(check=lambda: None))
    with pytest.raises(tasks.Cancelled):
        tasks.sample(client, 'node', stop)
    assert client.delay.call_count == 1


def test_cancelled_compare_has_no_result(monkeypatch):
    import threading

    import pytest

    from routemind.desktop import tasks

    stop = threading.Event()
    def fake_compare(*args, **kwargs):
        stop.set()
        return Comparison(RepeatResult((1,), 0), RepeatResult((2,), 0))
    monkeypatch.setattr(tasks, 'compare_nodes', fake_compare)
    with pytest.raises(tasks.Cancelled):
        tasks.compare(Mock(), 'a', 'b', stop)


def test_history_summary_discloses_sample_size_and_limitations():
    from routemind.desktop.tasks import format_summary
    from routemind.store.local import NodeSummary, RunSummary

    text = format_summary(NodeSummary(7, 1, 3, 2, 1, 1000, 15, (RunSummary(1000, 3, 2, 1, 15),)))
    assert '2/3' in text and '15 毫秒' in text and '不代表长期表现' in text
    assert '没有已保存' in format_summary(NodeSummary(7, 0, 0, 0, 0, None, None))


def test_gui_compare_rejects_unknown_target_without_request():
    import threading

    import pytest

    from routemind.desktop import tasks

    client = Mock()
    with pytest.raises(ValueError):
        tasks.compare(client, 'a', 'b', threading.Event(), 'http://127.0.0.1')
    client.proxies.assert_not_called()


def test_gui_sample_uses_explicit_selected_target(monkeypatch):
    import threading

    from routemind.desktop import tasks
    from routemind.probe.targets import TARGETS

    client = Mock()
    client.proxies.return_value = {'node': {'type': 'Vless'}}
    result = RepeatResult((30,), 0, TARGETS['gstatic-https'])
    probe = Mock(return_value=result)
    monkeypatch.setattr(tasks, 'repeat_delay', probe)
    assert tasks.sample(client, 'node', threading.Event(), 'gstatic-https') == result
    assert probe.call_args.args[2] == TARGETS['gstatic-https']


def test_progress_counts_only_after_successful_preflight(monkeypatch):
    import threading

    import pytest

    from routemind.desktop import tasks
    from routemind.probe.activity import ActivityError

    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}, 'b': {'type': 'VMess'}}
    client.delay.return_value = 10
    monkeypatch.setattr(tasks, '_wait', lambda *args: None)
    monkeypatch.setattr(tasks, 'ActivityGate', lambda *args, **kwargs: Mock())
    for kind, args, total in [
        ('sample', ('a',), 3), ('compare', ('a', 'b'), 4), ('matrix', ('a',), 6),
    ]:
        events = []
        stop = threading.Event()
        getattr(tasks, kind)(client, *args, stop, progress=lambda x, n, _events=events: _events.append((x, n)))
        assert events == [(i, total) for i in range(1, total + 1)]
    progress = Mock()
    monkeypatch.setattr(tasks, 'check_before_probe', Mock(side_effect=ActivityError('busy')))
    with pytest.raises(ActivityError):
        tasks.sample(client, 'a', threading.Event(), progress=progress)
    progress.assert_not_called()


def test_cancellation_from_progress_does_not_start_request(monkeypatch):
    import threading

    import pytest

    from routemind.desktop import tasks

    client = Mock()
    client.proxies.return_value = {'a': {'type': 'Vless'}}
    monkeypatch.setattr(tasks, 'ActivityGate', lambda *args, **kwargs: Mock())
    stop = threading.Event()
    with pytest.raises(tasks.Cancelled):
        tasks.sample(client, 'a', stop, progress=lambda *_: stop.set())
    client.delay.assert_not_called()
