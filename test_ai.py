import unittest

import desktop


class AIRouteTests(unittest.TestCase):
    def test_status_uses_private_display_and_respects_reject(self):
        group = 'RM-AI-OpenAI'
        primary, backup = group + '-主', group + '-备'
        proxies = {group: {'now': primary}, primary: {'now': 'private'}, backup: {'now': 'REJECT'}}

        def status():
            return desktop.ai_status(proxies, 'OpenAI', lambda slot: '匿名节点')

        self.assertIn('未检测', status())
        proxies[group + '-v1'] = {}
        self.assertNotIn('private', status())
        self.assertIn('无独立备用', status())
        proxies[group]['now'] = backup
        self.assertIn('拒绝连接', status())
        proxies[backup]['now'] = 'other'
        self.assertIn('-备 · 匿名节点', status())
        self.assertNotIn('无独立备用', status())
        proxies[group]['now'] = 'unexpected'
        self.assertIn('检查分组', status())

    def test_opt_in_urls(self):
        for service in ('Claude', 'OpenAI', 'OpenCode'):
            self.assertEqual(desktop.AI_URLS[service], f'http://127.0.0.1:47891/AI-{service}.js')
