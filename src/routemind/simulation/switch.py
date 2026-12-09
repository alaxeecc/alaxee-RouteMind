"""Offline switching and rollback simulation with an idealized atomic controller.

This controller is fictional. Mihomo's API has not been shown to provide the
atomic versioned compare-and-set or ownership fencing used here. Nothing in
this module performs I/O or authorizes a real route change.
"""
from dataclasses import dataclass
from enum import Enum


class Phase(Enum):
    READY = 'ready'
    VERIFYING = 'verifying'
    COOLDOWN = 'cooldown'
    LOCKED = 'locked'


class WriteResult(Enum):
    APPLIED = 'applied'
    CONFLICT = 'conflict'
    UNKNOWN = 'unknown'


@dataclass(frozen=True, repr=False)
class Snapshot:
    current: str
    members: frozenset[str]
    generation: int


@dataclass(frozen=True, repr=False)
class Evidence:
    current: str
    candidate: str
    members: frozenset[str]
    generation: int
    observed_at: int
    eligible: bool


class VirtualController:
    """Versioned CAS; models a capability not established on the real kernel."""
    def __init__(self, current: str, members: frozenset[str]):
        if not current or current not in members or any(not member for member in members):
            raise ValueError('invalid virtual inventory')
        self._current = current
        self._members = members
        self._generation = 0
        self.writes = 0

    def snapshot(self) -> Snapshot:
        return Snapshot(self._current, self._members, self._generation)

    def external_change(self, current: str, members: frozenset[str] | None = None) -> None:
        new_members = self._members if members is None else members
        if not current or current not in new_members or any(not member for member in new_members):
            raise ValueError('invalid virtual inventory')
        self._current, self._members = current, new_members
        # Also increments on same-name replacement, unlike an ordinary API snapshot.
        self._generation += 1

    def compare_set(self, expected: Snapshot, new: str, *, unknown: bool = False,
                    unknown_applied: bool = True) -> WriteResult:
        if self.snapshot() != expected or new not in self._members or new == self._current:
            return WriteResult.CONFLICT
        if unknown and not unknown_applied:
            return WriteResult.UNKNOWN
        self._current = new
        self._generation += 1
        self.writes += 1
        return WriteResult.UNKNOWN if unknown else WriteResult.APPLIED


@dataclass(frozen=True)
class Limits:
    evidence_seconds: int = 120
    verification_seconds: int = 60
    cooldown_seconds: int = 1800

    def __post_init__(self) -> None:
        if any(isinstance(x, bool) or not isinstance(x, int) or x <= 0 for x in
               (self.evidence_seconds, self.verification_seconds, self.cooldown_seconds)):
            raise ValueError('invalid simulation limits')


class Simulation:
    """Single-process state machine with deliberately conservative failure paths."""
    def __init__(self, controller: VirtualController, limits: Limits = Limits()):
        self.controller = controller
        self.limits = limits
        self.phase = Phase.READY
        self._last_time: int | None = None
        self._before: Snapshot | None = None
        self._after: Snapshot | None = None
        self._deadline: int | None = None
        self._cooldown_until: int | None = None

    def _time(self, now: int) -> bool:
        if (isinstance(now, bool) or not isinstance(now, int) or now < 0
                or self._last_time is not None and now < self._last_time):
            self.phase = Phase.LOCKED
            return False
        self._last_time = now
        return True

    def propose(self, evidence: Evidence, now: int, *, unknown_write: bool = False,
                unknown_applied: bool = True) -> str:
        if not self._time(now):
            return 'locked-clock'
        if self.phase is Phase.COOLDOWN and self._cooldown_until is not None and now >= self._cooldown_until:
            self.phase = Phase.READY
        if self.phase is not Phase.READY:
            return 'not-ready'
        if (evidence.eligible is not True or not evidence.current or not evidence.candidate
                or evidence.current == evidence.candidate or evidence.current not in evidence.members
                or evidence.candidate not in evidence.members
                or isinstance(evidence.observed_at, bool) or not isinstance(evidence.observed_at, int)
                or not 0 <= now - evidence.observed_at <= self.limits.evidence_seconds):
            return 'abstain'
        before = self.controller.snapshot()
        if before != Snapshot(evidence.current, evidence.members, evidence.generation):
            return 'stale-baseline'
        outcome = self.controller.compare_set(before, evidence.candidate, unknown=unknown_write,
                                              unknown_applied=unknown_applied)
        if outcome is WriteResult.CONFLICT:
            return 'conflict'
        if outcome is WriteResult.UNKNOWN:
            self.phase = Phase.LOCKED
            return 'locked-unknown-write'
        self._before = before
        self._after = Snapshot(evidence.candidate, before.members, before.generation + 1)
        self._deadline = now + self.limits.verification_seconds
        self.phase = Phase.VERIFYING
        return 'verify'

    def finish(self, now: int, *, healthy: bool | None, unknown_rollback: bool = False,
               unknown_applied: bool = True) -> str:
        if not self._time(now):
            return 'locked-clock'
        if self.phase is not Phase.VERIFYING:
            return 'not-verifying'
        if self._before is None or self._after is None or self._deadline is None:
            self.phase = Phase.LOCKED
            return 'locked-invariant'
        if self.controller.snapshot() != self._after:
            self.phase = Phase.LOCKED
            return 'locked-external-change'
        if now <= self._deadline and healthy is True:
            self.phase = Phase.COOLDOWN
            self._cooldown_until = now + self.limits.cooldown_seconds
            return 'accepted'
        # Unknown health or an expired verification window cannot establish that
        # switching helped. In this idealized model rollback is fenced by CAS.
        outcome = self.controller.compare_set(self._after, self._before.current, unknown=unknown_rollback,
                                              unknown_applied=unknown_applied)
        if outcome is not WriteResult.APPLIED:
            self.phase = Phase.LOCKED
            return 'locked-rollback-uncertain'
        self.phase = Phase.COOLDOWN
        self._cooldown_until = now + self.limits.cooldown_seconds
        return 'rolled-back'
