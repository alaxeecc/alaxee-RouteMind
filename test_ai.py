import json
import hashlib
import os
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

    def test_region_gate_counts_pin_and_freshness(self):
        group = 'RM-Magpie-Claude'
        auto = group + ai_pools.GEO_AUTO
        names = ['good', 'restricted', 'unknown', 'filtered', 'excluded']
        outer = dict(type='Selector', all=[auto, 'REJECT'], now=auto)
        px = {group: outer, group + '-v4': dict(type='Selector', hidden=True, all=['REJECT', 'source']),
              'source': dict(type='Smart', all=[n for n in names if n != 'filtered'])}
        for suffix in (ai_pools.GEO_AUTO, '-检测', '-检测2', '-检测3', '-检测4'):
            px[group + suffix] = dict(type='Selector', hidden=True, all=['REJECT', *names], now='good')
        inventory = {n: [('feed', dict(type='Http', name=n))] for n in names}
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            path, report = root / (group + '.json'), root / (group + '.probe.json')

            def status():
                ai_pools.attach(px, group, inventory, root)
                return ai_pools.status(px, group, True, lambda _: '匿名')

            self.assertFalse(status()[1])
            self.assertNotIn('filtered', outer['_eligible'])
            good, excluded = (outer['_eligible'][n] for n in ('good', 'excluded'))
            with self.assertRaises(ValueError):
                ai_pools.save_target(path, '', [good], good)
            ai_pools.save_target(path, '', [excluded], good)
            regions = {hashlib.sha256(f'{n}\0feed\0Http'.encode()).hexdigest():
                       dict(code=code, allowed=code == 'US') for n, code in zip(names, ('US', 'HK', '', 'US', 'US'))}
            data = dict(at=int(time.time()), route=hashlib.sha256(b'good').hexdigest(), source='manual',
                        reason='', fails=0, regions=regions)
            report.write_text(json.dumps(data))
            note, ready = status()
            self.assertTrue(ready, note)
            self.assertIn('已固定：匿名', note)
            self.assertIn('地区符合 1 · 不符 1 · 未知 1 · 排除 1', note)
            self.assertEqual(outer['_pool'], {'good'})
            self.assertNotIn('good', note)
            inventory['good'][0] = ('other-provider', dict(name='good', type='Http'))
            self.assertFalse(status()[1])
            inventory['good'][0] = ('feed', dict(name='good', type='Http'))
            report.write_text(json.dumps(dict(data, at=int(time.time()) - 151)))
            self.assertFalse(status()[1])
            self.assertFalse(outer['_pool'])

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
            rows = [row(47898, 41), row(47899, 42), row(8888, 41), row(47891, 43),
                    row(47891, 44, '192.0.2.1')]
            self.assertEqual(diagnosis.loopback_owners([47891, 47898, 47899]), {47891: 43, 47898: 41, 47899: 42})
            self.assertEqual(diagnosis.core_listeners(None, [47898, 47899]), {47898})
            rows.extend([row(47898, 41, '0.0.0.0'), row(47899, 41)])
            self.assertFalse(diagnosis.core_listeners(None, [47898, 47899]))
            for other in [row(47891, 0), row(47891, 43), row(47891, 44), row(47891, 44, '0.0.0.0')]:
                for rows in [[other, row(47891, 43)], [row(47891, 43), other]]:
                    self.assertEqual(diagnosis.loopback_owners([47891]), {})
            for rows in [[], [row(47891, 0)], [row(47891, 43, '0.0.0.0')]]:
                self.assertEqual(diagnosis.loopback_owners([47891]), {})
            dll.return_value.GetExtendedTcpTable.side_effect = None
            dll.return_value.GetExtendedTcpTable.return_value = 5
            self.assertFalse(diagnosis.core_listeners(None, [47898, 47899]))

    def test_listener_table_retries_and_rejects_bad_sizes(self):
        data = struct.pack('<II4sIIII', 1, 2, socket.inet_aton('127.0.0.1'), socket.htons(47891), 0, 0, 43)

        def table(buf, size, *args):
            rc, length = next(responses)
            size._obj.value = length
            if not rc and buf is not None:
                buf.raw = data[:len(buf)]
            return rc

        with patch.object(diagnosis.ctypes, 'WinDLL', create=True) as dll:
            dll.return_value.GetExtendedTcpTable.side_effect = table
            responses = iter([(122, 4), (122, len(data)), (0, len(data))])
            self.assertEqual(diagnosis.loopback_owners((47891,)), {47891: 43})
            for calls in [[(0, 0)], [(122, 4)] * 3, [(122, 8 * 1024 * 1024 + 1)],
                          [(122, 3), (0, 3)], [(122, 4), (0, 4)]]:
                responses = iter(calls)
                self.assertEqual(diagnosis.loopback_owners((47891,)), {})
            with patch.object(diagnosis, 'core_pid', return_value=0):
                self.assertEqual(diagnosis.core_listeners(None, (47891,)), set())

    def test_run_marker_binds_directory_and_installed_image(self):
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        image = root / 'routemind-helper.exe'
        with patch.multiple(desktop, DATA=root, INSTALLED=image), patch.object(desktop, '_mutex_exists', return_value=True):
            self.assertFalse(desktop.running())  # Missing image, even if the session is busy.
            image.write_bytes(b'first')
            key = desktop._run_marker()
            self.assertRegex(key, r'^Local\\RouteMindHelperRun-[0-9a-f]{8}-[0-9a-f]{16}-[0-9a-f]{8}-[0-9a-f]{16}$')
            image.rename(root / 'old.exe')
            image.write_bytes(b'second')
            second = desktop._run_marker()
            self.assertNotEqual(second, key)
            other = root / 'other'
            other.mkdir()
            with patch.object(desktop, 'DATA', other):
                self.assertNotEqual(desktop._run_marker(), second)

    def test_helper_state_distinguishes_foreign_sessions(self):
        with patch.object(desktop, '_session_busy', return_value=True) as busy:
            self.assertEqual(desktop.helper_state('', False), '助手未安装')
            self.assertEqual(desktop.helper_state('24', True), '助手 24 运行中')
            busy.assert_not_called()
            self.assertEqual(desktop.helper_state('24', False), '助手 24 会话占用，实例未确认')
            busy.return_value = False
            self.assertEqual(desktop.helper_state('24', False), '助手 24 已停止')

    def test_helper_lock_and_listener_marker_are_distinct(self):
        session = r'Local\RouteMindHelper'
        marker = r'Local\TestInstalledRun'
        with patch.object(desktop.ctypes, 'WinDLL', create=True) as dll, \
                patch.object(desktop, '_run_marker', return_value=marker) as identity:
            kernel = dll.return_value
            kernel.OpenMutexW.side_effect = [555, 556]
            self.assertTrue(desktop.running())
            self.assertEqual([c.args for c in kernel.OpenMutexW.call_args_list],
                             [(0x00100000, False, session), (0x00100000, False, marker)])
            self.assertEqual([c.args[0].value for c in kernel.CloseHandle.call_args_list], [555, 556])
            identity.reset_mock()
            kernel.OpenMutexW.side_effect = [0]
            self.assertFalse(desktop.running())
            identity.assert_not_called()
            self.assertEqual(kernel.CloseHandle.call_count, 2)
            kernel.OpenMutexW.side_effect = [557, 0]
            self.assertFalse(desktop.running())
            self.assertEqual(kernel.CloseHandle.call_args.args[0].value, 557)
            kernel.OpenMutexW.side_effect = [OSError, AttributeError]
            self.assertFalse(desktop.running())
            self.assertFalse(desktop.running())
        with patch.object(diagnosis, 'loopback_owners') as owners, patch.object(desktop, '_mutex_exists') as exists:
            for ports in [{}, {47891: 0}, {47898: 43}]:
                owners.return_value = ports
                self.assertFalse(desktop.override_ready())
            exists.assert_not_called()
            owners.return_value = {47891: 43}
            exists.return_value = True
            self.assertTrue(desktop.override_ready())
            owners.assert_called_with((47891,))
            exists.assert_called_once_with(r'Local\RouteMindHelperOverride47891-43')
            exists.return_value = False
            self.assertFalse(desktop.override_ready())
            exists.side_effect = OSError
            self.assertFalse(desktop.override_ready())
            owners.side_effect = AttributeError
            self.assertFalse(desktop.override_ready())

    def test_copy_requires_current_running_and_serving_helper(self):
        with patch.object(desktop, 'installed') as version, patch.object(desktop, 'running') as live, \
                patch.object(desktop, 'override_ready') as ready:
            for version.return_value in ['', 'old', desktop.VERSION]:
                for live.return_value in [False, True]:
                    for ready.return_value in [False, True]:
                        self.assertEqual(desktop.can_copy_override(), version.return_value == desktop.VERSION
                                         and live.return_value and ready.return_value)


class ProbeStateTests(unittest.TestCase):
    def setUp(self):
        self.root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(patch.object(ai_pools.time, 'time', return_value=1000))
        self.group = 'RM-Magpie-Claude'
        self.path = self.root / (self.group + '.json')
        self.report = self.root / (self.group + '.probe.json')
        self.sample = dict(at=1000, route=hashlib.sha256(b'node').hexdigest(), reason='', fails=0)

    def probe(self, node='node', **changes):
        self.report.write_text(json.dumps(dict(self.sample, **changes)), encoding='utf-8')
        return ai_pools._probe_state(self.report, node)

    def test_report_drives_both_note_and_color(self):
        for source, label in [('manual', '指定目标'), ('default', '官方目标'),
                              ('learned', '实际目标'), ('unknown', '最近检测')]:
            with self.subTest(source=source):
                self.assertEqual(self.probe(source=source, at=851), (label + '：HTTPS 可达', True))
                self.assertEqual(self.probe(source=source, reason='超时', fails=3),
                                 (label + '：超时（连续 3 次）', False))
                self.assertEqual(ai_pools.probe_note(self.report, 'node'), label + '：超时（连续 3 次）')
        self.assertEqual(self.probe(source='bootstrap'), ('临时出口：HTTPS 可达，等待学习专线目标', True))
        self.assertEqual(self.probe(source='bootstrap', reason='超时'), ('初始联网检测：超时', False))
        reject = hashlib.sha256(b'REJECT').hexdigest()
        self.assertEqual(self.probe('REJECT', route=reject), ('', None))
        self.assertEqual(self.probe('REJECT', route=reject, reason='未完成'), ('最近检测：未完成', False))

    def test_missing_malformed_stale_or_unmatched_reports_are_unknown(self):
        self.assertEqual(ai_pools._probe_state(self.report, 'node'), ('', None))
        for changes in [dict(at=850), dict(at=1001), dict(at='1000'), dict(at=float('nan')),
                        dict(reason=1), dict(fails=True), dict(fails=1.0), dict(fails=-1),
                        dict(fails=1), dict(source=[]), dict(route='other')]:
            with self.subTest(changes=changes):
                self.assertEqual(self.probe(**changes), ('', None))
        for node in ['', None, 0, 'different']:
            self.assertEqual(self.probe(node), ('', None))
        for raw in ['{', '[]', '{"at":1e999}', '{"at":Infinity}',
                    *(json.dumps({k: v for k, v in self.sample.items() if k != key}) for key in self.sample)]:
            self.report.write_text(raw, encoding='utf-8')
            self.assertEqual(ai_pools._probe_state(self.report, 'node'), ('', None))

    def test_attach_discards_stale_health_and_respects_pool_version(self):
        group, auto = self.group, self.group + ai_pools.AUTO
        outer = dict(all=[auto, 'node'], now=auto)
        proxies = {group: outer, group + '-v3': {}, auto: dict(now='node')}
        inventory = {'node': [('feed', dict(name='node', type='Http'))]}

        def attach():
            ai_pools.attach(proxies, group, inventory, self.root)
            return outer['_probe'], outer['_healthy']

        self.probe()
        success = ('最近检测：HTTPS 可达', True)
        self.assertEqual(attach(), success)  # v3 allows automatic settings without a file.
        approved = outer['_eligible']['node']
        self.assertIn('node', outer['_pool'])
        self.path.write_text('{"target":""}', encoding='utf-8')
        os.utime(self.report, (1000000000, 1000000000))
        self.assertEqual(attach(), ('', None))
        os.utime(self.path, (1000000000, 1000000000))
        self.assertEqual(attach(), success)
        self.probe(reason='超时', fails=1)
        self.assertEqual(attach(), ('最近检测：超时（连续 1 次）', False))
        for change in [dict(at=850), dict(route='other')]:
            self.probe(**change)
            self.assertEqual(attach(), ('', None))
            self.probe()
            self.assertEqual(attach(), success)
        self.report.unlink()
        self.assertEqual(attach(), ('', None))
        for config in [dict(target='https://relay.example'), dict(target='', excluded=[{}]),
                       dict(target='', excluded='node')]:
            self.path.write_text(json.dumps(config), encoding='utf-8')
            self.probe()
            self.assertEqual(attach(), ('', None))
            self.assertIsNone(outer['_pool'])
        self.path.write_text(json.dumps(dict(target='', excluded=[approved])), encoding='utf-8')
        attach()
        self.assertEqual(outer['_pool'], set())
        proxies[group + '-v2'] = proxies.pop(group + '-v3')
        self.path.unlink()
        self.assertEqual(attach(), ('', None))
        self.assertEqual(outer['_pool'], set())
        self.path.write_text(json.dumps(dict(target='', nodes=[approved])), encoding='utf-8')
        self.probe()
        self.assertEqual(attach(), success)
        self.assertEqual(outer['_pool'], {'node'})
        inventory['node'][0] = ('new', dict(name='node', type='Http'))
        attach()
        self.assertEqual(outer['_pool'], set())

    def test_invalid_v3_config_never_activates_pool_or_fresh_probe(self):
        group, auto = self.group, self.group + ai_pools.AUTO
        outer = dict(all=[auto, 'node'], now=auto)
        proxies = {group: outer, group + '-v3': {}, auto: dict(now='node')}
        inventory = {'node': [('feed', dict(name='node', type='Http'))]}
        absent = dict(name='absent', provider='', type='Http')

        def check(config, editable):
            with self.subTest(config=config):
                self.path.write_text(json.dumps(config), encoding='utf-8')
                self.probe()
                ai_pools.attach(proxies, group, inventory, self.root)
                self.assertEqual(outer['_excluded'], editable)
                self.assertIsNone(outer['_pool'])
                self.assertEqual((outer['_probe'], outer['_healthy']), ('', None))

        for fields in [{}, dict(target=None), dict(target='https://relay.example'),
                       dict(target='https://relay.example/path'), dict(target='', Target=None)]:
            check(dict(fields, excluded=[absent]), [absent])
        for invalid in [None, {}, [absent, {}], [dict(absent, name='')], [dict(absent, type=False)],
                        [dict(absent, provider='\ud800')], [dict(absent, Name='node')]]:
            check(dict(target='', excluded=invalid), [])
        check(dict(target='', excluded=[absent], EXCLUDED=[]), [])
        check(dict(target='', excluded=[absent], meta=float('nan')), [])

    def test_route_color_does_not_treat_selection_as_success(self):
        group = self.group
        outer = dict(now=group + ai_pools.AUTO)
        proxies = {group: outer}
        self.assertEqual(desktop.route_color({}, group, True), desktop.MUTED)
        self.assertEqual(desktop.route_color(proxies, group, True), desktop.MUTED)
        for health, color in [(None, desktop.MUTED), (0, desktop.MUTED), (1, desktop.MUTED),
                              (False, '#884420'), (True, desktop.TEAL)]:
            outer['_healthy'] = health
            self.assertEqual(desktop.route_color(proxies, group, True), color)
        self.assertEqual(desktop.route_color(proxies, group, False), '#884420')
        outer['now'] = 'node'
        self.assertEqual(desktop.route_color(proxies, group, True), desktop.MUTED)


class OverridePanelTests(unittest.TestCase):
    def setUp(self):
        # Exercise the real callbacks, without Tk, the system clipboard or an installed helper.
        root = Path(self.enterContext(tempfile.TemporaryDirectory()))
        self.enterContext(patch.multiple(desktop, DATA=root, PAUSE=root / 'pause-probes',
                                         HELPER=root / 'bundled.exe', INSTALLED=root / 'installed.exe'))
        desktop.HELPER.write_bytes(b'new')
        desktop.INSTALLED.write_bytes(b'new')
        self.installed = self.enterContext(patch.object(desktop, 'installed', return_value=desktop.VERSION))
        self.live = self.enterContext(patch.object(desktop, 'running', return_value=True))
        self.busy = self.enterContext(patch.object(desktop, '_session_busy', return_value=False))
        self.ready = self.enterContext(patch.object(desktop, 'override_ready', return_value=False))
        self.panel = Mock(ai_window=None, manager=None, busy=False, proxies={}, marker='')
        self.panel.group.get.return_value = 'Smart'
        self.widgets = []

        class Widget(dict):
            config = configure = dict.update

            def pack(self, **kwargs):
                pass

        def widget(parent, **options):
            item = Widget(options)
            self.widgets.append(item)
            return item

        self.panel.manage_button = Widget(state='normal')
        tk = self.enterContext(patch.object(desktop, 'tk'))
        self.enterContext(patch.object(desktop, 'ttk'))
        tk.Frame.side_effect = tk.Label.side_effect = tk.Button.side_effect = widget
        self.win = tk.Toplevel.return_value

    def matching(self, text):
        return [item for item in self.widgets if text in item.get('text', '')]

    def tick(self):
        delay, refresh = self.win.after.call_args.args
        self.assertEqual(delay, 1000)
        refresh()

    def test_edit_target_repairs_origin_without_losing_v3_exclusions(self):
        group = 'RM-Magpie-OpenAI'
        auto = group + ai_pools.AUTO
        outer = dict(all=[auto, 'current', 'other'], now=auto)
        self.panel.proxies = {group: outer, group + '-v3': {}}
        self.panel.groups = {}
        inventory = {name: [('feed', dict(name=name, type='Http'))] for name in ('current', 'other')}
        current = dict(name='current', provider='feed', type='Http')
        absent = dict(name='absent', provider='feed', type='Http')
        path = desktop.DATA / (group + '.json')
        config = dict(target='https://relay.example', excluded=[current, absent], nodes=[current])
        path.write_text(json.dumps(config), encoding='utf-8')
        ai_pools.attach(self.panel.proxies, group, inventory, desktop.DATA)
        self.assertIsNone(outer['_pool'])

        entry = desktop.ttk.Entry.return_value
        box = desktop.tk.Listbox.return_value
        desktop.Panel.edit_target(self.panel, 'OpenAI')
        entry.insert.assert_called_once_with(0, 'https://relay.example/')
        box.selection_set.assert_called_once_with(0)
        entry.get.return_value = entry.insert.call_args.args[1]
        box.curselection.return_value = (0,)
        save, = self.matching('保存')
        with patch.object(desktop.messagebox, 'showerror') as error:
            save['command']()
            error.assert_not_called()
        saved = json.loads(path.read_text(encoding='utf-8'))
        self.assertCountEqual(saved.pop('excluded'), [current, absent])
        # Repair must not turn a noncanonical v2 approval into a valid one.
        self.assertEqual(saved, dict(target='https://relay.example/'))
        outer['all'].append('absent')
        inventory['absent'] = [('feed', dict(name='absent', type='Http'))]
        ai_pools.attach(self.panel.proxies, group, inventory, desktop.DATA)
        self.assertEqual(outer['_pool'], {'other'})

    def test_magpie_override_and_proxy_buttons_are_independent(self):
        for service in desktop.MAGPIE_PORTS:
            group = 'RM-Magpie-' + service
            self.panel.proxies[group] = dict(now=group + ai_pools.GEO_AUTO, _healthy=service == 'Claude')
            self.panel.proxies[group + '-v4'] = {}
        with patch.object(desktop, 'magpie_status', side_effect=lambda p, s, ports, route: ('status:' + s, True)):
            desktop.Panel.ai_routes(self.panel)
            install, = self.matching('复制覆写地址')
            self.assertEqual(install['state'], 'disabled')
            self.assertTrue(self.matching('覆写服务未就绪'))
            self.assertEqual(self.matching('status:Claude')[0]['fg'], desktop.TEAL)
            self.assertEqual(self.matching('status:OpenAI')[0]['fg'], '#884420')
            proxies = self.matching('复制代理')
            self.assertEqual(len(proxies), 2)
            for btn, port in zip(proxies, desktop.MAGPIE_PORTS.values()):
                self.assertEqual(btn['state'], 'normal')
                btn['command']()
                self.win.clipboard_append.assert_called_with(f'http://127.0.0.1:{port}')
            self.panel.proxies['RM-Magpie-Claude']['now'] = 'fixed'
            self.ready.return_value = True
            self.tick()
            self.assertEqual(self.matching('status:Claude')[0]['fg'], desktop.MUTED)
            self.assertEqual(install['state'], 'normal')
            install['command']()
            self.win.clipboard_append.assert_called_with(desktop.MAGPIE_URL)
            self.assertEqual(self.matching('已复制覆写地址')[0]['fg'], desktop.TEAL)
            # Lose readiness between the last UI refresh and the click.
            self.ready.return_value = False
            self.win.reset_mock()
            install['command']()
            self.win.clipboard_clear.assert_not_called()
            self.win.clipboard_append.assert_not_called()
            self.assertEqual(self.matching('覆写服务未就绪，未复制')[0]['fg'], '#884420')

    def test_override_revision_requires_a_single_exact_marker(self):
        name = 'RM-覆写版本-25'
        current = dict(type='Selector', hidden=True, all=['REJECT', 'DIRECT', 'PASS'])
        for proxies, expected in [
            ({}, ''), ({'RM-覆写版本-0': {}, 'RM-覆写版本-025': {}}, ''),
            ({name: current, 'RM-覆写版本-custom': {}, 'RM-覆写版本-+25': {}}, 'v25.2'),
            ({name: dict(current, all=['DIRECT'])}, 'v25'),
            ({name: dict(current, all=['DIRECT', 'REJECT'])}, 'v25'),
            ({name: dict(current, all=['DIRECT', 'REJECT', 'REJECT'])}, 'v25'),
            ({name: dict(all=['REJECT', 'DIRECT', 'PASS'])}, 'v25'),
            ({name: dict(current, hidden=False)}, 'v25'),
            ({name: dict(current, type='Fallback')}, 'v25'), ({name: {}}, 'v25'), ({name: None}, 'v25'),
            ({name: current, 'RM-覆写版本-24': {}}, 'v24'), ({'RM-覆写版本-24': {}}, 'v24'),
        ]:
            with self.subTest(proxies=proxies):
                self.assertEqual(desktop.override_version(proxies), expected)

    def test_management_guides_override_upgrade(self):
        for marker, probe, message in [
            ('', False, '先启动助手'), ('v24', True, '关闭旧卡片并从原始配置重载'),
            ('v24', True, desktop.OVERRIDE_REFRESH), ('v24', False, desktop.OVERRIDE_REFRESH),
            ('v25', True, desktop.OVERRIDE_REFRESH), ('v25', False, desktop.OVERRIDE_REFRESH),
            ('v25.2', True, '已检测到 v25.2 覆写'), ('v25.2', False, '未检测到测速分组'),
        ]:
            with self.subTest(marker=marker, probe=probe):
                self.widgets.clear()
                self.panel.manager = None
                self.panel.marker = marker
                self.panel.proxies = {'RM-测速': {}} if probe else {}
                desktop.Panel.manage(self.panel)
                header, = self.matching('运行中')
                self.assertEqual(header['text'].split('·')[-1].strip(), '覆写 ' + (marker or '未检测到'))
                self.assertTrue(self.matching(message))
                self.assertEqual(bool(self.matching(desktop.OVERRIDE_REFRESH)), marker in ('v24', 'v25'))

    def test_diagnosis_requires_current_override(self):
        self.panel.snapshot = ('dns', {}, 0, 'rule')
        self.panel.groups = {'Smart': []}
        self.panel.hide_names.get.return_value = False
        self.panel.updated = '12:00'
        diag = Mock(panel=self.panel, testing=False)
        for marker, message, ready in [
            ('v24', desktop.OVERRIDE_REFRESH, False),
            ('', '请检查 v25.2 覆写', False),
            ('v25', desktop.OVERRIDE_REFRESH, False),
            ('v25.2', 'v25 已取消网页竞速对照', True),
            ('v26', '请先更新面板和助手', False),
        ]:
            with self.subTest(marker=marker):
                self.panel.marker = marker
                self.panel.proxies = {}
                desktop.Diagnostic.render(diag)
                self.assertIn(message, diag.guide.config.call_args.kwargs['text'])
                self.assertIs(diag.ready, ready)
                diag.start.config.assert_called_with(state='normal' if ready else 'disabled')

    def test_management_rechecks_both_addresses_at_click_and_refresh(self):
        desktop.Panel.manage(self.panel)
        self.assertTrue(self.matching('运行中'))
        self.assertFalse(self.matching('重装助手'))
        self.assertTrue(self.matching('覆写服务未就绪'))
        main, = self.matching('复制地址')
        dns, = self.matching('复制 DNS 关闭地址')
        for btn in (main, dns):
            self.assertEqual(btn['state'], 'disabled')
        self.ready.return_value = True
        self.tick()
        self.assertFalse(self.matching('覆写服务未就绪'))
        for btn, url in [(main, desktop.OVERRIDE), (dns, desktop.DNS_OFF)]:
            self.assertEqual(btn['state'], 'normal')
            btn['command']()
            self.win.clipboard_append.assert_called_with(url)
            self.assertEqual(btn['text'], '已复制')
        self.ready.return_value = False
        self.win.clipboard_append.reset_mock()
        self.win.clipboard_clear.reset_mock()
        for btn in (main, dns):
            btn['command']()
            self.assertEqual(btn['text'], '服务未就绪')
        self.win.clipboard_clear.assert_not_called()
        self.win.clipboard_append.assert_not_called()
        self.tick()
        self.assertEqual((main['text'], dns['text']), ('复制地址', '复制 DNS 关闭地址'))
        self.assertEqual((main['state'], dns['state']), ('disabled', 'disabled'))
        self.assertTrue(self.matching('覆写服务未就绪'))

    def test_ai_management_waits_for_install_completion(self):
        self.live.return_value = False
        self.panel.manage.side_effect = lambda: desktop.Panel.manage(self.panel)
        desktop.Panel.ai_routes(self.panel)
        manage, = [item for item in self.matching('助手管理') if 'command' in item]
        self.panel.manager = Mock()
        self.panel.manager.winfo_exists.return_value = False
        with patch.object(desktop.subprocess, 'Popen'):
            desktop.Panel.execute(self.panel, '--install')
        # Even a click queued before the next AI window refresh must not reopen it.
        manage['command']()
        self.assertFalse(self.matching('复制地址'))
        self.tick()
        self.assertEqual(manage['state'], 'disabled')
        self.panel.operation.poll.return_value = 0
        self.live.return_value = True
        desktop.Panel.check_operation(self.panel)
        main, = self.matching('复制地址')
        dns, = self.matching('复制 DNS 关闭地址')
        self.assertEqual((main['state'], dns['state']), ('disabled', 'disabled'))
        self.ready.return_value = True
        self.tick()
        self.assertEqual((main['state'], dns['state']), ('normal', 'normal'))
        dns['command']()
        self.win.clipboard_append.assert_called_once_with(desktop.DNS_OFF)

    def test_same_version_different_build_offers_reinstall(self):
        desktop.INSTALLED.write_bytes(b'old')  # Same length as the bundled helper.
        for live in (True, False):
            with self.subTest(live=live):
                self.panel.manager = None
                self.widgets.clear()
                self.live.return_value = live
                desktop.Panel.manage(self.panel)
                self.assertEqual(self.matching('复制地址')[0]['state'], 'disabled')
                reinstall, = [item for item in self.matching('重装助手') if 'command' in item]
                reinstall['command']()
                self.panel.execute.assert_called_once_with('--install')
                self.panel.execute.reset_mock()

    def test_management_does_not_offer_addresses_when_stopped(self):
        self.live.return_value = False
        for version, busy, text in [(desktop.VERSION, False, '已停止'), ('', False, '助手未安装'),
                                    (desktop.VERSION, True, '会话占用，实例未确认')]:
            self.installed.return_value = version
            self.busy.return_value = busy
            self.panel.manager = None
            self.widgets.clear()
            desktop.Panel.manage(self.panel)
            header, = self.matching(text)
            self.assertEqual(header['text'].split('·')[0].strip(), f'助手 {version} {text}' if version else text)
            self.assertTrue(self.matching('启动助手' if version else '安装并启动'))
            self.assertFalse(self.matching('重装助手'))
            self.assertEqual(self.matching('复制地址')[0]['state'], 'disabled')
            self.assertFalse(any('command' in item for item in self.matching('复制 DNS 关闭地址')))
            self.ready.assert_not_called()
