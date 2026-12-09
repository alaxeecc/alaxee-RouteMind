import sqlite3
from dataclasses import replace
from unittest.mock import Mock

import pytest

from routemind.policy.shadow import ShadowResult, run_shadow
from routemind.policy.shadow_history import format_shadow_history
from routemind.store.local import StoreError
from routemind.store.shadow import clear_shadow, read_shadow, save_shadow


def observed(*, timeout=False, now=1000):
    from routemind.adapter.client import HTTPStatusError

    client = Mock()
    client.proxies.return_value = {
        'secret-group': {'type': 'Selector', 'all': ['secret-a', 'secret-b'], 'now': 'secret-a'},
        'secret-a': {'type': 'Vless'}, 'secret-b': {'type': 'Vless'},
    }
    client.delay.side_effect = ([HTTPStatusError(504) if timeout else 500, 100, 100, 500,
                                 500, 100, 100, 500])
    return run_shadow(client, 'secret-group', 'gstatic-http', gate=Mock(), wait=lambda _: None,
                      choose=lambda seq: seq[0], wall_clock=lambda: now)


def test_paired_records_are_opt_in_separate_pseudonymous_and_cleared(tmp_path):
    path = tmp_path / 'evidence.db'
    result = observed()
    assert not path.exists()
    save_shadow(path, 'secret-group', result, now=1010)
    save_shadow(path, 'secret-group', observed(timeout=True, now=1010), now=1010)
    rows = read_shadow(path, 'secret-group', now=1010)
    assert [row.candidate for row in rows] == [None, 'B']
    assert rows[0].observed_at == 1010 and rows[1].observed_at == 1000
    text = format_shadow_history(rows, 7)
    assert '2 批' in text and '建议候选 1' in text and '弃权 1' in text
    assert '不能代表全天体验' in text and 'secret' not in text
    assert read_shadow(path, 'another-group', now=1010) == ()
    for file in tmp_path.iterdir():
        raw = file.read_bytes()
        assert b'secret-group' not in raw and b'secret-a' not in raw and b'secret-b' not in raw
    assert clear_shadow(path) == 2
    assert read_shadow(path, 'secret-group', now=1010) == ()
    save_shadow(path, 'secret-group', result, now=1010)
    assert read_shadow(path, 'secret-group', now=1010)[0].current_id == rows[0].current_id


def test_different_databases_have_different_ids(tmp_path):
    result = observed()
    ids = []
    for name in ('first', 'second'):
        path = tmp_path / name
        save_shadow(path, 'secret-group', result, now=1000)
        ids.append(read_shadow(path, 'secret-group', now=1000)[0].current_id)
    assert ids[0] != ids[1]


def test_filters_future_and_retention_uses_save_time(tmp_path):
    path = tmp_path / 'evidence.db'
    save_shadow(path, 'secret-group', observed(now=1000), now=1000)
    save_shadow(path, 'secret-group', observed(now=2000), now=2000)
    assert len(read_shadow(path, 'secret-group', now=1500)) == 1
    now = 1000 + 30 * 86400 + 1
    save_shadow(path, 'secret-group', observed(now=now), now=now)
    assert len(read_shadow(path, 'secret-group', now=now, days=30)) == 2
    with pytest.raises(StoreError, match='时间无效'):
        save_shadow(path, 'secret-group', observed(now=1000), now=now)
    with pytest.raises(StoreError, match='时间无效'):
        save_shadow(path, 'secret-group', observed(now=now + 1), now=now)


def test_refuses_foreign_db_and_bad_input_without_overwriting(tmp_path):
    path = tmp_path / 'foreign.db'
    with sqlite3.connect(path) as conn:
        conn.execute('CREATE TABLE personal (value TEXT)')
        conn.execute("INSERT INTO personal VALUES ('untouched')")
    with pytest.raises(StoreError):
        save_shadow(path, 'secret-group', observed(), now=1000)
    with pytest.raises(StoreError):
        clear_shadow(path)
    with sqlite3.connect(path) as conn:
        assert conn.execute('SELECT value FROM personal').fetchone() == ('untouched',)
    result = observed()
    bad = replace(result, comparison=replace(result.comparison, rounds=()))
    missing = tmp_path / 'missing.db'
    with pytest.raises(StoreError):
        save_shadow(missing, 'secret-group', bad, now=1000)
    assert not missing.exists()


def test_corrupt_record_fails_closed_without_leaking_names(tmp_path):
    path = tmp_path / 'evidence.db'
    save_shadow(path, 'secret-group', observed(), now=1000)
    with sqlite3.connect(path) as conn:
        conn.execute('UPDATE batches SET rounds = ?', ('["secret-raw-corruption"]',))
    with pytest.raises(StoreError) as exc:
        read_shadow(path, 'secret-group', now=1000)
    assert 'secret' not in str(exc.value)


def test_shadow_result_repr_has_no_names():
    result: ShadowResult = observed()
    assert 'secret' not in repr(result)


def test_duplicate_run_cannot_inflate_observation_count(tmp_path):
    path = tmp_path / 'evidence.db'
    sample = observed()
    save_shadow(path, 'secret-group', sample, now=1000)
    with pytest.raises(StoreError):
        save_shadow(path, 'secret-group', sample, now=1000)
    assert len(read_shadow(path, 'secret-group', now=1000)) == 1


def test_concurrent_first_saves_are_atomic(tmp_path):
    from concurrent.futures import ThreadPoolExecutor

    path = tmp_path / 'evidence.db'
    samples = [observed() for _ in range(4)]
    with ThreadPoolExecutor(max_workers=4) as pool:
        list(pool.map(lambda sample: save_shadow(path, 'secret-group', sample, now=1000), samples))
    records = read_shadow(path, 'secret-group', now=1000)
    assert len(records) == 4
    assert len({row.current_id for row in records}) == 1


def test_historical_pairs_do_not_mix_candidates_targets_or_current(tmp_path):
    from routemind.store.shadow import SavedBatch

    entries = (
        SavedBatch(1000, 'a' * 64, 'b' * 64, 'gstatic-http', 'B'),
        SavedBatch(1001, 'a' * 64, 'b' * 64, 'gstatic-https', 'A'),
        SavedBatch(1002, 'b' * 64, 'a' * 64, 'gstatic-http', None),
    )
    text = format_shadow_history(entries, 7)
    assert text.count('1 批') == 3
    assert '建议候选 1' in text and '建议当前 1' in text and '弃权 1' in text


def test_read_pair_filters_by_all_keys_and_time(tmp_path):
    from routemind.store.shadow import read_pair

    path = tmp_path / 'evidence.db'
    save_shadow(path, 'secret-group', observed(now=1000), now=1000)
    save_shadow(path, 'secret-group', observed(now=2000), now=2000)
    save_shadow(path, 'other-group', observed(now=2000), now=2000)
    assert len(read_pair(path, 'secret-group', 'secret-a', 'secret-b', 'gstatic-http', now=2000)) == 2
    with pytest.raises(StoreError, match='时间位于未来'):
        read_pair(path, 'secret-group', 'secret-a', 'secret-b', 'gstatic-http', now=1500)
    assert not read_pair(path, 'secret-group', 'secret-b', 'secret-a', 'gstatic-http', now=2000)
    assert not read_pair(path, 'secret-group', 'secret-a', 'secret-b', 'gstatic-https', now=2000)
    assert not read_pair(path, 'secret-group', 'secret-a', 'secret-b', 'gstatic-http', now=100000)


def test_end_to_end_repeated_pair_hint_vetoes_contradictory_batch(tmp_path):
    from routemind.policy.corroboration import assess_pair
    from routemind.store.shadow import read_pair

    path = tmp_path / 'evidence.db'
    for when in (97_000, 98_000, 99_950):
        save_shadow(path, 'secret-group', observed(now=when), now=when)
    data = read_pair(path, 'secret-group', 'secret-a', 'secret-b', 'gstatic-http', now=100_000)
    assert assess_pair(data, 100_000).repeated_hint
    save_shadow(path, 'secret-group', observed(timeout=True, now=100_000), now=100_000)
    data = read_pair(path, 'secret-group', 'secret-a', 'secret-b', 'gstatic-http', now=100_000)
    assert not assess_pair(data, 100_000).repeated_hint
