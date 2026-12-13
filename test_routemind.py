import errno
import sqlite3
import unittest
from datetime import datetime, timezone
from unittest.mock import patch

import routemind as rm


class PipeTests(unittest.TestCase):
    @patch('routemind.time.sleep')
    def test_busy_open_only(self, sleep):
        pipe = rm.Pipe('fixture')
        stream = object()
        busy = OSError(errno.EINVAL, 'Invalid argument')
        with patch('builtins.open', side_effect=[busy, stream]) as attempt:
            self.assertIs(pipe.makefile('rb'), stream)
            self.assertEqual(attempt.call_count, 2)
            attempt.assert_called_with(pipe.path, 'r+b', buffering=0)
        sleep.assert_called_once()
        with patch('builtins.open', side_effect=busy) as attempt:
            with self.assertRaises(OSError):
                pipe.makefile('rb')
            self.assertEqual(attempt.call_count, 10)
        with patch('builtins.open', side_effect=PermissionError()) as attempt:
            with self.assertRaises(PermissionError):
                pipe.makefile('rb')
            attempt.assert_called_once()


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
