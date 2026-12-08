from routemind.adapter.inventory import classify


def test_conservative_classification():
    raw = {
        'vless': {'type': 'Vless'},
        'selector': {'type': 'Selector', 'all': []},
        'othergroup': {'type': 'Unknown', 'all': []},
        'system': {'type': 'Direct'},
        'local-helper': {'type': 'Http'},
        'future-protocol': {'type': 'Mystery'},
        'invalid': None,
    }
    result = {entry.name: entry.category for entry in classify(raw)}
    assert result == {'vless': 'candidate', 'selector': 'group', 'othergroup': 'group',
                      'system': 'builtin', 'local-helper': 'other', 'future-protocol': 'other'}


def test_unknown_types_and_malformed_are_not_candidates():
    result = classify({'x': {'type': None}, 'y': {'type': 'Vless', 'all': []}})
    assert [e.category for e in result] == ['other', 'group']


def test_require_candidate_rejects_groups_and_unknowns():
    import pytest

    from routemind.adapter.inventory import require_candidate

    data = {'node': {'type': 'Vless'}, 'group': {'type': 'Selector', 'all': ['node']},
            'entry': {'type': 'Http'}}
    require_candidate(data, 'node')
    for name in ('group', 'entry', 'missing', ''):
        with pytest.raises(ValueError):
            require_candidate(data, name)
