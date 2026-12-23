// 离线规则回归：不启动内核、不使用真实节点或网络。
const assert = require('assert')
const fs = require('fs')
const path = require('path')
const source = fs.readFileSync(path.join(__dirname, '../../../overrides/smart-priority.js'), 'utf8')
const main = new Function(source + ';return main')()
const copy = x => JSON.parse(JSON.stringify(x))
const base = {
  proxies: [{ name: 'node', type: 'http', server: '127.0.0.1', port: 1 }],
  'proxy-groups': [
    { name: 'SMART-NEXUS', type: 'smart', proxies: ['node'], uselightgbm: true, collectdata: false },
    { name: 'PROXY', type: 'select', proxies: ['SMART-NEXUS'] },
  ],
  rules: ['MATCH,PROXY'],
}
const notChildren = (rule) => {
  const out = []
  const re = /\(NOT,/g
  let m
  while ((m = re.exec(rule))) {
    const start = rule.indexOf('(', m.index + 4)
    if (start < 0) continue
    let depth = 0, end = -1
    for (let j = start; j < rule.length; j++) {
      if (rule[j] === '(') depth++
      else if (rule[j] === ')' && --depth === 0) { end = j; break }
    }
    if (end < 0) continue
    const inner = rule.slice(start + 1, end)
    const kids = []
    depth = 0
    let k = -1
    for (let j = 0; j < inner.length; j++) {
      if (inner[j] === '(') { if (depth++ === 0) k = j }
      else if (inner[j] === ')' && --depth === 0) kids.push(inner.slice(k, j + 1))
    }
    out.push(kids)
  }
  return out
}
const assertWellFormedNot = (rules, label) => {
  for (const r of rules) {
    if (typeof r !== 'string') continue
    for (const kids of notChildren(r)) {
      assert.strictEqual(kids.length, 1, label + '：NOT 只能含一个子规则：' + r)
    }
  }
}
const dnsOff = new Function(fs.readFileSync(path.join(__dirname, '../DNS-off.js'), 'utf8') + ';return main')()
const original = { ...copy(base), dns: { enable: true, nameserver: ['192.0.2.1'] }, tun: { enable: true, 'dns-hijack': ['any:53'] } }
const result = main(copy(original))
assert.deepStrictEqual(result.dns, original.dns, '不改写 DNS')
assert.deepStrictEqual(result.tun, original.tun, '不改写 TUN')
assert.deepStrictEqual(result['proxy-groups'][0], base['proxy-groups'][0], '不改写 Smart 的 LightGBM/采集设置')
const disabled = dnsOff(copy(original))
assert.deepStrictEqual(disabled.dns, { enable: false, nameserver: ['192.0.2.1'] })
assert.deepStrictEqual(disabled.tun, { enable: true, 'dns-hijack': [] })
assert.deepStrictEqual(main(copy(disabled)), dnsOff(copy(normal = result)))
assert.deepStrictEqual(dnsOff(copy(disabled)), disabled)
assert.deepStrictEqual(dnsOff({}), { dns: { enable: false } })
const again = main(copy(result))
assert.deepStrictEqual(again.rules, result.rules, '重复覆写规则幂等')
assert.deepStrictEqual(again['proxy-groups'].filter(g => !/^RM-覆写版本-/.test(g.name)), result['proxy-groups'].filter(g => !/^RM-覆写版本-/.test(g.name)), '重复覆写分组幂等')
assertWellFormedNot(result.rules, '基础覆写')
assertWellFormedNot(again.rules, '重复覆写')

// ---- v26 分组：只有测速入口与 IDM 下载池，无 AI 专线、无网站分档 ----
const groupNames = result['proxy-groups'].map(g => g.name)
for (const removed of ['均衡优选', '大流量优选', '网页竞速', '浏览优选', 'RM-竞速入口', 'RM-Magpie-Claude', 'RM-Magpie-OpenAI', 'RM-AI-Claude']) {
  assert(!groupNames.includes(removed), '不得生成 ' + removed)
}
assert(!result.rules.some(r => /RM-Magpie-|RM-AI-|RULE-SET,rm-|网页竞速|均衡优选|大流量优选/.test(r)), '不得生成 AI/分档/竞速规则')
assert(!result.listeners.some(l => /rm-magpie|rm-race/.test(l.name)), '不得生成 AI/竞速监听')
assert(!result['rule-providers'], '不生成动态规则集 provider')
assert(result['proxy-groups'].some(g => g.name === 'RM-覆写版本-26' && g.hidden && g.proxies.join(',') === 'REJECT,DIRECT,PASS'), 'v26 隐藏标记正确')
assert.deepStrictEqual(result.listeners.filter(l => l.name === 'rm-probe'), [{ name: 'rm-probe', type: 'mixed', listen: '127.0.0.1', port: 47890, proxy: 'RM-测速', udp: false }])
assert.deepStrictEqual(result['proxy-groups'].find(g => g.name === '下载优选').proxies, ['RM-下载池', 'SMART-NEXUS'])
assert.strictEqual(result['find-process-mode'], undefined, '已有进程匹配时不改写')

// ---- 国内直连优先于通用国外兜底 ----
const cnIdx = result.rules.findIndex(r => /^GEOIP,CN,DIRECT$/i.test(r))
const geoIdx = result.rules.findIndex(r => /^GEOSITE,geolocation-!cn,/i.test(r))
assert(cnIdx >= 0 && cnIdx < geoIdx, 'GEOIP,CN,DIRECT 必须在通用国外兜底之前，否则国内 IP 在 IDM 规则前就被代理')
const idmHead = [
  'AND,((PROCESS-NAME,IDMan.exe),(GEOIP,CN)),DIRECT',
  'AND,((PROCESS-NAME,IDMan.exe),(GEOSITE,cn)),DIRECT',
  'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN))),(NOT,((GEOSITE,cn))),(NOT,((GEOSITE,private)))),下载优选'
]
assert.deepStrictEqual(result.rules.filter(r => /IDMan\.exe/i.test(r)), idmHead, 'IDM 国内直连、国外走下载优选')
const idmForeign = result.rules.findIndex(r => r === idmHead[2])
assert(idmForeign < geoIdx, 'IDM 国外规则必须在通用国外兜底之前')

// ---- 升级清理旧规则与旧标记，保留用户规则 ----
const upgrade = copy(base)
upgrade.rules = [
  'DOMAIN,keep.example,DIRECT',
  'DST-PORT,443,网页竞速',
  'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN)))),下载优选',
  'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN),(GEOSITE,cn),(GEOSITE,private)))),下载优选',
  'MATCH,PROXY'
]
upgrade['proxy-groups'].push({ name: 'RM-覆写版本-25', type: 'select', hidden: true, proxies: ['DIRECT'] })
upgrade['proxy-groups'].push({ name: 'RM-Magpie-Claude', type: 'select', proxies: ['REJECT'] })
upgrade.listeners = [{ name: 'rm-magpie-claude', port: 47898, type: 'mixed' }, { name: 'mine', port: 8000, type: 'mixed' }]
const upgraded = main(upgrade)
assert(upgraded.rules.includes('DOMAIN,keep.example,DIRECT'), '用户规则保留')
assert(!upgraded.rules.some(r => /网页竞速|\(GEOIP,CN\),\(GEOSITE,cn\)/.test(r)), '旧 Invalid/NOT 与竞速规则清理')
assert.deepStrictEqual(upgraded.rules.filter(r => /IDMan\.exe/i.test(r)), idmHead, '旧 IDM 规则补齐为当前写法')
assert(!upgraded['proxy-groups'].some(g => g.name === 'RM-覆写版本-25' || g.name === 'RM-Magpie-Claude'), '旧标记与 AI 分组清理')
assert.deepStrictEqual(upgraded.listeners.map(l => l.name), ['mine', 'rm-probe'], '旧 AI 监听清理，用户监听保留')
const upgradedAgain = main(copy(upgraded))
assert.deepStrictEqual(upgradedAgain.rules, upgraded.rules, '升级后重复覆写规则幂等')
assert.deepStrictEqual(upgradedAgain['proxy-groups'].filter(g => !/^RM-覆写版本-/.test(g.name)), upgraded['proxy-groups'].filter(g => !/^RM-覆写版本-/.test(g.name)), '升级后重复覆写分组幂等')

// ---- 用户自定义 IDM 规则优先 ----
const user = copy(base)
user.rules = ['AND,((PROCESS-NAME,IDMan.exe),(DST-PORT,8080)),PROXY', 'MATCH,PROXY']
const userOut = main(user)
assert.deepStrictEqual(userOut.rules.filter(r => /IDMan\.exe/i.test(r)), [user.rules[0]], '用户自定义 IDM 规则原样保留')

// ---- fail closed：异常配置不破坏原值 ----
const originalConsoleLog = console.log
const malformedGroups = { ...copy(base), 'proxy-groups': { owned: ['keep-me'] }, rules: ['MATCH,PROXY'] }
const malformedRules = { ...copy(base), rules: { owned: ['keep-me'] } }
const logs = []
console.log = message => logs.push(String(message))
try {
  assert.deepStrictEqual(main(malformedGroups), malformedGroups, 'proxy-groups 非数组时原样返回')
  const r = main(malformedRules)
  assert.deepStrictEqual(r.rules, malformedRules.rules, 'rules 非数组时保留容器')
  assert(r['proxy-groups'].some(g => g.name === 'RM-覆写版本-26'), 'rules 无效时仍标记 v26 已审计')
  assert.strictEqual(main(null), null, '非对象配置原样返回')
} finally {
  console.log = originalConsoleLog
}
assert(logs.some(x => x.includes('proxy-groups 格式不是数组')))
assert(logs.some(x => x.includes('rules 格式不是数组')))
assert(logs.some(x => x.includes('规则容器无效：保留输入值')))
