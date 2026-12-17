import json
import hashlib
import time
import tempfile
import ai_pools
import socket
import struct
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

import desktop
import diagnosis


class AIRouteTests(unittest.TestCase):
    def test_panel_node_visibility(self):
        panel = Mock()
        node = Mock(alias='abc')
        node.name = 'example node'
        panel.group.get.return_value = 'Smart'
        panel.groups = {'Smart': [node]}
        panel.proxies = {'AI': {'now': node.name}}
        for hidden, expected in [(False, node.name), (True, node.alias), (False, node.name)]:
            panel.hide_names.get.return_value = hidden
            self.assertEqual(desktop.Panel.display(panel, node), expected)
            self.assertEqual(desktop.Panel.route(panel, 'AI'), expected)
        desktop.Panel.toggle_names(panel)
        panel.search.delete.assert_called_once_with(0, 'end')
        panel.draw.assert_called_once_with()
        panel.ai_window.refresh_routes.assert_called_once_with()

    def test_status_checks_owner_selection_and_privacy(self):
        group = 'RM-Magpie-OpenAI'
        primary, backup = group + '-主', group + '-备'
        proxies = {group: {'type': 'Selector', 'all': [primary, backup], 'now': primary},
                   primary: {'type': 'Selector', 'all': ['REJECT', 'private'], 'now': 'private'},
                   backup: {'type': 'Selector', 'all': ['REJECT', 'other'], 'now': 'REJECT'}}

        def status(ports=(47899,)):
            return desktop.magpie_status(proxies, 'OpenAI', ports, lambda slot: '匿名节点')

        proxies['RM-AI-OpenAI-v1'] = {}
        self.assertIn('未检测', status()[0])
        proxies[group + '-v1'] = {'type': 'Selector', 'hidden': True, 'all': ['REJECT']}
        self.assertFalse(status([47898])[1])
        self.assertNotIn('private', status()[0])
        self.assertIn('无独立备用', status()[0])
        self.assertTrue(status()[1])
        proxies[group]['now'] = backup
        self.assertIn('拒绝连接', status()[0])
        self.assertFalse(status()[1])
        proxies[backup]['now'] = 'other'
        self.assertEqual(status(), (backup + '：匿名节点', True))
        proxies[group]['now'] = 'unexpected'
        self.assertFalse(status()[1])
        proxies[group]['now'] = primary
        proxies[primary]['all'] = ['private']
        self.assertFalse(status()[1])

    def test_pool_config_and_status(self):
        group = 'RM-Magpie-OpenAI'
        auto = group + '-智能优选'
        outer = dict(type='Selector', all=[auto, 'private', 'duplicate', 'smart'], now=auto)
        slot = dict(type='Selector', hidden=True, all=['REJECT', *outer['all'][1:]], now='REJECT')
        proxies = {group: outer, group + '-v3': dict(type='Selector', hidden=True, all=['REJECT']),
                   auto: slot.copy(), group + '-检测': slot.copy()}
        inventory = {'private': [('feed', dict(name='private', type='Http'))],
                     'duplicate': [('x', {}), ('y', {})], 'smart': [('', dict(type='Smart', name='smart'))]}

        def status(ports=(47899,)):
            return desktop.magpie_status(proxies, 'OpenAI', ports, lambda slot: '匿名节点')

        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / (group + '.json')
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertFalse(status()[1])
            choices = outer['_eligible']
            self.assertEqual(list(choices), ['private'])
            self.assertIn('等待检测', status()[0])
            self.assertFalse(path.exists())
            ai_pools.save_target(path, 'https://Relay.example')
            for value in ('http://relay.example', 'https://relay.example/v1', 'https://x@relay.example',
                          'https://relay.example/?key=x', 'https://127.0.0.1/', 'https://a.local/'):
                with self.assertRaises(ValueError):
                    ai_pools.save_target(path, value)
            self.assertEqual(ai_pools.read_target(path), 'https://relay.example/')
            self.assertEqual(json.loads(path.read_text()), {'target': 'https://relay.example/'})
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertIn('等待检测', status()[0])
            proxies[auto]['now'] = 'private'
            self.assertFalse(status([])[1])
            self.assertTrue(status()[1])
            self.assertIn('智能优选', status()[0])
            self.assertNotIn('private', status()[0])
            outer['now'] = 'private'
            ai_pools.save_target(path, '')
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertIn('已固定', status()[0])
            outer['now'] = auto
            self.assertTrue(status()[1])
            path.write_text(json.dumps({'nodes': [], 'target': 'https://relay.example/'}), encoding='utf-8')
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertTrue(status()[1])
            self.assertEqual(ai_pools.read_target(path), 'https://relay.example/')
            proxies[group + '-v2'] = proxies.pop(group + '-v3')
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertFalse(status()[1])
            path.write_text(json.dumps({'nodes': list(choices.values()), 'target': ''}), encoding='utf-8')
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertTrue(status()[1])
            inventory['private'][0] = ('changed', dict(name='private', type='Http'))
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertFalse(status()[1])
            proxies[group + '-v3'] = proxies.pop(group + '-v2')
            path.write_text('invalid', encoding='utf-8')
            ai_pools.attach(proxies, group, inventory, path.parent)
            self.assertIn('配置无效', status()[0])
            self.assertFalse(status()[1])
            self.assertEqual(list(path.parent.iterdir()), [path])

    def test_save_target_keeps_valid_v2_approvals_separate(self):
        approved = dict(name='节点🌍', provider='', type='Http')
        blocked = dict(name='other', provider='feed', type='Http')
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'pool.json'
            path.write_text(json.dumps(dict(target='', nodes=[approved])), encoding='utf-8')
            ai_pools.save_target(path, 'https://Relay.example', [blocked])
            self.assertEqual(json.loads(path.read_text(encoding='utf-8')),
                             dict(target='https://relay.example/', nodes=[approved], excluded=[blocked]))
            ai_pools.save_target(path, '')
            self.assertEqual(json.loads(path.read_text(encoding='utf-8')), dict(target='', nodes=[approved]))

    def test_save_target_does_not_restore_ambiguous_v2_approvals(self):
        node = dict(name='A', provider='feed', type='Http')
        nodes = json.dumps([node])
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'pool.json'
            # Go matches JSON struct fields case-insensitively; the last NODES wins.
            for fields in (f'"nodes":{nodes},"NODES":[]', f'"nodes":{nodes},"nodeſ":[]',
                           f'"nodes":[],"nodes":{nodes}', f'"nodes":{nodes},"Target":null',
                           f'"nodes":{nodes},"excluded":[],"EXCLUDED":[]',
                           f'"nodes":{nodes},"excluded":[{{"Name":"B","name":"C"}}]',
                           '"nodes":[{"name":0,"name":"A","provider":"feed","type":"Http"}]'):
                with self.subTest(fields=fields):
                    path.write_text('{"target":"",' + fields + '}', encoding='utf-8')
                    ai_pools.save_target(path, 'https://relay.example')
                    self.assertEqual(json.loads(path.read_text(encoding='utf-8')),
                                     dict(target='https://relay.example/'))

    def test_save_target_only_inherits_canonical_v2_approvals(self):
        node = dict(name='A', provider='', type='Http')
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'pool.json'
            for old in [dict(Target='', nodes=[node]), dict(target='', NODES=[node]),
                        dict(target='', nodes=[node] * 13), dict(target='', nodes=[None, node]),
                        dict(target='', nodes=[node, dict(node, type=False)]),
                        dict(target='', nodes=[node, dict(Name='B', provider='', type='Http')])]:
                with self.subTest(old=old):
                    path.write_text(json.dumps(old), encoding='utf-8')
                    ai_pools.save_target(path, '')
                    self.assertEqual(json.loads(path.read_text(encoding='utf-8')), dict(target=''))

    def test_save_target_skips_unpaired_surrogates_in_v2_approvals(self):
        approved = dict(name='A', provider='', type='Http')
        blocked = dict(name='B', provider='feed', type='Http')
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'pool.json'
            for field, value in [('name', '\ud800'), ('provider', '\udfff'), ('type', 'Http\ud800')]:
                with self.subTest(field=field):
                    bad = {**approved, field: value}
                    path.write_text(json.dumps(dict(target='', nodes=[bad, approved])), encoding='utf-8')
                    ai_pools.save_target(path, 'https://relay.example', [blocked])
                    self.assertEqual(json.loads(path.read_text(encoding='utf-8')),
                                     dict(target='https://relay.example/', nodes=[approved], excluded=[blocked]))
            self.assertEqual(list(path.parent.iterdir()), [path])

    def test_save_target_rejects_approvals_with_undecodable_exclusions(self):
        approved = dict(name='A', provider='feed', type='Http')
        bad = {**approved, 'name': '\ud800'}
        blocked = dict(name='B', provider='feed', type='Http')
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'pool.json'
            for key, value in [('excluded', {}), ('EXCLUDED', False), ('Excluded', 'B'),
                               ('excluded', [0]), ('excluded', [None, []]),
                               ('excluded', [{'Name': 1}]), ('EXCLUDED', [{'PROVIDER': False}]),
                               ('excluded', [{'type': {}}])]:
                with self.subTest(key=key, value=value):
                    old = {'target': '', 'nodes': [approved, bad], key: value}
                    path.write_text(json.dumps(old), encoding='utf-8')
                    ai_pools.save_target(path, 'https://relay.example', [blocked])
                    self.assertEqual(json.loads(path.read_text(encoding='utf-8')),
                                     dict(target='https://relay.example/', excluded=[blocked]))

    def test_save_target_rejects_approvals_with_non_json_numbers(self):
        approved = dict(name='A', provider='feed', type='Http')
        nodes = json.dumps([approved, {**approved, 'name': '\ud800'}])
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'pool.json'
            for number in ('NaN', 'Infinity', '-Infinity'):
                with self.subTest(number=number):
                    path.write_text('{"target":"","nodes":' + nodes + ',"meta":[' + number + ']}', encoding='utf-8')
                    ai_pools.save_target(path, 'https://relay.example')
                    self.assertEqual(json.loads(path.read_text(encoding='utf-8')), dict(target='https://relay.example/'))

    def test_save_target_ignores_unrelated_fields_when_preserving_approvals(self):
        approved = dict(name='A', provider='feed', type='Http')
        nodes = json.dumps([approved])
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / 'pool.json'
            # Only fields decoded by the helper matter, and only at their own level.
            for fields in ('"meta":{"Maße":1,"Masse":2}', '"name":1,"NAME":2,"extra":1,"extra":2',
                           '"meta":{"nodes":[],"NODES":false,"name":0,"name":1}',
                           '"excluded":[{"tag":1,"TAG":2,"info":{"type":1,"TYPE":0}}]',
                           '"EXCLUDED":[null,{},{"Name":null,"TYPE":"","Provider":"p"}]',
                           '"excluded":null', '"meta":["NaN","Infinity",1e9999]'):
                with self.subTest(fields=fields):
                    path.write_text('{"target":"","nodes":' + nodes + ',' + fields + '}', encoding='utf-8')
                    ai_pools.save_target(path, 'https://relay.example')
                    self.assertEqual(json.loads(path.read_text(encoding='utf-8')),
                                     dict(target='https://relay.example/', nodes=[approved]))

    def test_exclusions_and_fresh_probe_only(self):
        group = 'RM-Magpie-Claude'
        node = 'demo'
        auto = group + ai_pools.AUTO
        outer = dict(type='Selector', all=[auto, node], now=auto)
        slot = dict(type='Selector', hidden=True, all=['REJECT', node], now='REJECT')
        proxies = {group: outer, group + '-v3': dict(type='Selector', hidden=True, all=['REJECT']),
                   auto: dict(slot, now=node), group + '-检测': slot}
        inventory = {node: [('feed', dict(name=node, type='Http'))]}
        with tempfile.TemporaryDirectory() as root:
            path = Path(root) / (group + '.json')
            report = Path(root) / (group + '.probe.json')

            def status():
                ai_pools.attach(proxies, group, inventory, path.parent)
                return ai_pools.status(proxies, group, True, lambda _: '匿名')

            self.assertTrue(status()[1])
            ai_pools.save_target(path, 'https://relay.example', [outer['_eligible'][node]])
            self.assertFalse(status()[1])
            outer['now'] = node
            self.assertIn('已固定', status()[0])
            outer['now'] = auto
            inventory[node][0] = ('other', dict(name=node, type='Http'))
            self.assertTrue(status()[1])
            data = dict(at=int(time.time()), route=hashlib.sha256(node.encode()).hexdigest(),
                        reason='检测超时', fails=2, lanes=4)
            report.write_text(json.dumps(data), encoding='utf-8')
            self.assertIn('检测超时（连续 2 次）', status()[0])
            self.assertNotIn(node, status()[0])
            self.assertEqual(ai_pools.probe_note(report, 'other'), '')
            data['at'] -= 200
            report.write_text(json.dumps(data), encoding='utf-8')
            self.assertNotIn('检测超时', status()[0])
            ai_pools.save_target(path, '')
            self.assertEqual(json.loads(path.read_text()), {'target': ''})

    def test_auto_target_status_never_claims_api_access(self):
        with tempfile.TemporaryDirectory() as root:
            report = Path(root) / 'probe.json'
            data = dict(at=int(time.time()), route=hashlib.sha256(b'node').hexdigest(),
                        reason='', fails=0, lanes=4)
            for source, expected in [('bootstrap', '临时出口'), ('learned', '实际目标'), ('manual', '指定目标')]:
                report.write_text(json.dumps(dict(data, source=source)), encoding='utf-8')
                note = ai_pools.probe_note(report, 'node')
                self.assertIn(expected, note)
                self.assertNotIn('API 可用', note)
                self.assertNotIn('node', note)

    def test_opt_in_urls(self):
        self.assertEqual(desktop.MAGPIE_URL, 'http://127.0.0.1:47891/Magpie.js')
        self.assertEqual(desktop.MAGPIE_PORTS, {'Claude': 47898, 'OpenAI': 47899})
        script = Path(__file__).with_name('tools').joinpath('helper', 'magpie.js').read_text(encoding='utf-8')
        for service, port in desktop.MAGPIE_PORTS.items():
            self.assertIn(f"group: 'RM-Magpie-{service}', port: {port}", script)

    def test_listener_owner_and_loopback_only(self):
        def row(port, pid, addr='127.0.0.1'):
            return struct.pack('<I4sIIII', 2, socket.inet_aton(addr), socket.htons(port), 0, 0, pid)

        def table(buf, size, sort, family, kind, reserved):
            self.assertEqual((family, kind), (socket.AF_INET, 3))
            data = struct.pack('<I', len(rows)) + b''.join(rows)
            if buf is None:
                size._obj.value = len(data)
                return 122
            buf.raw = data
            return 0

        with patch.object(diagnosis, 'core_pid', return_value=41), patch.object(diagnosis.ctypes, 'WinDLL', create=True) as dll:
            dll.return_value.GetExtendedTcpTable.side_effect = table
            rows = [row(47898, 41), row(47899, 42), row(8888, 41)]
            self.assertEqual(diagnosis.core_listeners(None, [47898, 47899]), {47898})
            rows.extend([row(47898, 41, '0.0.0.0'), row(47899, 41)])
            self.assertFalse(diagnosis.core_listeners(None, [47898, 47899]))
            dll.return_value.GetExtendedTcpTable.side_effect = None
            dll.return_value.GetExtendedTcpTable.return_value = 5
            self.assertFalse(diagnosis.core_listeners(None, [47898, 47899]))
