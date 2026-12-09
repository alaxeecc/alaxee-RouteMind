from dataclasses import replace

import pytest

from routemind.simulation.switch import (
    Evidence,
    Limits,
    Phase,
    Simulation,
    VirtualController,
    WriteResult,
)


def setup():
    controller = VirtualController('a', frozenset({'a', 'b', 'c'}))
    snap = controller.snapshot()
    return controller, Simulation(controller), Evidence('a', 'b', snap.members, snap.generation, 100, True)


def test_success_cooldown_and_future_evidence_required():
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100) == 'verify'
    assert c.snapshot().current == 'b'
    assert sim.propose(evidence, 101) == 'not-ready'
    assert sim.finish(110, healthy=True) == 'accepted'
    other = Evidence('b', 'a', c.snapshot().members, c.snapshot().generation, 110, True)
    assert sim.propose(other, 1909) == 'not-ready'
    assert sim.propose(other, 1910) == 'abstain'  # stale even when cooldown expires
    assert sim.propose(replace(other, observed_at=1910), 1910) == 'verify'
    assert c.writes == 2


@pytest.mark.parametrize('health,when', [(False, 110), (None, 110), (True, 161)])
def test_failure_or_unverified_switch_rolls_back(health, when):
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100) == 'verify'
    assert sim.finish(when, healthy=health) == 'rolled-back'
    assert c.snapshot().current == 'a' and c.writes == 2
    assert sim.phase is Phase.COOLDOWN


def test_external_change_locks_without_overwriting_other_writer():
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100) == 'verify'
    c.external_change('c')
    assert sim.finish(110, healthy=False) == 'locked-external-change'
    assert c.snapshot().current == 'c' and c.writes == 1
    assert sim.propose(evidence, 2000) == 'not-ready'


def test_aba_and_same_name_replacement_are_detected_by_idealized_generation():
    c, sim, evidence = setup()
    c.external_change('b')
    c.external_change('a')
    assert sim.propose(evidence, 100) == 'stale-baseline'
    assert c.writes == 0
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100) == 'verify'
    c.external_change('b')
    assert sim.finish(110, healthy=False) == 'locked-external-change'
    assert c.writes == 1


def test_unknown_write_and_rollback_outcomes_lock_indefinitely():
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100, unknown_write=True) == 'locked-unknown-write'
    assert sim.finish(101, healthy=False) == 'not-verifying'
    assert sim.phase is Phase.LOCKED and c.writes == 1
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100) == 'verify'
    assert sim.finish(101, healthy=False, unknown_rollback=True) == 'locked-rollback-uncertain'
    assert sim.phase is Phase.LOCKED and c.writes == 2


@pytest.mark.parametrize('evidence_change', [
    {'eligible': False}, {'eligible': None}, {'current': 'b'}, {'candidate': 'd'},
    {'observed_at': -21}, {'observed_at': 101}, {'observed_at': True},
    {'generation': 99}, {'members': frozenset({'a', 'b'})},
])
def test_invalid_stale_or_unapproved_evidence_never_writes(evidence_change):
    c, sim, evidence = setup()
    assert sim.propose(replace(evidence, **evidence_change), 100) in ('abstain', 'stale-baseline')
    assert c.writes == 0


def test_backwards_clock_locks_even_during_verification():
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100) == 'verify'
    assert sim.finish(99, healthy=False) == 'locked-clock'
    assert c.writes == 1 and sim.phase is Phase.LOCKED


def test_atomic_compare_set_does_not_clobber_competing_write():
    c, _, _ = setup()
    baseline = c.snapshot()
    c.external_change('c')
    assert c.compare_set(baseline, 'b') is WriteResult.CONFLICT
    assert c.snapshot().current == 'c' and c.writes == 0


def test_limits_fail_closed():
    with pytest.raises(ValueError):
        Limits(cooldown_seconds=True)
    with pytest.raises(ValueError):
        Limits(verification_seconds=0)


def test_unknown_response_without_write_is_also_locked():
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100, unknown_write=True, unknown_applied=False) == 'locked-unknown-write'
    assert c.snapshot().current == 'a' and c.writes == 0 and sim.phase is Phase.LOCKED
    c, sim, evidence = setup()
    assert sim.propose(evidence, 100) == 'verify'
    assert sim.finish(101, healthy=False, unknown_rollback=True,
                      unknown_applied=False) == 'locked-rollback-uncertain'
    assert c.snapshot().current == 'b' and c.writes == 1 and sim.phase is Phase.LOCKED


def test_competition_between_read_and_write_is_fenced_in_simulation():
    class RacingController(VirtualController):
        def compare_set(self, expected, new, **kwargs):
            self.external_change('c')
            return super().compare_set(expected, new, **kwargs)

    c = RacingController('a', frozenset({'a', 'b', 'c'}))
    s = c.snapshot()
    evidence = Evidence('a', 'b', s.members, s.generation, 100, True)
    sim = Simulation(c)
    assert sim.propose(evidence, 100) == 'conflict'
    assert c.snapshot().current == 'c' and c.writes == 0


def test_competition_between_verification_read_and_rollback_fences_in_simulation():
    class RacingController(VirtualController):
        def compare_set(self, expected, new, **kwargs):
            if self.writes == 1:
                self.external_change('c')
            return super().compare_set(expected, new, **kwargs)

    c = RacingController('a', frozenset({'a', 'b', 'c'}))
    snap = c.snapshot()
    sim = Simulation(c)
    assert sim.propose(Evidence('a', 'b', snap.members, snap.generation, 100, True), 100) == 'verify'
    assert sim.finish(101, healthy=False) == 'locked-rollback-uncertain'
    assert c.snapshot().current == 'c' and c.writes == 1
