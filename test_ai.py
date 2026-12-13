import socket
import struct
import unittest
from pathlib import Path
from unittest.mock import patch

import desktop
import diagnosis


class AIRouteTests(unittest.TestCase):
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
