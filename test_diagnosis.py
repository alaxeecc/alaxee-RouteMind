from collections import Counter
from pathlib import Path
from tempfile import TemporaryDirectory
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

    def test_removed_web_race_diagnostics_are_absent(self):
        for name in ('compare', 'legacy_compare', 'comparison_summary', 'measure'):
            self.assertFalse(hasattr(diag, name), name)
