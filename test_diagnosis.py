from collections import Counter
from pathlib import Path
from tempfile import TemporaryDirectory
import threading
import unittest
from unittest.mock import Mock, patch

import diagnosis as diag
from routemind import Node


class DiagnosticsTests(unittest.TestCase):
    def test_local_dns_before_and_after_overrides(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            profile = root / 'profile.yaml'
            profile.write_text('current: a\nitems: [{id: a, type: local}]')
            (root / 'local-config.generated.yaml').write_text('dns: {enable: true}')
            (root / 'work').mkdir()
            (root / 'work/config.yaml').write_text('dns: {enable: false}')
            self.assertEqual(diag.local_dns(root), (True, False))
            profile.write_text('current: a\nitems: [{id: a, type: remote}]')
            self.assertEqual(diag.local_dns(root), (None, None))

    def test_exit_counts_exclude_tests_and_intermediate_groups(self):
        pipe = Mock()
        pipe.get.side_effect = [{'tun': {}, 'mode': 'rule'}, {'connections': [
            {'chains': ['A', 'smart'], 'metadata': {'host': 'private.example'}},
            {'chains': ['B', 'RM-测速']},
            {'chains': ['C'], 'metadata': {'inboundName': 'rm-probe'}},
            {'chains': []},
        ]}]
        with patch.object(diag, 'party_directory', return_value=None):
            _, counts, probes, mode = diag.inspect_core(pipe)
        self.assertEqual((counts, probes, mode), ({'A': 1}, 2, 'rule'))

    def test_live_exit(self):
        now = 4_000_000_000
        rows = [Node(str(i), '达标', ((now, 100),), alias='other') for i in range(4)]
        counts = Counter({'private': 2})
        for delay in (0, 800):
            node = Node('private', '观察中', ((now, delay),), alias='abc')
            result = diag.node_summary(rows + [node], counts, now)
            self.assertIn('疑似节点', result)
            self.assertIn('private', result)
            hidden = diag.node_summary(rows + [node], counts, now, hide_names=True)
            self.assertIn('abc', hidden)
            self.assertNotIn('private', hidden)
            self.assertNotIn('疑似节点', diag.node_summary(rows + [node], counts, now + 1201_000_000))
            self.assertNotIn('疑似节点', diag.node_summary(rows + [node], Counter(), now))
            node.history = ((now - 125_000_000, delay),)
            self.assertNotIn('疑似节点', diag.node_summary(rows + [node], counts, now))
        for row in rows:
            row.history = ((now, 0),)
        self.assertIn('共同网络', diag.node_summary(rows + [node], counts, now))

    def test_paired_outcomes(self):
        for pair, expected in [((120, 700), '疑似拖慢'), ((120, None), '疑似拖慢'),
                               ((700, 120), '更快'), ((None, 120), '更快'),
                               ((None, None), '两路都慢'), ((3100, 3000), '两路都慢'),
                               ((100, 200), '无法归因')]:
            self.assertIn(expected, diag.comparison_summary([pair] * 6))
        mixed = [(100, 900)] * 4 + [(100, 100)] * 2
        self.assertIn('无法归因', diag.comparison_summary(mixed))
        mixed = [(900, 100)] * 5 + [(100, None)]
        self.assertNotIn('路径更快', diag.comparison_summary(mixed))

    def test_matched_sites_and_cancellation(self):
        cancel = threading.Event()
        with patch.object(diag.ssl, 'create_default_context'), patch.object(diag, 'measure') as measure:
            measure.side_effect = lambda port, *_: 300 if port == 47893 else 900
            self.assertIn('疑似拖慢', diag.compare(cancel, lambda _: None))
            calls = Counter(c.args[:2] for c in measure.call_args_list)
            self.assertEqual(calls, {(p, h): 3 for p in (47892, 47893)
                                     for h in ('www.gstatic.com', 'cp.cloudflare.com')})
            cancel.set()
            self.assertIsNone(diag.compare(cancel, lambda _: None))
            self.assertEqual(measure.call_count, 12)
