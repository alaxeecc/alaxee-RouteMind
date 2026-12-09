from contextlib import contextmanager
from dataclasses import replace
from unittest.mock import Mock

import pytest

from routemind.policy.group_baseline import BaselineError
from routemind.policy.manual_advice import Advice
from routemind.policy.shadow import run_shadow
from routemind.policy.shadow_watch import format_watch, run_watch


class Clock:
    def __init__(self):
        self.value = 0.0

    def clock(self):
        return self.value

    def wait(self, seconds):
        self.value += seconds


def client():
    obj = Mock()
    obj.proxies.return_value = {
        'private-group': {'type': 'Selector', 'all': ['private-a', 'private-b'], 'now': 'private-a'},
        'private-a': {'type': 'Vless'}, 'private-b': {'type': 'Vless'},
    }
    obj.delay.side_effect = lambda name, *args: 500 if name == 'private-a' else 100
    return obj


def test_automated_three_batches_are_bounded_consistent_and_read_only():
    api = client()
    clock = Clock()
    entered = []
    reports = []

    @contextmanager
    def guard():
        entered.append('acquire')
        try:
            yield
        finally:
            entered.append('release')

    def experiment(api, group, target, **kw):
        return run_shadow(api, group, target, **kw, choose=lambda candidates: candidates[0],
                          wait=lambda _: None, clock=lambda: 0, wall_clock=lambda: 1000)

    result = run_watch(api, 'private-group', 'gstatic-http', wait=clock.wait, clock=clock.clock,
                       guard=guard, experiment=experiment, gate_factory=lambda _: Mock(),
                       report=lambda *args: reports.append(args))
    assert result.candidates == ('B', 'B', 'B')
    assert clock.value == 1800 and api.delay.call_count == 24
    assert entered == ['acquire', 'release'] * 3
    assert reports == [(1, 'B'), (2, 'B'), (3, 'B')]
    assert '重复延迟线索' in format_watch(result)
    assert 'private' not in format_watch(result)
    assert {call.args[0] for call in api.delay.call_args_list} == {'private-a', 'private-b'}


def test_change_of_baseline_before_next_batch_aborts_before_probe():
    api = client()
    result = run_shadow(api, 'private-group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                        choose=lambda candidates: candidates[0], clock=lambda: 0, wall_clock=lambda: 1)
    for value in (
        {'type': 'Selector', 'all': ['private-a', 'private-b'], 'now': 'private-b'},
        {'type': 'Selector', 'all': ['private-a', 'private-b', 'other'], 'now': 'private-a'},
    ):
        api.proxies.return_value['private-group'] = value
        api.delay.reset_mock()
        with pytest.raises(BaselineError):
            run_shadow(api, 'private-group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                       clock=lambda: 0, wall_clock=lambda: 1, expected=result)
        api.delay.assert_not_called()


def test_late_resume_or_cancel_never_catches_up():
    api = client()
    sample = run_shadow(api, 'private-group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                        choose=lambda candidates: candidates[0], clock=lambda: 0, wall_clock=lambda: 1)
    from contextlib import nullcontext

    for delay in (899, 961, float('nan')):
        clock = Clock()
        experiment = Mock(return_value=sample)
        with pytest.raises(ValueError, match='等待时间异常'):
            run_watch(api, 'private-group', 'gstatic-http', wait=lambda _, c=clock, d=delay: setattr(c, 'value', d),
                      clock=clock.clock, guard=nullcontext, experiment=experiment, gate_factory=lambda _: Mock())
        assert experiment.call_count == 1
    experiment = Mock(return_value=sample)
    with pytest.raises(KeyboardInterrupt):
        run_watch(api, 'private-group', 'gstatic-http', wait=Mock(side_effect=KeyboardInterrupt),
                  guard=nullcontext, experiment=experiment, gate_factory=lambda _: Mock())
    assert experiment.call_count == 1


def test_error_stops_and_nonunanimous_does_not_claim_hint():
    from contextlib import nullcontext

    api = client()
    sample = run_shadow(api, 'private-group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                        choose=lambda candidates: candidates[0], clock=lambda: 0, wall_clock=lambda: 1)
    clock = Clock()
    experiment = Mock(side_effect=[sample, ValueError('failed')])
    with pytest.raises(ValueError, match='failed'):
        run_watch(api, 'private-group', 'gstatic-http', wait=clock.wait, clock=clock.clock,
                  guard=nullcontext, experiment=experiment, gate_factory=lambda _: Mock())
    assert experiment.call_count == 2
    clock = Clock()
    neutral = replace(sample, advice=Advice(None, 'no', 4))
    experiment = Mock(side_effect=[sample, neutral, sample])
    result = run_watch(api, 'private-group', 'gstatic-http', wait=clock.wait, clock=clock.clock,
                       guard=nullcontext, experiment=experiment, gate_factory=lambda _: Mock())
    assert '未形成重复延迟线索' in format_watch(result)


def test_multi_target_session_uses_same_pair_and_reports_each_scope():
    from contextlib import nullcontext

    from routemind.policy.shadow_watch import MULTI_TARGETS
    from routemind.probe.targets import TARGETS

    api = client()
    clock = Clock()
    seen_targets = []
    selected = []

    def experiment(api, group, target, **kw):
        seen_targets.append(target)
        result = run_shadow(api, group, target, **kw, choose=lambda candidates: candidates[0],
                            wait=lambda _: None, clock=lambda: 0, wall_clock=lambda: 1000)
        selected.append((result.current, result.alternate))
        return result

    result = run_watch(api, 'private-group', 'gstatic-http', multi_target=True,
                       wait=clock.wait, clock=clock.clock, guard=nullcontext, experiment=experiment,
                       gate_factory=lambda _: Mock())
    assert tuple(seen_targets) == MULTI_TARGETS
    assert selected == [('private-a', 'private-b')] * 3
    assert [call.args[1] for call in api.delay.call_args_list] == [TARGETS[t] for t in MULTI_TARGETS for _ in range(8)]
    assert api.delay.call_count == 24 and result.candidates == ('B', 'B', 'B')
    text = format_watch(result)
    assert '跨目标延迟线索' in text and '各仅一批' in text and '并非独立来源' in text
    assert '重复延迟线索' not in text and 'private' not in text


def test_multi_target_conflict_and_errors_do_not_create_a_hint():
    from contextlib import nullcontext

    api = client()
    sample = run_shadow(api, 'private-group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                        choose=lambda candidates: candidates[0], clock=lambda: 0, wall_clock=lambda: 1)
    clock = Clock()
    no = replace(sample, advice=Advice(None, 'no', 4))
    experiment = Mock(side_effect=[sample, no, sample])
    result = run_watch(api, 'private-group', 'gstatic-http', multi_target=True, wait=clock.wait,
                       clock=clock.clock, guard=nullcontext, experiment=experiment, gate_factory=lambda _: Mock())
    assert '未形成跨目标延迟线索' in format_watch(result)
    clock = Clock()
    experiment = Mock(side_effect=[sample, ValueError('failed')])
    with pytest.raises(ValueError, match='failed'):
        run_watch(api, 'private-group', 'gstatic-http', multi_target=True, wait=clock.wait,
                  clock=clock.clock, guard=nullcontext, experiment=experiment, gate_factory=lambda _: Mock())
    assert experiment.call_count == 2
