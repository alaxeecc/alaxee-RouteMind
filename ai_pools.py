"""Local per-supplier approvals. No Magpie configuration or API credentials."""
import json
from pathlib import Path
import re
import tempfile


AUTO = '-智能优选'
LIMIT = 12
ORIGIN = re.compile(r'https://(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}/')


def origin(text):
    value = text.strip().lower()
    if not value:
        return ''
    if not value.endswith('/'):
        value += '/'
    if len(value) > 262 or not ORIGIN.fullmatch(value) or value.endswith(('.localhost/', '.local/')):
        raise ValueError('只填 https://域名，不含端口、路径、密钥或参数。')
    return value


def choices(outer, inventory):
    result = {}
    for name in outer.get('all', [])[1:]:
        matches = inventory.get(name, [])
        if (len(matches) != 1 or not name or name.upper().startswith('RM-')
                or name.upper() in ('REJECT', 'REJECT-DROP', 'PASS', 'COMPATIBLE', 'DIRECT', 'GLOBAL')):
            continue
        provider, node = matches[0]
        kind = node.get('type', '')
        if ('all' in node or node.get('name') != name or kind.lower().replace('-', '') in (
                '', 'direct', 'reject', 'rejectdrop', 'pass', 'passrule', 'compatible', 'dns',
                'smart', 'select', 'selector', 'fallback', 'urltest', 'loadbalance')):
            continue
        result[name] = dict(name=name, provider=provider, type=kind)
    return result


def read(path, available):
    try:
        cfg = json.loads(path.read_text(encoding='utf-8'))
        target = origin(cfg['target'])
        nodes = cfg['nodes']
        if not isinstance(nodes, list) or len(nodes) > LIMIT:
            raise ValueError
        return [n['name'] for n in nodes if available.get(n['name']) == n], target
    except (OSError, ValueError, KeyError, TypeError, AttributeError):
        return [], ''


def save(path, nodes, target):
    if len(nodes) > LIMIT:
        raise ValueError(f'每组最多选择 {LIMIT} 个节点。')
    data = json.dumps(dict(nodes=nodes, target=origin(target)), ensure_ascii=False)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        tmp = Path(stream.name)
    try:
        tmp.write_text(data, encoding='utf-8')
        tmp.replace(path)
    finally:
        tmp.unlink(missing_ok=True)


def attach(proxies, group, inventory, directory):
    outer = proxies[group]
    available = choices(outer, inventory)
    outer['_eligible'] = available
    outer['_approved'], _ = read(directory / (group + '.json'), available)


def status(proxies, group, listening, display):
    marker = proxies[group + '-v2']
    outer = proxies.get(group, {})
    auto = group + AUTO
    options = outer.get('all')
    active = outer.get('now')
    invalid = '请检查分组并重载覆写', False
    if (marker.get('type') != 'Selector' or not marker.get('hidden') or marker.get('all') != ['REJECT']
            or outer.get('type') != 'Selector' or outer.get('hidden') or not isinstance(options, list)
            or options[:1] != [auto] or active not in options):
        return invalid
    for slot in (auto, group + '-检测'):
        item = proxies.get(slot, {})
        if (item.get('type') != 'Selector' or not item.get('hidden')
                or item.get('all') != ['REJECT', *options[1:]] or item.get('now') not in item['all']):
            return invalid
    if not listening:
        return '未确认核心监听，请检查端口冲突后刷新', False
    if active != auto:
        if active not in outer.get('_eligible', {}):
            return invalid
        return f'已固定：{display(group)}', True
    node = proxies[auto]['now']
    approved = outer.get('_approved', [])
    if not approved:
        return ('未选候选，当前拒绝连接' if node == 'REJECT' else '候选已失效，等待助手撤回旧出口'), False
    if node == 'REJECT':
        return f'{len(approved)} 个候选，等待检测通过，当前拒绝连接', False
    if node not in approved:
        return '当前出口不在候选池，等待助手更新', False
    return f'智能优选：{display(auto)}（{len(approved)} 个候选）', True
