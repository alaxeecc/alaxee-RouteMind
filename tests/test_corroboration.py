from dataclasses import replace

import pytest

from routemind.policy.corroboration import assess_pair, format_corroboration
from routemind.store.shadow import SavedBatch


def row(when, candidate='B', current='a' * 64, alternative='b' * 64, target='gstatic-http'):
    return SavedBatch(when, current, alternative, target, candidate)


def test_repeated_hint_requires_all_rules_and_never_executes():
    now = 100_000
    evidence = (row(now - 60), row(now - 1000), row(now - 2000))
    outcome = assess_pair(evidence, now)
    assert outcome.repeated_hint and outcome.count == 3
    text = format_corroboration(outcome)
    assert '未经校准' in text and '不代表实际体验' in text and '不会自动切换' in text
    assert 'a' * 12 not in text and 'b' * 12 not in text


@pytest.mark.parametrize('rows', [
    (),
    (row(99_900), row(98_000)),
    (row(99_900), row(99_100), row(99_000)),  # under 30 minutes
    (row(92_000), row(91_000), row(90_000)),  # newest older than 2 hours
    (row(99_900), row(99_000, 'A'), row(97_000)),
    (row(99_900), row(99_000, None), row(97_000)),
    (row(99_900), row(99_900), row(97_000)),  # duplicate time
    (row(99_900), row(99_000, current='c' * 64), row(97_000)),
    (row(99_900), row(99_000, target='gstatic-https'), row(97_000)),
    (row(100_001), row(99_000), row(97_000)),  # future time
    (row(10), row(20), row(30)),  # outside the 24-hour window
])
def test_incomplete_stale_or_conflicting_evidence_abstains(rows):
    assert not assess_pair(rows, 100_000).repeated_hint


def test_exact_boundaries_and_no_older_conflict():
    now = 100_000
    evidence = (row(now - 7200), row(now - 8000), row(now - 9000), row(1, 'A'))
    assert assess_pair(evidence, now).repeated_hint
    assert not assess_pair(evidence, -1).repeated_hint
    assert not assess_pair((replace(evidence[0], observed_at=True),), now).repeated_hint
