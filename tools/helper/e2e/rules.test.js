// 离线规则回归：不启动内核、不使用真实节点或网络。
const assert = require('assert')
const fs = require('fs')
const path = require('path')
const source = fs.readFileSync(path.join(__dirname, '../../../overrides/smart-priority.js'), 'utf8')
const embedded = fs.readFileSync(path.join(__dirname, '../override.js'), 'utf8')
assert.strictEqual(embedded, source, '内嵌覆写必须与源覆写逐字同步')
assert(source.includes("'PASS', 'REJECT', 'DIRECT'"), '新版本标记必须区别于 v26.0–26.3')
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
assert.strictEqual(result.dns.enable, true, '保持 DNS 开启')
assert.deepStrictEqual(result.dns.nameserver, ['192.0.2.1'], '不改写原 nameserver')
assert.deepStrictEqual(result.dns['nameserver-policy']['geosite:cn'], ['https://doh.pub/dns-query', 'https://dns.alidns.com/dns-query'], 'DNS 开启时补充分流策略')
assert.deepStrictEqual(result.tun, original.tun, '不改写 TUN')
assert.deepStrictEqual(result['proxy-groups'][0], base['proxy-groups'][0], '不改写 Smart 的 LightGBM/采集设置')
const disabled = dnsOff(copy(original))
assert.deepStrictEqual(disabled.dns, { enable: false, nameserver: ['192.0.2.1'] })
assert.deepStrictEqual(disabled.tun, { enable: true, 'dns-hijack': [] })
assert.deepStrictEqual(main(copy(disabled)).dns, disabled.dns, 'DNS 关闭时覆写不改 DNS')
assert.deepStrictEqual(dnsOff(copy(disabled)), disabled)
assert.deepStrictEqual(dnsOff({}), { dns: { enable: false } })
const again = main(copy(result))
assert.deepStrictEqual(again.rules, result.rules, '重复覆写规则幂等')
assert.deepStrictEqual(again['proxy-groups'].filter(g => !/^RM-覆写版本-/.test(g.name)), result['proxy-groups'].filter(g => !/^RM-覆写版本-/.test(g.name)), '重复覆写分组幂等')
assertWellFormedNot(result.rules, '基础覆写')
assertWellFormedNot(again.rules, '重复覆写')

// ---- 纯 IP 入站域名恢复：缺省补齐，用户显式选项不覆盖 ----
assert.deepStrictEqual(result.sniffer, {
  enable: true,
  'parse-pure-ip': true,
  'force-dns-mapping': true,
  'override-destination': true,
  sniff: {
    HTTP: { ports: [80, 443], 'override-destination': true },
    TLS: { ports: [443], 'override-destination': true },
    QUIC: { ports: [443], 'override-destination': true },
  },
}, '缺少 sniffer 时启用域名恢复')
assert.deepStrictEqual(main(copy(result)).sniffer, result.sniffer, 'sniffer 配置幂等')
const userSniffer = copy(base)
userSniffer.sniffer = {
  enable: false,
  'parse-pure-ip': false,
  'force-dns-mapping': false,
  'override-destination': false,
  sniff: { TLS: { ports: [8443], 'override-destination': false } },
  'skip-domain': ['private.example'],
}
assert.deepStrictEqual(main(copy(userSniffer)).sniffer, userSniffer.sniffer, '已有 sniffer 原样保留，不覆盖用户显式设置')
const malformedSniffer = copy(base)
malformedSniffer.sniffer = 'leave-me'
assert.strictEqual(main(copy(malformedSniffer)).sniffer, 'leave-me', '异常用户 sniffer 原样保留')
const partialSniffer = copy(base)
partialSniffer.sniffer = { enable: true, sniff: { TLS: { ports: [8443] } } }
assert.deepStrictEqual(main(copy(partialSniffer)).sniffer, partialSniffer.sniffer, '仅补齐缺失的 sniffer，不扩张已有设置')

// ---- v26 分组：只有测速入口与 IDM 下载池，无 AI 专线、无网站分档 ----
const groupNames = result['proxy-groups'].map(g => g.name)
for (const removed of ['均衡优选', '大流量优选', '网页竞速', '浏览优选', 'RM-竞速入口', 'RM-Magpie-Claude', 'RM-Magpie-OpenAI', 'RM-AI-Claude']) {
  assert(!groupNames.includes(removed), '不得生成 ' + removed)
}
assert(!result.rules.some(r => /RM-Magpie-|RM-AI-|RULE-SET,rm-|网页竞速|均衡优选|大流量优选/.test(r)), '不得生成 AI/分档/竞速规则')
assert(!result.listeners.some(l => /rm-magpie|rm-race/.test(l.name)), '不得生成 AI/竞速监听')
assert(!result['rule-providers'], '不生成动态规则集 provider')
assert(result['proxy-groups'].some(g => g.name === 'RM-覆写版本-26' && g.hidden && g.proxies.join(',') === 'PASS,REJECT,DIRECT'), 'v26.4 隐藏标记正确')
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
assert(result.rules.indexOf('GEOSITE,private,DIRECT') < result.rules.findIndex(r => /^GEOSITE,geolocation-!cn,/i.test(r)), '内网规则先于国外默认路由')
const psRules = result.rules.filter(r => /PROCESS-NAME,(pwsh|powershell)\.exe/i.test(r))
assert.deepStrictEqual(psRules, [
  'PROCESS-NAME,pwsh.exe,PROXY',
  'PROCESS-NAME,powershell.exe,PROXY',
], 'PowerShell 终端规则尊重既有系统兜底组')
assertWellFormedNot(psRules, 'PowerShell 规则')
const browserRules = result.rules.filter(r => /PROCESS-NAME,(chrome|msedge|firefox|brave|opera|vivaldi)\.exe/i.test(r))
assert.strictEqual(browserRules.length, 6, '浏览器进程境外流量有 Smart 兜底')
assert(browserRules.every(r => r.endsWith(',PROXY')), '浏览器规则尊重既有系统兜底组')
assertWellFormedNot(browserRules, '浏览器规则')

const directFallback = copy(base)
directFallback.rules = ['MATCH,DIRECT']
const directFallbackOut = main(directFallback)
assert(!directFallbackOut.rules.some(r => /PROCESS-NAME,(pwsh|powershell|chrome|msedge|firefox|brave|opera|vivaldi)\.exe/i.test(r)), 'DIRECT terminal fallback must not be replaced by SMART-NEXUS process rules')

const changedFallback = copy(base)
changedFallback['proxy-groups'].push({ name: 'ALT', type: 'select', proxies: ['node'] })
changedFallback['proxy-groups'].push({ name: 'RM-覆写版本-26', type: 'select', hidden: true, proxies: ['PASS', 'REJECT', 'DIRECT'] })
changedFallback.rules = [
  'PROCESS-NAME,pwsh.exe,PROXY',
  'PROCESS-NAME,powershell.exe,PROXY',
  'PROCESS-NAME,chrome.exe,PROXY',
  'PROCESS-NAME,msedge.exe,PROXY',
  'PROCESS-NAME,firefox.exe,PROXY',
  'PROCESS-NAME,brave.exe,PROXY',
  'PROCESS-NAME,opera.exe,PROXY',
  'PROCESS-NAME,vivaldi.exe,PROXY',
  'MATCH,ALT',
]
const changedFallbackOut = main(changedFallback)
const movedProcessRules = changedFallbackOut.rules.filter(r => /PROCESS-NAME,(pwsh|powershell|chrome|msedge|firefox|brave|opera|vivaldi)\.exe/i.test(r))
assert.strictEqual(movedProcessRules.length, 8, 'managed process block is rebuilt once after terminal fallback changes')
assert(movedProcessRules.every(r => r.endsWith(',ALT')), 'managed process block follows the new terminal fallback')
assert(!changedFallbackOut.rules.some(r => /PROCESS-NAME,(pwsh|powershell|chrome|msedge|firefox|brave|opera|vivaldi)\.exe.*PROXY/i.test(r)), 'stale managed process rules for the old fallback are removed')

const legacyFallback = copy(base)
legacyFallback['proxy-groups'].push({ name: 'ALT', type: 'select', proxies: ['node'] })
legacyFallback['proxy-groups'].push({ name: 'RM-覆写版本-26', type: 'select', hidden: true, proxies: ['PASS', 'DIRECT', 'REJECT'] })
legacyFallback.rules = [
  'PROCESS-NAME,pwsh.exe,PROXY',
  'PROCESS-NAME,powershell.exe,PROXY',
  'MATCH,ALT',
]
const legacyFallbackOut = main(legacyFallback)
assert.deepStrictEqual(legacyFallbackOut.rules.filter(r => /^PROCESS-NAME,/.test(r)), [
  'PROCESS-NAME,pwsh.exe,PROXY', 'PROCESS-NAME,powershell.exe,PROXY',
  'PROCESS-NAME,pwsh.exe,ALT', 'PROCESS-NAME,powershell.exe,ALT',
  'PROCESS-NAME,chrome.exe,ALT', 'PROCESS-NAME,msedge.exe,ALT',
  'PROCESS-NAME,firefox.exe,ALT', 'PROCESS-NAME,brave.exe,ALT',
  'PROCESS-NAME,opera.exe,ALT', 'PROCESS-NAME,vivaldi.exe,ALT',
], '旧修订的散落用户进程规则不被归为旧块')

const guardedFallback = copy(base)
guardedFallback.rules = [
  'GEOSITE,geolocation-!cn,PROXY',
  'DOMAIN,exception.example,DIRECT',
  'MATCH,PROXY',
]
const guardedOut = main(guardedFallback)
assert(guardedOut.rules.indexOf('GEOSITE,geolocation-!cn,PROXY') < guardedOut.rules.indexOf('DOMAIN,exception.example,DIRECT'), '通用国外兜底不抢占用户后续例外')
assert(guardedOut.rules.indexOf('DOMAIN,exception.example,DIRECT') < guardedOut.rules.indexOf('PROCESS-NAME,pwsh.exe,PROXY'), '进程规则放在用户例外之后、MATCH 之前')
assert(guardedOut.rules.indexOf('PROCESS-NAME,vivaldi.exe,PROXY') < guardedOut.rules.indexOf('MATCH,PROXY'), '进程规则位于终端兜底之前')

const genericTerminal = copy(base)
genericTerminal.rules = ['GEOSITE,geolocation-!cn,PROXY', 'MATCH,PROXY']
const genericOut = main(genericTerminal)
assert.deepStrictEqual(genericOut.rules.slice(-10), [
  'PROCESS-NAME,pwsh.exe,PROXY', 'PROCESS-NAME,powershell.exe,PROXY',
  'PROCESS-NAME,chrome.exe,PROXY', 'PROCESS-NAME,msedge.exe,PROXY',
  'PROCESS-NAME,firefox.exe,PROXY', 'PROCESS-NAME,brave.exe,PROXY',
  'PROCESS-NAME,opera.exe,PROXY', 'PROCESS-NAME,vivaldi.exe,PROXY',
  'GEOSITE,geolocation-!cn,PROXY', 'MATCH,PROXY',
], '进程规则先于通用 geosite 兜底')

const customRules = copy(base)
customRules.rules = ['GEOSITE,cn,DIRECT', 'MATCH,PROXY']
const customRulesOut = main(customRules)
for (const rule of ['GEOSITE,private,DIRECT', 'IP-CIDR,192.168.0.0/16,DIRECT,no-resolve']) {
  assert(customRulesOut.rules.includes(rule), '用户已有国内规则时仍保护内网：' + rule)
  assert(customRulesOut.rules.indexOf(rule) < customRulesOut.rules.indexOf('PROCESS-NAME,msedge.exe,PROXY'))
}
assert(customRulesOut.rules.indexOf('PROCESS-NAME,msedge.exe,PROXY') < customRulesOut.rules.indexOf('MATCH,PROXY'))
assert.deepStrictEqual(main(copy(customRulesOut)).rules, customRulesOut.rules, '用户规则与进程兜底顺序幂等')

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

// ---- DNS 分流（26.2）----
const dnsBase = { enable: true, 'enhanced-mode': 'fake-ip', nameserver: ['https://doh.pub/dns-query'], fallback: [] }
const withDns = copy(base)
withDns.dns = copy(dnsBase)
const dnsOut = main(copy(withDns))
const pol = dnsOut.dns['nameserver-policy']
assert.deepStrictEqual(pol['geosite:private'], ['system'], '内网域名走系统解析')
assert.deepStrictEqual(pol['geosite:cn'], ['https://doh.pub/dns-query', 'https://dns.alidns.com/dns-query'], '国内域名走国内 DoH')
assert.deepStrictEqual(pol['geosite:geolocation-!cn'], ['https://8.8.8.8/dns-query#SMART-NEXUS', 'https://8.8.4.4/dns-query#SMART-NEXUS'], '代理域名经 SMART-NEXUS 解析')
assert.deepStrictEqual(dnsOut.dns['direct-nameserver'], ['https://doh.pub/dns-query', 'https://dns.alidns.com/dns-query'], '直连出口用国内 DoH')
assert.deepStrictEqual(dnsOut.dns.nameserver, dnsBase.nameserver, '不改写原 nameserver')
assert.strictEqual(dnsOut.dns['enhanced-mode'], 'fake-ip', '不改写 Fake-IP')
assert.deepStrictEqual(main(copy(dnsOut)).dns, dnsOut.dns, 'DNS 分流重复覆写幂等')

const custom = copy(withDns)
custom.dns['nameserver-policy'] = { 'geosite:cn': ['https://my.doh/dns-query'], 'custom.example': ['https://x/dns-query'] }
custom.dns['direct-nameserver'] = ['system']
const customOut = main(copy(custom))
assert.deepStrictEqual(customOut.dns['nameserver-policy']['geosite:cn'], ['https://my.doh/dns-query'], '用户已有策略不被覆盖')
assert.deepStrictEqual(customOut.dns['nameserver-policy']['custom.example'], ['https://x/dns-query'], '用户自定义策略保留')
assert.deepStrictEqual(customOut.dns['direct-nameserver'], ['system'], '用户 direct-nameserver 不被覆盖')
assert.deepStrictEqual(customOut.dns['nameserver-policy']['geosite:private'], ['system'], '缺失的策略仍会补齐')

const dnsOffInput = copy(withDns)
dnsOffInput.dns = { ...dnsBase, enable: false }
assert.deepStrictEqual(main(copy(dnsOffInput)).dns, dnsOffInput.dns, 'DNS 关闭时不注入策略')
const dnsBad = copy(withDns)
dnsBad.dns = 'broken'
assert.strictEqual(main(copy(dnsBad)).dns, 'broken', 'DNS 非对象时原样保留')
const dnsBadPolicy = copy(withDns)
dnsBadPolicy.dns['nameserver-policy'] = ['not-a-map']
assert.deepStrictEqual(main(copy(dnsBadPolicy)).dns, dnsBadPolicy.dns, '策略格式异常时原样保留')
const noNexus = copy(withDns)
noNexus['proxy-groups'] = [{ name: 'PROXY', type: 'select', proxies: ['n'] }]
noNexus.proxies = copy(base.proxies)
const noNexusOut = main(copy(noNexus))
assert.deepStrictEqual(noNexusOut.dns['nameserver-policy']['geosite:cn'], ['https://doh.pub/dns-query', 'https://dns.alidns.com/dns-query'], '无 Smart 组仍保留国内解析策略')
assert.strictEqual(noNexusOut.dns['nameserver-policy']['geosite:geolocation-!cn'], undefined, '无代理组时不写代理侧解析')

const dnsOffThenMain = main(copy(disabled))
assert.strictEqual(dnsOffThenMain.dns.enable, false, 'DNS-off 之后仍保持关闭')
assert.strictEqual(dnsOffThenMain.dns['nameserver-policy'], undefined, 'DNS 关闭时不写解析策略')
