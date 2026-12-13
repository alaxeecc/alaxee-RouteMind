import sqlite3
import unittest
from datetime import datetime, timezone

import routemind as rm


class RankingTests(unittest.TestCase):
    def setUp(self):
        self.db = sqlite3.connect(':memory:')
        self.addCleanup(self.db.close)
        self.salt = rm.initialize(self.db)
        self.now = 1800000000
        self.group = dict(name='smart', testUrl='target', all=['A', 'B'])
        self.nodes = {}

    def add(self, name, delays):
        history = []
        for age, delay in enumerate(reversed(delays)):
            stamp = datetime.fromtimestamp(self.now - age * 120, timezone.utc)
            history.append(dict(time=stamp.isoformat(), delay=delay))
        node = dict(name=name, type='Http', alive=True,
                    extra={'target': dict(alive=True, history=history)})
        self.nodes[name] = [('provider', node)]

    def ranked(self, network='home'):
        results, _ = rm.rank(self.db, self.salt, network, self.group,
                             self.nodes, self.now * 1_000_000, True)
        return [row[3] for row in results]

    def test_tail_and_latest_failure(self):
        self.add('A', [10, 10, 900])
        self.add('B', [100, 100, 100])
        self.assertEqual(self.ranked(), ['B', 'A'])
        self.now += 120
        self.add('B', [0])
        self.assertEqual(self.ranked(), ['A'])
        self.now += 1201
        self.assertEqual(self.ranked(), [])

    def test_overlapping_snapshots_and_context(self):
        self.add('A', [20, 30])
        self.assertEqual(self.ranked(), [])
        self.assertEqual(self.ranked(), [])
        self.now += 120
        self.add('A', [30, 40])
        self.assertEqual(self.ranked(), ['A'])
        self.assertEqual(self.ranked('office'), [])
        self.group['testUrl'] = 'other'
        self.assertEqual(self.ranked(), [])

    def test_provider_mirrors_and_ambiguity(self):
        self.add('A', [40, 40, 40])
        node = self.nodes['A'][0][1]
        providers = {'real': dict(vehicleType='HTTP', proxies=[node]),
                     'mirror': dict(vehicleType='Compatible', proxies=[node])}
        self.nodes = rm.inventory({}, providers)
        self.assertEqual(self.ranked(), ['A'])
        self.nodes = rm.inventory({'A': node}, providers)
        self.assertEqual(self.ranked(), [])
