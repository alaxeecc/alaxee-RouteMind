// 离线规则回归：不启动内核、不使用真实节点或网络。
const assert = require('assert')
const fs = require('fs')
const path = require('path')
const source = fs.readFileSync(path.join(__dirname, '../../../overrides/smart-priority.js'), 'utf8')
const main = new Function(source + ';return main')()
const base = {
  proxies: [{ name: 'node', type: 'http', server: '127.0.0.1', port: 1 }],
  'proxy-groups': [
    { name: 'SMART-NEXUS', type: 'smart', proxies: ['node'] },
    { name: 'PROXY', type: 'select', proxies: ['SMART-NEXUS'] },
  ],
  rules: ['MATCH,PROXY'],
}
const copy = x => JSON.parse(JSON.stringify(x))
// Mihomo 的 NOT 只能含一个子规则，否则内核拒绝加载（not rule must contain one rule）。
// 返回每条规则里每个 NOT 的直接子规则列表，供断言使用。
const notChildren = (rule) => {
  const out = []
  const re = /\(NOT,/g
  let m
  while ((m = re.exec(rule))) {
    const start = rule.indexOf('(', m.index + 4)
    if (start < 0) continue
    let depth = 0
    let end = -1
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
      assert.strictEqual(kids.length, 1, label + '：NOT 只能含一个子规则，实际 ' + kids.length + ' 个：' + r)
    }
  }
}
const dnsOff = new Function(fs.readFileSync(path.join(__dirname, '../DNS-off.js'), 'utf8') + ';return main')()
const original = { ...copy(base), dns: { enable: true, nameserver: ['192.0.2.1'] }, tun: { enable: true, 'dns-hijack': ['any:53'] } }
const normal = main(copy(original))
assert.deepStrictEqual(normal.dns, original.dns)
assert.deepStrictEqual(normal.tun, original.tun)
const disabled = dnsOff(copy(original))
assert.deepStrictEqual(disabled.dns, { enable: false, nameserver: ['192.0.2.1'] })
assert.deepStrictEqual(disabled.tun, { enable: true, 'dns-hijack': [] })
assert.deepStrictEqual(main(copy(disabled)), dnsOff(copy(normal)))
assert.deepStrictEqual(dnsOff(copy(disabled)), disabled)
assert.deepStrictEqual(dnsOff({}), { dns: { enable: false } })
const result = main(copy(base))
assert(result['proxy-groups'].filter(g => g.type === 'smart').every(g => g.collectdata === true), '所有 Smart 组必须开启数据采集')
assert(result['proxy-groups'].filter(g => g.type === 'smart').every(g => g.uselightgbm === true), '所有 Smart 组必须启用 LightGBM')
const again = main(copy(result))
assert.deepStrictEqual(again.rules, result.rules, '重复覆写不应重复插入规则')
assertWellFormedNot(result.rules, '基础覆写')
assertWellFormedNot(again.rules, '重复覆写')

const reservedLikeGroups = copy(base)
reservedLikeGroups['proxy-groups'].push(
  { name: 'RM-RouteMind-ProviderConflict-user-group', type: 'select', proxies: ['node'] },
  { name: 'RM-覆写版本-custom', type: 'select', proxies: ['node'] },
  { name: 'RM-覆写版本-+24', type: 'select', proxies: ['node'] },
  { name: 'RM-覆写版本-22', type: 'select', proxies: ['DIRECT'], hidden: true },

)
const reservedLikeOut = main(reservedLikeGroups)
assert(reservedLikeOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-user-group'), '未知冲突前缀组不应被当作 RouteMind 标记删除')
assert(reservedLikeOut['proxy-groups'].some(x => x.name === 'RM-覆写版本-custom'), '非数字版本前缀组不应被删除')
assert(reservedLikeOut['proxy-groups'].some(x => x.name === 'RM-覆写版本-+24'), '非规范版本名不应被当作 RouteMind 标记删除')
assert(!reservedLikeOut['proxy-groups'].some(x => x.name === 'RM-覆写版本-22'), '旧 RouteMind 数字版本标记应被更新')
assert.strictEqual(reservedLikeOut['proxy-groups'].filter(x => /^RM-覆写版本-\d+$/.test(x.name)).length, 1, '只保留一个 RouteMind 数字版本标记')

const originalConsoleLog = console.log
const malformedGroups = { ...copy(base), 'proxy-groups': { owned: ['keep-me'] }, rules: ['MATCH,PROXY'] }
const malformedRules = { ...copy(base), rules: { owned: ['keep-me'] } }
const malformedRulesBefore = copy(malformedRules.rules)
const malformedConfigLogs = []
console.log = message => malformedConfigLogs.push(String(message))
let malformedRulesOut
try {
  assert.deepStrictEqual(main(malformedGroups), malformedGroups, 'proxy-groups 非数组时必须原样保留并跳过覆写')
  malformedRulesOut = main(malformedRules)
  assert.deepStrictEqual(malformedRulesOut.rules, malformedRulesBefore, 'rules 非数组时必须保留输入容器')
  assert(malformedRulesOut['proxy-groups'].some(x => x.name === 'RM-覆写版本-25'), 'rules 容器无效时仍可报告已检查的 v25 provider 状态')
  assert.strictEqual(main(null), null, '非对象配置应原样返回')
} finally {
  console.log = originalConsoleLog
}
assert(malformedConfigLogs.some(message => message.includes('proxy-groups 格式不是数组')), '无效 proxy-groups 必须明确提示')
assert(malformedConfigLogs.some(message => message.includes('rules 格式不是数组')), '无效 rules 必须明确提示')
assert(malformedConfigLogs.some(message => message.includes('规则容器无效：保留输入值')), 'rules 无效时必须提示跳过自动规则注入')
assert(malformedConfigLogs.some(message => message.includes('配置不是对象')), '非对象根配置必须 fail closed')

const expectedProviders = {
  'rm-medium': { type: 'http', behavior: 'domain', format: 'text', url: 'http://127.0.0.1:47891/medium.txt', path: './ruleset/rm-medium.txt', interval: 600, proxy: 'DIRECT' },
  'rm-heavy': { type: 'http', behavior: 'domain', format: 'text', url: 'http://127.0.0.1:47891/heavy.txt', path: './ruleset/rm-heavy.txt', interval: 600, proxy: 'DIRECT' },
}
for (const [name, expected] of Object.entries(expectedProviders)) {
  assert.deepStrictEqual(result['rule-providers'][name], expected, '缺少的 provider 应安装 RouteMind 本机动态列表配置')
}

const compatibleProviders = copy(base)
compatibleProviders['rule-providers'] = copy(expectedProviders)
const compatibleLogs = []
console.log = message => compatibleLogs.push(String(message))
let compatibleOut
try {
  compatibleOut = main(compatibleProviders)
} finally {
  console.log = originalConsoleLog
}
assert.deepStrictEqual(compatibleOut['rule-providers'], expectedProviders, '兼容的同名 provider 必须原样保留')
assert(!compatibleLogs.some(x => x.includes('不兼容')), '兼容 provider 不应误报冲突')

const extraFieldConflict = copy(base)
extraFieldConflict['rule-providers'] = { 'rm-medium': { ...expectedProviders['rm-medium'], header: { Authorization: 'user-value' } } }
const extraFieldOut = main(extraFieldConflict)
assert(!extraFieldOut.rules.some(x => /^RULE-SET,rm-medium,/i.test(x)), '额外 provider 配置字段也须 fail closed')
assert(extraFieldOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-rm-medium'))

// 不兼容同名 provider：保留用户定义，不注入引用它的新 RouteMind 规则，并输出供助手读取的冲突标记。
for (const name of ['rm-heavy', 'rm-medium']) {
  const providerCollision = copy(base)
  const legacyProvider = { ...expectedProviders[name], url: 'https://example.invalid/user-owned.txt' }
  providerCollision['rule-providers'] = { [name]: copy(legacyProvider) }
  const providerLogs = []
  console.log = message => providerLogs.push(String(message))
  let providerOut
  try {
    providerOut = main(providerCollision)
  } finally {
    console.log = originalConsoleLog
  }
  assert.deepStrictEqual(providerOut['rule-providers'][name], legacyProvider, '不得静默改写同名 provider')
  assert(!providerOut.rules.some(x => new RegExp('^RULE-SET,' + name + ',', 'i').test(x)), '冲突 provider 不得被新自动规则引用')
  assert(providerOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-' + name), '冲突需留下助手可读取的隐藏标记')
  assert(providerLogs.some(x => x.includes(name) && x.includes('不兼容') && x.includes('助手不会刷新')), '同名 provider 来源冲突必须明确提示')
  const repeated = main(copy(providerOut))
  assert.strictEqual(repeated['proxy-groups'].filter(x => x.name === 'RM-RouteMind-ProviderConflict-' + name).length, 1, '重复覆写不能累积冲突标记')
  const resolvedInput = copy(providerOut)
  resolvedInput['rule-providers'][name] = copy(expectedProviders[name])
  const resolved = main(resolvedInput)
  assert(!resolved['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-' + name), '冲突解除后需清理隐藏标记')
  assert(resolved.rules.some(x => new RegExp('^RULE-SET,' + name + ',', 'i').test(x)), '冲突解除后重新启用对应自动规则')
}

// 已存在的输入规则仍保留、不猜来源删除；这是用户规则，不属于新注入的 RouteMind 规则。
const existingCollisionRule = copy(base)
existingCollisionRule['rule-providers'] = { 'rm-heavy': { ...expectedProviders['rm-heavy'], url: 'https://example.invalid/user-owned.txt' } }
existingCollisionRule.rules = ['RULE-SET,rm-heavy,PROXY', 'MATCH,PROXY']
const existingCollisionOut = main(existingCollisionRule)
assert.strictEqual(existingCollisionOut.rules.filter(x => x === 'RULE-SET,rm-heavy,PROXY').length, 1, '冲突时仍须原样保留既有输入规则')
assert(existingCollisionOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-rm-heavy'), '既有冲突规则也应标记供用户检查')

// 即使基础配置缺少 Smart/助手分组，v25 版本标记也不能让助手误刷新未检查的同名 provider。
const noNexusConflict = copy(base)
noNexusConflict['proxy-groups'] = []
noNexusConflict.rules = ['RULE-SET,rm-heavy,PROXY', 'MATCH,PROXY']
const noNexusLegacy = { ...expectedProviders['rm-heavy'], url: 'https://example.invalid/no-nexus.txt' }
noNexusConflict['rule-providers'] = { 'rm-heavy': copy(noNexusLegacy) }
const noNexusOut = main(noNexusConflict)
assert.deepStrictEqual(noNexusOut['rule-providers']['rm-heavy'], noNexusLegacy, '缺少 Smart 分组时也必须保留同名 provider')
assert(noNexusOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-rm-heavy'), '缺少 Smart 分组时仍须报告 provider 冲突供助手 fail closed')
assert.strictEqual(noNexusOut.rules.filter(x => x === 'RULE-SET,rm-heavy,PROXY').length, 1, '缺少 Smart 分组时须精确保留原有冲突规则')
assert(!noNexusOut.rules.some(x => /^RULE-SET,rm-heavy,/i.test(x) && x !== 'RULE-SET,rm-heavy,PROXY'), '缺少 Smart 分组时不得新增其他指向冲突 provider 的规则')
assert.deepStrictEqual(noNexusOut['rule-providers']['rm-medium'], expectedProviders['rm-medium'], '缺少 Smart 分组时仍为无冲突的缺项安装本机 provider')
assert(!('rm-direct' in noNexusOut['rule-providers']), 'v25 已移除 rm-direct，缺少 Smart 分组时也不得再安装它')

// `proxy-groups` 字段缺失也视为没有 Smart 分组：仍审计 provider，但不能丢掉用户项或规则。
const absentGroupsConflict = copy(base)
delete absentGroupsConflict['proxy-groups']
const absentGroupsLegacy = { ...expectedProviders['rm-heavy'], url: 'https://example.invalid/no-groups.txt' }
absentGroupsConflict['rule-providers'] = { 'rm-heavy': copy(absentGroupsLegacy) }
absentGroupsConflict.rules = ['RULE-SET,rm-heavy,PROXY', 'MATCH,PROXY']
const absentGroupsOut = main(absentGroupsConflict)
assert(Array.isArray(absentGroupsOut['proxy-groups']), 'proxy-groups 字段缺失时可建立可审计的分组容器')
assert.deepStrictEqual(absentGroupsOut['rule-providers']['rm-heavy'], absentGroupsLegacy, 'proxy-groups 字段缺失时保留冲突 provider')
assert(absentGroupsOut['proxy-groups'].some(x => x.name === 'RM-覆写版本-25'), 'proxy-groups 字段缺失时仍标记已审计的 v25 状态')
assert(absentGroupsOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-rm-heavy'), 'proxy-groups 字段缺失时仍标记 provider 冲突')
assert.strictEqual(absentGroupsOut.rules.filter(x => x === 'RULE-SET,rm-heavy,PROXY').length, 1, 'proxy-groups 字段缺失时精确保留原冲突规则')
assert(!absentGroupsOut.rules.some(x => /^RULE-SET,rm-heavy,/i.test(x) && x !== 'RULE-SET,rm-heavy,PROXY'), 'proxy-groups 字段缺失时不新增冲突 provider 引用')
assert(!absentGroupsOut.rules.some(x => /^GEOSITE,geolocation-!cn,PROXY$/i.test(x)), 'proxy-groups 字段缺失时不应新增指向不存在兜底组的规则')

const noNexusMissing = copy(base)
noNexusMissing['proxy-groups'] = []
const noNexusMissingOut = main(noNexusMissing)
assert.deepStrictEqual(noNexusMissingOut['rule-providers'], expectedProviders, '缺少 Smart 分组时仍应安装缺失的本机 provider 定义')
assert(!noNexusMissingOut.rules.some(x => /^RULE-SET,rm-(?:heavy|medium|direct),/i.test(x)), '缺少 Smart 分组时只创建 provider 定义，不注入未就绪路由规则')
const noNexusAgain = main(copy(noNexusMissingOut))
assert.deepStrictEqual(noNexusAgain.rules, noNexusMissingOut.rules, '缺少 Smart 分组时重复执行也不得累积规则')
assert.deepStrictEqual(noNexusAgain['rule-providers'], expectedProviders, '缺少 Smart 分组时重复执行不得改变本机 provider 定义')

const noNexusMalformed = copy(base)
noNexusMalformed['proxy-groups'] = []
noNexusMalformed['rule-providers'] = []
const noNexusMalformedOut = main(noNexusMalformed)
assert.deepStrictEqual(noNexusMalformedOut['rule-providers'], [], '缺少 Smart 分组时也不得改写无效 provider 容器')
assert(noNexusMalformedOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-all'), '缺少 Smart 分组时仍须报告无效容器并阻止全部 provider 刷新')
assert(!noNexusMalformedOut.rules.some(x => /^RULE-SET,rm-(?:heavy|medium|direct),/i.test(x)), '缺少 Smart 分组且容器无效时不得注入 RouteMind 动态规则')
for (const [kind, invalidContainer] of [['null', null], ['string', 'user-owned'], ['number', 23], ['boolean', false]]) {
  const noNexusInvalid = copy(base)
  noNexusInvalid['proxy-groups'] = []
  noNexusInvalid['rule-providers'] = copy(invalidContainer)
  const out = main(noNexusInvalid)
  assert.deepStrictEqual(out['rule-providers'], invalidContainer, '缺少 Smart 分组时不得改写 ' + kind + ' 类型的 rule-providers 容器')
  assert(out['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-all'), '缺少 Smart 分组时 ' + kind + ' 容器必须标记全局冲突')
  assert(!out.rules.some(x => /^RULE-SET,rm-(?:heavy|medium|direct),/i.test(x)), '缺少 Smart 分组时 ' + kind + ' 容器不得注入 RouteMind 动态规则')
}

const malformedProviders = copy(base)
malformedProviders['rule-providers'] = []
const malformedLogs = []
console.log = message => malformedLogs.push(String(message))
let malformedOut
try {
  malformedOut = main(malformedProviders)
} finally {
  console.log = originalConsoleLog
}
assert.deepStrictEqual(malformedOut['rule-providers'], [], '损坏的 provider 容器不得被静默丢弃或改写')
assert(malformedOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-all'), '损坏容器应标记所有 RouteMind provider 冲突')
assert(!malformedOut.rules.some(x => /^RULE-SET,rm-(?:heavy|medium|direct),/i.test(x)), '容器损坏时不得插入引用未安装 provider 的动态规则')
assert(malformedLogs.some(x => x.includes('rule-providers 格式不是对象') && x.includes('不改写容器')), '损坏的 provider 容器必须提示并 fail closed')
const malformedAgain = main(copy(malformedOut))
assert.strictEqual(malformedAgain['proxy-groups'].filter(x => x.name === 'RM-RouteMind-ProviderConflict-all').length, 1, '无效容器全局标记重复覆写不得累积')
const repairedContainer = copy(malformedOut)
repairedContainer['rule-providers'] = copy(expectedProviders)
const repairedOut = main(repairedContainer)
assert(!repairedOut['proxy-groups'].some(x => x.name === 'RM-RouteMind-ProviderConflict-all'), 'provider 容器修复后应清除全局冲突标记')
assert(repairedOut.rules.some(x => /^RULE-SET,rm-heavy,/i.test(x)), 'provider 容器修复后重新启用动态规则')

const versionGroups = profile => profile['proxy-groups'].filter(g => /^RM-覆写版本-\d+$/.test(g.name))
const currentMarker = { name: 'RM-覆写版本-25', type: 'select', hidden: true, proxies: ['REJECT', 'DIRECT', 'PASS'] }
const legacyMarker = { ...currentMarker, proxies: ['DIRECT', 'REJECT'] }
const v250Marker = { ...currentMarker, proxies: ['DIRECT'] }
for (const profile of [result, again, reservedLikeOut]) {
  assert.deepStrictEqual(versionGroups(profile), [currentMarker], 'v25.2 只保留一个隐藏标记')
}
for (const old of [legacyMarker, v250Marker]) {
  const cleanUpgrade = copy(base)
  cleanUpgrade['proxy-groups'].push(copy(old))
  assert.deepStrictEqual(versionGroups(main(cleanUpgrade)), [currentMarker], '旧标记须升级为 v25.2 形状')
}

// v25 覆写会清理旧版竞速规则和旧标记，而不是保留旧卡片产生的不确定路径。
const stacked = copy(result)
versionGroups(stacked)[0].proxies = ['DIRECT']
const broadRace = 'AND,((NETWORK,TCP),(DST-PORT,443)),PROXY'
stacked.rules.unshift(broadRace)
stacked.rules.splice(stacked.rules.indexOf(broadRace) + 1, 0, 'DOMAIN,personal.example,DIRECT')
const stale = main(copy(stacked))
assert(stale.rules.includes(broadRace), '不删除用户原有的 443 规则')
assert.deepStrictEqual(versionGroups(stale), [currentMarker], '旧标记须升级为 v25.2 形状')
assert(stale.rules.includes('DOMAIN,personal.example,DIRECT'), '用户规则须保留')
// 竞速分组会被删除，指向它们的规则会悬空引用，必须一并清理。
const customRace = copy(base)
customRace.rules.unshift('DST-PORT,443,网页竞速')
const customRaceOut = main(customRace)
assert.deepStrictEqual(versionGroups(customRaceOut), [currentMarker], '无旧标记时仍升级版本标记')
assert(!customRaceOut.rules.includes('DST-PORT,443,网页竞速'), '指向已删除竞速分组的规则必须清理，避免悬空引用')

const heavy = result.rules.findIndex(x => /^RULE-SET,rm-heavy,/i.test(x))
const medium = result.rules.findIndex(x => /^RULE-SET,rm-medium,/i.test(x))
const match = result.rules.findIndex(x => /^MATCH,/i.test(x))
assert(!result.rules.some(x => /^RULE-SET,rm-direct,/i.test(x)), 'v25 不生成自动直连规则')
assert(heavy >= 0 && medium > heavy && match > medium, '干净基础配置中的自动规则应在兜底前，规则优先级发生变化需重新审查')
assert(!result.rules.some(x => /^DOMAIN-SUFFIX,googlevideo\.com,/i.test(x)), 'v25 不应自动插入特定网站规则')
assert(result.rules.some(x => /^RULE-SET,rm-heavy,大流量优选/i.test(x)), '保留动态大流量规则')
// 不删除用户原配置中已有的后缀规则；已有规则仍可能把流量指向大流量。
const userRule = copy(base)
userRule.rules.unshift('DOMAIN-SUFFIX,googlevideo.com,PROXY')
const userOut = main(userRule)
assert(userOut.rules.includes('DOMAIN-SUFFIX,googlevideo.com,PROXY'), '保留用户已有规则')
const explicit = copy(base)
explicit.rules.unshift('DOMAIN-SUFFIX,example.test,DIRECT')
const explicitOut = main(explicit)
const explicitIndex = explicitOut.rules.indexOf('DOMAIN-SUFFIX,example.test,DIRECT')
const explicitHeavy = explicitOut.rules.findIndex(x => /^RULE-SET,rm-heavy,/i.test(x))
assert(explicitIndex >= 0 && explicitHeavy > explicitIndex, '具体既有规则须先于自动动态规则')
assert.deepStrictEqual(main(copy(explicitOut)).rules, explicitOut.rules, '重复覆写也不能改变既有规则优先级')
const genericFallback = copy(base)
genericFallback.rules = ['GEOSITE,geolocation-!cn,PROXY', 'MATCH,PROXY']
const genericOut = main(genericFallback)
const genericIndex = genericOut.rules.findIndex(x => /^GEOSITE,geolocation-!cn,/i.test(x))
const genericHeavy = genericOut.rules.findIndex(x => /^RULE-SET,rm-heavy,/i.test(x))
assert(genericHeavy >= 0 && genericHeavy < genericIndex, '动态规则须在识别出的通用兜底规则之前')
for (const [geo, dedicatedTarget] of [['GEOSITE,geolocation-!cn,Overseas', true], ['GEOSITE,geolocation-!cn,PROXY', false]]) {
  const profile = copy(base)
  profile['proxy-groups'].push({ name: 'Overseas', type: 'select', proxies: ['node'] })
  const prior = [geo, 'GEOIP,CN,DIRECT', 'DOMAIN,personal.example,DIRECT']
  profile.rules = [...prior, 'MATCH,PROXY']
  const next = main(profile)
  assert.deepStrictEqual(next.rules.filter(r => prior.includes(r)), prior, 'user rules must keep their relative order')
  const geoIndex = next.rules.indexOf(geo)
  const idmIndex = next.rules.findIndex(r => /IDMan\.exe/i.test(r))
  const heavyIndex = next.rules.findIndex(r => /^RULE-SET,rm-heavy,/i.test(r))
  if (dedicatedTarget) {
    assert.deepStrictEqual(next.rules.slice(0, prior.length), prior, 'user routes must win before broad HTTPS matches')
  } else {
    // 指向兜底组的通用 geolocation 会吞掉 IDM 国外规则和动态名单，生成块必须排在它前面。
    assert(idmIndex >= 0 && idmIndex < geoIndex, 'IDM 规则须在通用 geolocation 兜底之前')
    assert(heavyIndex >= 0 && heavyIndex < geoIndex, '动态名单须在通用 geolocation 兜底之前')
  }
  assert.deepStrictEqual(main(copy(next)).rules, next.rules)
}
const dedicated = copy(base)
dedicated.rules = ['GEOSITE,geolocation-!cn,Overseas', 'MATCH,PROXY']
assert.strictEqual(main(dedicated).rules[0], 'GEOSITE,geolocation-!cn,Overseas')
const finalFallback = copy(base)
finalFallback['proxy-groups'].push({ name: 'ALT-FALLBACK', type: 'select', proxies: ['SMART-NEXUS'] })
finalFallback.rules = ['DOMAIN,custom.example,DIRECT', 'FINAL,ALT-FALLBACK', 'DOMAIN,after-final.example,DIRECT']
const finalOut = main(finalFallback)
const finalIndex = finalOut.rules.indexOf('FINAL,ALT-FALLBACK')
const finalHeavy = finalOut.rules.findIndex(x => /^RULE-SET,rm-heavy,/i.test(x))
const retainedFinalRules = finalOut.rules.filter(x => finalFallback.rules.includes(x))
assert.deepStrictEqual(retainedFinalRules, finalFallback.rules, 'FINAL 场景也必须保留输入规则的相对顺序')
assert(finalHeavy >= 0 && finalHeavy < finalIndex, '动态规则须置于可识别的 FINAL 兜底之前')
const finalGeoIndex = finalOut.rules.indexOf('GEOSITE,geolocation-!cn,ALT-FALLBACK')
assert(finalGeoIndex >= 0, 'FINAL 的实际目标应作为通用 geolocation fallback')
assert(finalGeoIndex < finalIndex, '自动 geolocation fallback 须位于 FINAL 之前')
assert(!finalOut.rules.includes('GEOSITE,geolocation-!cn,PROXY'), '不得用默认 PROXY 覆盖 FINAL 指定的兜底目标')
const oldDerived = copy(base)
oldDerived.rules.unshift('DOMAIN-SUFFIX,googlevideo.com,大流量优选')
const oldOut = main(oldDerived)
const oldFixed = oldOut.rules.indexOf('DOMAIN-SUFFIX,googlevideo.com,大流量优选')
const oldHeavy = oldOut.rules.findIndex(x => /^RULE-SET,rm-heavy,/i.test(x))
assert(oldFixed >= 0 && oldHeavy > oldFixed, '保留旧配置规则及其优先级，不猜来源并删除；需用干净基础配置完成迁移')
const priorGenerated = copy(base)
priorGenerated.rules = ['RULE-SET,rm-heavy,大流量优选', 'DOMAIN-SUFFIX,example.test,DIRECT', 'MATCH,PROXY']
const priorOut = main(priorGenerated)
const priorDynamic = priorOut.rules.findIndex(x => /^RULE-SET,rm-heavy,/i.test(x))
const priorUser = priorOut.rules.indexOf('DOMAIN-SUFFIX,example.test,DIRECT')
assert(priorDynamic >= 0 && priorDynamic < priorUser, '不猜测既有动态规则来源，也不自动重排旧生成配置')
// ---- v25 IDM 规则：NOT 只能含一个子规则（v25.0 的多子 NOT 会让内核拒绝加载）----
const idmHead = [
  'AND,((PROCESS-NAME,IDMan.exe),(GEOIP,CN)),DIRECT',
  'AND,((PROCESS-NAME,IDMan.exe),(GEOSITE,cn)),DIRECT',
  'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN))),(NOT,((GEOSITE,cn))),(NOT,((GEOSITE,private)))),下载优选'
]
assert.deepStrictEqual(result.rules.filter(r => /IDMan\.exe/i.test(r)), idmHead, 'IDM 国内直连、国外走下载优选，每个 NOT 只含一个子规则')
assert(!result.rules.some(r => r.includes('(NOT,((GEOIP,CN),(GEOSITE,cn)')), '不得再生成多子规则 NOT')
const resultIdm = result.rules.findIndex(r => /IDMan\.exe/i.test(r))
const resultGeo = result.rules.findIndex(r => /^GEOSITE,geolocation-!cn,/i.test(r))
assert(resultIdm >= 0 && resultIdm < resultGeo, 'IDM 规则须排在通用国外兜底之前，否则国外下载不会走下载优选')

// 旧配置升级：v25.0 多子 NOT 规则与 v24 单 NOT 规则被清理并补成当前写法；用户自己写的直连/私有网段/IDM 规则保留。
const legacyIdm = copy(base)
legacyIdm.rules = [
  'DOMAIN,keep.example,DIRECT',
  'AND,((PROCESS-NAME,IDMan.exe),(GEOIP,CN)),DIRECT',
  'AND,((PROCESS-NAME,IDMan.exe),(GEOSITE,cn)),DIRECT',
  'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN),(GEOSITE,cn),(GEOSITE,private)))),下载优选',
  'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN)))),下载优选',
  'GEOSITE,cn,DIRECT',
  'GEOIP,CN,DIRECT',
  'IP-CIDR,10.0.0.0/8,DIRECT,no-resolve',
  'MATCH,PROXY'
]
const legacyOut = main(legacyIdm)
assertWellFormedNot(legacyOut.rules, '旧配置升级')
assert(!legacyOut.rules.some(r => r.includes('(NOT,((GEOIP,CN),(GEOSITE,cn)')), '旧非法 IDM 规则必须被清理')
assert.deepStrictEqual(legacyOut.rules.filter(r => /IDMan\.exe/i.test(r)), idmHead, '旧 IDM 规则清理后补齐当前三条且不重复')
for (const keep of ['DOMAIN,keep.example,DIRECT', 'GEOSITE,cn,DIRECT', 'GEOIP,CN,DIRECT', 'IP-CIDR,10.0.0.0/8,DIRECT,no-resolve']) {
  assert.strictEqual(legacyOut.rules.filter(r => r === keep).length, 1, '用户规则不得被清理或重复：' + keep)
}
const legacyGeo = legacyOut.rules.findIndex(r => /^GEOSITE,geolocation-!cn,/i.test(r))
assert(legacyOut.rules.findIndex(r => r === idmHead[2]) < legacyGeo, '升级补齐的 IDM 国外规则也须排在通用国外兜底之前')
assert.deepStrictEqual(main(copy(legacyOut)).rules, legacyOut.rules, '升级后重复覆写保持稳定')

// 已有助手分组（第二次覆写）时 find-process-mode 仍须从 off 改为 strict，否则 PROCESS-NAME 规则不命中。
const processMode = copy(result)
processMode['find-process-mode'] = 'off'
const processModeOut = main(processMode)
assert.strictEqual(processModeOut['find-process-mode'], 'strict', '已有助手分组时也须开启进程匹配，否则 IDM 规则不生效')
assert.strictEqual(main(copy(processModeOut))['find-process-mode'], 'strict')
assert.deepStrictEqual(main(copy(processModeOut)).rules, processModeOut.rules)

// 用户自定义 IDM 规则：不属于 RouteMind 生成历史，原样保留且不再注入自动 IDM 规则。
const customIdm = copy(base)
const userIdmRule = 'AND,((PROCESS-NAME,IDMan.exe),(DST-PORT,8080)),PROXY'
customIdm.rules = [userIdmRule, 'MATCH,PROXY']
const customIdmOut = main(customIdm)
assert.deepStrictEqual(customIdmOut.rules.filter(r => /IDMan\.exe/i.test(r)), [userIdmRule], '用户自定义 IDM 规则原样保留且不重复注入')
assert.deepStrictEqual(main(copy(customIdmOut)).rules, customIdmOut.rules)

// 无助手分组（helperReady=false）：旧 IDM 规则清掉且不注入指向不存在分组的新规则。
const noHelperIdm = copy(base)
noHelperIdm['proxy-groups'] = []
noHelperIdm.rules = ['AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN),(GEOSITE,cn),(GEOSITE,private)))),下载优选', 'MATCH,PROXY']
const noHelperIdmOut = main(noHelperIdm)
assert(!noHelperIdmOut.rules.some(r => /IDMan\.exe/i.test(r) || /下载优选/.test(r)), '无助手分组时不得残留指向已删分组的 IDM 规则')

// ---- v24 竞速残留清理：分组、代理、listener、规则引用一并清掉，避免悬空引用 ----
const staleRace = copy(base)
staleRace['proxy-groups'].push(
  { name: 'RM-竞速入口', type: 'select', proxies: ['node'] },
  { name: '网页竞速', type: 'select', proxies: ['node'] },
  { name: 'RM-竞速入口-均衡', type: 'select', proxies: ['node'] },
  { name: '均衡优选', type: 'fallback', proxies: ['RM-竞速入口-均衡', 'node'] },
  { name: '用户分组', type: 'select', proxies: ['网页竞速', 'node'] }
)
staleRace.proxies.push({ name: 'rm-race', type: 'http', server: '127.0.0.1', port: 47892 })
staleRace.listeners = [
  { name: 'rm-race0', type: 'mixed', listen: '127.0.0.1', port: 47892, proxy: '网页竞速' },
  { name: 'mine', type: 'mixed', listen: '127.0.0.1', port: 7890, proxy: 'PROXY' }
]
staleRace.rules = ['DST-PORT,443,网页竞速', 'DOMAIN,x.example,RM-竞速入口', 'DOMAIN,keep.example,DIRECT', 'MATCH,PROXY']
const staleRaceOut = main(staleRace)
for (const gone of ['RM-竞速入口', 'RM-竞速入口-均衡', '网页竞速']) {
  assert(!staleRaceOut['proxy-groups'].some(g => g.name === gone), '旧竞速分组须删除：' + gone)
  for (const g of staleRaceOut['proxy-groups']) {
    assert(!Array.isArray(g.proxies) || !g.proxies.includes(gone), g.name + ' 不得残留对已删竞速分组的引用：' + gone)
  }
  assert(!staleRaceOut.rules.some(r => typeof r === 'string' && r.endsWith(',' + gone)), '不得残留指向已删竞速分组的规则：' + gone)
}
assert(!staleRaceOut.proxies.some(p => p && p.port === 47892 && p.server === '127.0.0.1'), '旧竞速代理须清理')
assert.deepStrictEqual(staleRaceOut.listeners.map(l => l.name).filter(n => n !== 'rm-probe'), ['mine'], '旧竞速 listener 须清理，用户 listener 保留')
assert(!staleRaceOut.listeners.some(l => l && l.port >= 47892 && l.port <= 47896), '旧竞速端口不得残留')
assert(staleRaceOut.rules.includes('DOMAIN,keep.example,DIRECT'), '用户规则保留')
assert.deepStrictEqual(main(copy(staleRaceOut)).rules, staleRaceOut.rules, '清理后重复覆写稳定')

// ---- rm-direct：旧版 RouteMind 装的删掉，用户自定义的保留 ----
const legacyDirectProvider = { type: 'http', behavior: 'domain', format: 'text', url: 'http://127.0.0.1:47891/direct.txt', path: './ruleset/rm-direct.txt', interval: 600, proxy: 'DIRECT' }
const legacyDirect = copy(base)
legacyDirect['rule-providers'] = { 'rm-direct': copy(legacyDirectProvider) }
legacyDirect.rules = ['RULE-SET,rm-direct,DIRECT', 'DOMAIN,keep.example,DIRECT', 'MATCH,PROXY']
const legacyDirectLogs = []
console.log = message => legacyDirectLogs.push(String(message))
let legacyDirectOut
try {
  legacyDirectOut = main(legacyDirect)
} finally {
  console.log = originalConsoleLog
}
assert(!('rm-direct' in legacyDirectOut['rule-providers']), '旧版 RouteMind 安装的 rm-direct provider 须移除')
assert(!legacyDirectOut.rules.some(r => /^RULE-SET,rm-direct,/i.test(r)), '指向旧版 rm-direct 的规则须一并清理')
assert(legacyDirectOut.rules.includes('DOMAIN,keep.example,DIRECT'), '清理 rm-direct 不得影响用户规则')
assert(legacyDirectLogs.some(x => x.includes('已移除网站级自动直连规则集 rm-direct')), '移除 rm-direct 须记录日志')
assert.deepStrictEqual(main(copy(legacyDirectOut)).rules, legacyDirectOut.rules)

const customDirectProvider = { ...legacyDirectProvider, url: 'https://example.invalid/my-direct.txt' }
const customDirect = copy(base)
customDirect['rule-providers'] = { 'rm-direct': copy(customDirectProvider) }
customDirect.rules = ['RULE-SET,rm-direct,PROXY', 'MATCH,PROXY']
const customDirectLogs = []
console.log = message => customDirectLogs.push(String(message))
let customDirectOut
try {
  customDirectOut = main(customDirect)
} finally {
  console.log = originalConsoleLog
}
assert.deepStrictEqual(customDirectOut['rule-providers']['rm-direct'], customDirectProvider, '用户自定义的 rm-direct provider 须原样保留')
assert(customDirectOut.rules.includes('RULE-SET,rm-direct,PROXY'), '用户引用自定义 rm-direct 的规则须保留')
assert(customDirectLogs.some(x => x.includes('自定义规则集 rm-direct')), '保留自定义 rm-direct 须记录日志')
assert.deepStrictEqual(main(copy(customDirectOut)).rules, customDirectOut.rules)
assertWellFormedNot(customDirectOut.rules, '自定义 rm-direct')
// 这里只验证生成列表顺序；动态规则匹配、空列表刷新后新连接的实际落点需由 Mihomo 联调验证。
const aiTemplate = fs.readFileSync(path.join(__dirname, '../ai.js'), 'utf8')
const ai = service => new Function(aiTemplate.replace('__SERVICE__', service) + ';return main')()
const services = { Claude: 'claude.ai', OpenAI: 'openai.com', OpenCode: 'opencode.ai' }
const combined = copy(original)
for (const [service, domain] of Object.entries(services)) {
  const apply = ai(service)
  const group = 'RM-AI-' + service
  const rule = `DOMAIN-SUFFIX,${domain},${group}`
  const explicit = `DOMAIN,custom.${domain},DIRECT`
  const input = { ...copy(original), rules: [explicit, 'MATCH,PROXY'] }
  for (const out of [apply(main(copy(input))), main(apply(copy(input)))]) {
    assert.strictEqual(out.rules[0], explicit)
    const pos = out.rules.indexOf(rule)
    assert(pos > 0)
    assert(out.rules.every((r, i) => !/^(RULE-SET,rm-|MATCH,|GEOSITE,geolocation-!cn,)/.test(r) || i > pos))
    assert.deepStrictEqual(out.rules.filter(r => !r.endsWith(',' + group) && !/^(GEOSITE|GEOIP|IP-CIDR|IP-CIDR6|AND,|RULE-SET,rm-)/.test(r)), [explicit, 'MATCH,PROXY'])
    assert.deepStrictEqual(apply(copy(out)), out)
    assert.deepStrictEqual(out.dns, original.dns)
    assert.deepStrictEqual(out.tun, original.tun)
  }
  apply(combined)
  assert(combined.rules.includes(rule))
  const feed = copy(base)
  feed['proxy-providers'] = { subscription: {}, unused: {} }
  feed['proxy-groups'][0] = { type: 'smart', name: 'feed', use: ['subscription'], 'exclude-filter': 'REJECT' }
  const slots = apply(feed)['proxy-groups'].filter(g => g.name === group + '-主' || g.name === group + '-备')
  assert.strictEqual(slots.length, 2)
  for (const slot of slots) {
    assert.deepStrictEqual(slot.proxies, ['REJECT'])
    assert.deepStrictEqual(slot.use, ['subscription'])
    assert(!slot['exclude-filter'])
  }
  const collision = copy(base)
  collision['proxy-groups'].push({ name: group + '-主', type: 'select', proxies: ['DIRECT'] })
  for (const bad of [null, {}, collision, { ...base, rules: {} }, { ...base, 'proxy-groups': [] }]) {
    assert.deepStrictEqual(apply(copy(bad)), bad)
  }
}
assert.strictEqual(combined.rules.filter(r => r.endsWith(',RM-AI-OpenCode')).length, 1)
assert(!normal.rules.some(r => r.includes('RM-AI-')))
const magpie = new Function(fs.readFileSync(path.join(__dirname, '../magpie.js'), 'utf8') + ';return main')()
const magpiePorts = { Claude: 47898, OpenAI: 47899 }
const userListener = { name: 'mine', port: '8000,9000-9010', type: 'mixed' }
const input = { ...copy(original), listeners: [copy(userListener)] }
for (const out of [magpie(main(copy(input))), main(magpie(copy(input)))]) {
  assert.deepStrictEqual(out.rules, normal.rules)
  assert.deepStrictEqual(out.dns, original.dns)
  assert.deepStrictEqual(out.tun, original.tun)
  assert.deepStrictEqual(out.listeners[0], userListener)
  assert.deepStrictEqual(magpie(copy(out)), out)
  assert.strictEqual(out.listeners.length, normal.listeners.length + 11)
  for (const [service, port] of Object.entries(magpiePorts)) {
    const group = 'RM-Magpie-' + service
    const get = suffix => out['proxy-groups'].find(g => g.name === group + suffix)
    assert.deepStrictEqual(out.listeners.find(l => l.port === port), {
      name: group.toLowerCase(), port, type: 'mixed', listen: '127.0.0.1', proxy: group, udp: false
    })
    assert.deepStrictEqual(get('').proxies, [group + '-地区优选', 'REJECT'])
    assert(!get('').hidden)
    assert(get('-v4').hidden)
    assert.deepStrictEqual(get('-v4').proxies, ['REJECT', 'SMART-NEXUS'])
    for (let lane = 0; lane < 4; lane++) {
      const p = 47900 + (port - 47898) * 4 + lane
      assert.deepStrictEqual(out.listeners.find(l => l.port === p), {
        name: 'rm-magpie-geo-' + p, port: p, type: 'mixed', listen: '127.0.0.1',
        proxy: group + '-检测' + (lane ? lane + 1 : ''), udp: false
      })
    }
    for (const suffix of ['-地区优选', '-检测', '-检测2', '-检测3', '-检测4']) {
      assert(get(suffix).hidden)
      assert.deepStrictEqual(get(suffix).proxies, ['REJECT', 'node'])
      assert.strictEqual(get(suffix)['empty-fallback'], 'REJECT')
    }
  }
}
assert.deepStrictEqual(magpie(copy(original)).rules, original.rules)
for (const out of [magpie(copy(combined)), ai('Claude')(magpie(copy(original)))]) {
  assert(out['proxy-groups'].some(g => g.name === 'RM-AI-Claude'))
  assert.strictEqual(out.listeners[0].proxy, 'RM-Magpie-Claude')
  assert(!out.rules.some(r => r.includes('RM-Magpie-')))
}
const subOnly = magpie({ 'proxy-providers': { feed: {}, other: {} }, 'proxy-groups': [
  { name: 'smart', type: 'smart', use: ['feed'], 'exclude-filter': 'REJECT' }
] })
assert.strictEqual(subOnly.listeners.length, 10)
for (const g of subOnly['proxy-groups'].filter(g => g.hidden && !g.name.endsWith('-v4') && g.type === 'select')) {
  assert.deepStrictEqual(g.use, ['feed'])
  assert.deepStrictEqual(g.proxies, ['REJECT'])
  assert(!g['exclude-filter'])
}
// The visible group must never expose unverified leaf choices. Its marker
// binds the hidden transport inventory to the core-filtered Smart membership.
const geoSource = { type: 'smart', name: 'custom', 'include-all-proxies': true, filter: '^A$', 'exclude-filter': '^C$', 'exclude-type': 'ss' }
const gated = magpie({ proxies: ['A','B','C'].map(name => ({name, type: 'http'})), 'proxy-groups': [copy(geoSource)] })
assert.deepStrictEqual(gated['proxy-groups'][0], geoSource)
for (const service of Object.keys(magpiePorts)) {
  const name = 'RM-Magpie-' + service
  const slot = suffix => gated['proxy-groups'].find(g => g.name === name + suffix)
  assert.deepStrictEqual(slot('').proxies, [name + '-地区优选', 'REJECT'])
  assert(!slot('').use && !slot('')['include-all-proxies'])
  assert.deepStrictEqual(slot('-v4').proxies, ['REJECT', geoSource.name])
  assert(slot('-检测').hidden && slot('-检测')['include-all-proxies'])
}
for (const override of [
  { listeners: {} }, { listeners: [null] }, { rules: 'bad' }, { proxies: {} }, { 'proxy-groups': [] },
  { 'proxy-providers': [] }, { 'proxy-providers': { 'RM-Magpie-OpenAI-v1': {} } },
  { 'proxy-groups': [...base['proxy-groups'], { name: 'RM-Magpie-OpenAI-备' }] },
  ...['', '-v2', '-v3', '-v4', '-地区优选', '-智能优选', '-检测', '-检测2', '-检测3', '-检测4'].map(s => ({ proxies: [...base.proxies, { name: 'RM-Magpie-Claude' + s }] })),
  { listeners: [{ name: 'rm-magpie-openai', port: 7654 }] },
  ...[47900, 47907, '47905-47909', 47898, '47899', '7/47899', '7,47897-47900'].map(port => ({ listeners: [{ name: 'mine', port }] })),
  ...['mixed-port', 'port', 'socks-port', 'tproxy-port', 'redir-port'].map(key => ({ [key]: '47899' })),
  { 'external-controller': '127.0.0.1:47898' }, { dns: { listen: ':47899' } }
]) {
  const invalid = { ...base, ...override }
  assert.deepStrictEqual(magpie(copy(invalid)), invalid, '冲突或输入无效时两组必须一起跳过')
}
console.log('v25 规则测试通过：独立域名覆写与 Magpie 双入口互不改写')
