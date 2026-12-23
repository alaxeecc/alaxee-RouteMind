"""Group membership and optional per-service probe origins. No Magpie configuration or API credentials."""
import hashlib
import json
import time
from pathlib import Path
import re
import tempfile


AUTO = '-智能优选'
GEO_AUTO = '-地区优选'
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


def has_pool(proxies, group):
    return any(group + suffix in proxies for suffix in ('-v2', '-v3', '-v4'))


_NODE_FIELDS = {'name', 'provider', 'type'}


def _reject_constant(value):
    raise ValueError('Non-JSON number: ' + value)


def _pool_fields(pairs, names, *, exact=False):
    # Go matches struct fields case-insensitively, but ignores unknown fields and their contents.
    if not isinstance(pairs, tuple):
        raise ValueError('Expected pool object')
    fields = {}
    for key, value in pairs:
        name = key.casefold()
        if name in names:
            if name in fields or (exact and key != name):
                raise ValueError('Ambiguous pool fields')
            fields[name] = value
    return fields


def _read_pairs(path):
    # Preserve duplicate keys until we know the object's role. JSON arrays remain lists.
    return json.loads(path.read_text(encoding='utf-8'), object_pairs_hook=tuple,
                      parse_constant=_reject_constant)


def read_target(path):
    try:
        return origin(_pool_fields(_read_pairs(path), {'target'}, exact=True)['target'])
    except (OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError):
        return ''


def _v3_exclusions(pairs):
    items = _pool_fields(pairs, {'excluded'}, exact=True).get('excluded', [])
    if not isinstance(items, list):
        raise ValueError('Expected exclusion list')
    excluded = []
    for item in items:
        # Compare the same three identity fields as the helper, not unrelated metadata.
        node = _pool_fields(item, _NODE_FIELDS, exact=True)
        if (node.keys() != _NODE_FIELDS or not node['name'] or not node['type']
                or any(not isinstance(v, str) or re.search(r'[\ud800-\udfff]', v) for v in node.values())):
            raise ValueError('Invalid excluded node')
        excluded.append(node)
    return excluded


def _read_approvals(path):
    pairs = _read_pairs(path)
    fields = _pool_fields(pairs, {'target', 'nodes', 'excluded'})
    # Require the original spelling of v2 fields, not just a case-insensitive match.
    old = dict(pairs)
    target, nodes = old.get('target'), old.get('nodes')
    if not isinstance(target, str) or target != origin(target) or not isinstance(nodes, list) or len(nodes) > 12:
        return None

    # poolConfig decodes excluded even for v2. Go accepts null but rejects incompatible types.
    excluded = fields.get('excluded')
    if excluded is not None and not isinstance(excluded, list):
        return None
    for item in excluded or ():
        if item is None:
            continue
        values = _pool_fields(item, _NODE_FIELDS).values()
        if any(v is not None and not isinstance(v, str) for v in values):
            return None

    # An exact key set and pair count also rule out duplicate approval fields.
    approved = []
    for item in nodes:
        if not isinstance(item, tuple) or len(item) != len(_NODE_FIELDS):
            return None
        node = dict(item)
        if (node.keys() != _NODE_FIELDS or not all(isinstance(v, str) for v in node.values())
                or not node['name'] or not node['type']):
            return None
        # Escaped lone surrogates decode from JSON but cannot be written as UTF-8.
        if not any(re.search(r'[\ud800-\udfff]', v) for v in node.values()):
            approved.append(node)
    return approved


def save_target(path, target, excluded=(), pin=None):
    config = dict(target=origin(target))
    # v2 approvals and v3 exclusions share a file. Never derive approvals from v3 membership.
    try:
        approved = _read_approvals(path)
    except (FileNotFoundError, ValueError, RecursionError):
        approved = None
    if approved is not None:
        config['nodes'] = approved
    if pin is not None:
        if pin in excluded:
            raise ValueError('固定节点不能同时排除。')
        config['pin'] = pin
    if excluded:
        config['excluded'] = list(excluded)
    data = json.dumps(config, ensure_ascii=False)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        tmp = Path(stream.name)
    try:
        tmp.write_text(data, encoding='utf-8')
        tmp.replace(path)
    finally:
        tmp.unlink(missing_ok=True)


def _probe_state(path, node, config_mtime=0):
    """Derive the note and its color from the same recent, matching observation."""
    try:
        if not node or path.stat().st_mtime_ns < config_mtime:
            return '', None
        report = json.loads(path.read_text(encoding='utf-8'), parse_constant=_reject_constant)
        if not 0 <= time.time() - report['at'] < 150:
            return '', None
        if report['route'] != hashlib.sha256(node.encode()).hexdigest():
            return '', None
        reason, fails = report['reason'], report['fails']
        if not isinstance(reason, str) or type(fails) is not int or fails < 0:
            return '', None
        if not reason and (node == 'REJECT' or fails):
            return '', None
        source = report.get('source')
        if source == 'bootstrap':
            if reason:
                return '初始联网检测：' + reason, False
            return '临时出口：HTTPS 可达，等待学习专线目标', True
        label = {'learned': '实际目标', 'manual': '指定目标', 'default': '官方目标'}.get(source, '最近检测')
        if not reason:
            return label + '：HTTPS 可达', True
        suffix = f'（连续 {fails} 次）' if fails else ''
        return label + '：' + reason + suffix, False
    except (OSError, ValueError, KeyError, TypeError, AttributeError, OverflowError):
        return '', None


def probe_note(path, node):
    return _probe_state(path, node)[0]


def _region_members(proxies, group, inventory):
    marker = proxies[group + '-v4']
    names = marker.get('all')
    if (not marker.get('hidden') or marker.get('type') != 'Selector' or not isinstance(names, list)
            or len(names) != 2 or names[0] != 'REJECT' or not isinstance(names[1], str)):
        return {}
    source = proxies.get(names[1], {})
    if source.get('type') != 'Smart' or not isinstance(source.get('all'), list):
        return {}
    members = set(source['all'])
    slots = choices(proxies.get(group + GEO_AUTO, {}), inventory)
    return {name: item for name, item in slots.items() if name in members}


def _attach_regions(outer, path, node, config_mtime):
    # Only freshly reported identities can populate the displayed eligible pool.
    eligible = outer['_eligible']
    outer['_pool'] = set()
    try:
        if path.stat().st_mtime_ns < config_mtime:
            return
        report = json.loads(path.read_text(encoding='utf-8'), parse_constant=_reject_constant)
        if (not node or not 0 <= time.time() - report['at'] < 150
                or report['route'] != hashlib.sha256(node.encode()).hexdigest()):
            return
        rows = report['regions']
        for name, item in eligible.items():
            if item in outer['_excluded']:
                continue
            key = '\0'.join((name, item['provider'], item['type']))
            row = rows.get(hashlib.sha256(key.encode()).hexdigest(), {})
            code = row.get('code', '')
            if not isinstance(code, str) or not re.fullmatch('[A-Z]{2}', code) or code == 'XX':
                continue
            if row.get('allowed') is True:
                outer['_regions'][name] = code + ' · 地区符合'
                outer['_pool'].add(name)
            elif row.get('allowed') is False:
                outer['_regions'][name] = code + ' · 地区不符'
    except (OSError, ValueError, KeyError, TypeError, AttributeError, OverflowError):
        outer['_pool'].clear()
        outer['_regions'].clear()


def attach(proxies, group, inventory, directory):
    outer = proxies[group]
    v4 = group + '-v4' in proxies
    available = _region_members(proxies, group, inventory) if v4 else choices(outer, inventory)
    outer['_regions'], outer['_pin'] = {}, None
    outer['_eligible'] = available
    path = directory / (group + '.json')
    outer['_pool'] = available
    outer['_excluded'] = []
    report = directory / (group + '.probe.json')
    node = proxies.get(group + (GEO_AUTO if v4 else AUTO), {}).get('now')
    outer['_probe'], outer['_healthy'] = '', None
    config_mtime = 0
    v3 = group + '-v3' in proxies
    try:
        if v3 or v4:
            pairs = _read_pairs(path)
            # The editor needs the full list, even while repairing an invalid target.
            outer['_excluded'] = _v3_exclusions(pairs)
            cfg = _pool_fields(pairs, {'target', 'pin'}, exact=True)
            if v4 and 'pin' in cfg:
                outer['_pin'] = _v3_exclusions((('excluded', [cfg['pin']]),))[0]
        else:
            cfg = json.loads(path.read_text(encoding='utf-8'), parse_constant=_reject_constant)
        if origin(cfg['target']) != cfg['target']:
            raise ValueError
        config_mtime = path.stat().st_mtime_ns
        if v3:
            outer['_pool'] = {name for name, item in available.items() if item not in outer['_excluded']}
        elif group + '-v2' in proxies:
            nodes = cfg.get('nodes', [])
            if not isinstance(nodes, list) or len(nodes) > 12:
                raise ValueError
            outer['_pool'] = {n['name'] for n in nodes if available.get(n['name']) == n}
    except FileNotFoundError:
        if group + '-v2' in proxies:
            outer['_pool'] = set()
            return
    except (OSError, ValueError, KeyError, TypeError, AttributeError, RecursionError):
        outer['_pool'] = None
        return
    if v4:
        _attach_regions(outer, report, node, config_mtime)
    outer['_probe'], outer['_healthy'] = _probe_state(report, node, config_mtime)


def _region_status(proxies, group, listening, display):
    outer = proxies.get(group, {})
    auto = group + GEO_AUTO
    slot = proxies.get(auto, {})
    options = slot.get('all')
    node = slot.get('now')
    invalid = '请检查地区分组并重新加载 Magpie.js', False
    if (group + '-v2' in proxies or group + '-v3' in proxies or outer.get('type') != 'Selector'
            or outer.get('hidden') or outer.get('all') != [auto, 'REJECT']
            or not isinstance(options, list) or options[:1] != ['REJECT'] or node not in options):
        return invalid
    for suffix in (GEO_AUTO, '-检测', '-检测2', '-检测3', '-检测4'):
        item = proxies.get(group + suffix, {})
        if (item.get('type') != 'Selector' or not item.get('hidden') or item.get('all') != options
                or item.get('now') not in options):
            return invalid
    if not listening:
        return '未确认核心监听，请检查端口冲突后刷新', False
    if outer.get('now') != auto:
        return '专线已关闭，请选择「地区优选」', False
    pool = outer.get('_pool')
    if pool is None:
        return '配置无效，请检查专线设置', False
    excluded = sum(n in outer['_excluded'] for n in outer['_eligible'].values())
    blocked = len(outer['_regions']) - len(pool)
    unknown = len(outer['_eligible']) - excluded - len(outer['_regions'])
    counts = f'地区符合 {len(pool)} · 不符 {blocked} · 未知 {unknown} · 排除 {excluded}'
    pin = outer['_pin']
    detail = outer.get('_probe') or '等待地区核验，请检查检测通道或刷新状态'
    if node not in pool or (pin and pin != outer['_eligible'].get(node)):
        return counts + '\n' + ('当前拒绝连接' if node == 'REJECT' else '出口未核验') + ' · ' + detail, False
    mode = '已固定' if pin else '智能优选'
    return f'{mode}：{display(auto)} · {outer["_regions"][node]}\n{counts}\n{detail}', True


def status(proxies, group, listening, display):
    if group + '-v4' in proxies:
        return _region_status(proxies, group, listening, display)
    if (group + '-v3' in proxies) == (group + '-v2' in proxies):
        return '请检查分组并重载覆写', False
    marker = proxies.get(group + '-v3', proxies.get(group + '-v2'))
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
    pool = outer.get('_pool')
    if pool is None:
        return '检测配置无效，请重新保存检测地址', False
    if not pool:
        if group + '-v2' in proxies:
            return '请更新并重载 Magpie.js 以启用全组优选', False
        if outer.get('_eligible') and outer.get('_excluded'):
            return '已排除组内全部节点，请调整专线设置', False
        return '组内没有可识别的节点，请检查订阅并重载', False
    note = outer.get('_probe')
    detail = '\n' + note if note else ''
    if node == 'REJECT':
        return f'组内 {len(pool)} 个节点，等待检测通过，当前拒绝连接' + detail, False
    if node not in pool:
        return '当前节点已失效，等待助手更新', False
    return f'智能优选：{display(auto)}（{len(pool)} 个节点）' + detail, True
