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
const again = main(copy(result))
assert.deepStrictEqual(again.rules, result.rules, '重复覆写不应重复插入规则')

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
  assert(malformedRulesOut['proxy-groups'].some(x => x.name === 'RM-覆写版本-24'), 'rules 容器无效时仍可报告已检查的 v24 provider 状态')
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
  'rm-direct': { type: 'http', behavior: 'domain', format: 'text', url: 'http://127.0.0.1:47891/direct.txt', path: './ruleset/rm-direct.txt', interval: 600, proxy: 'DIRECT' },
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
for (const name of ['rm-heavy', 'rm-medium', 'rm-direct']) {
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

// 即使基础配置缺少 Smart/助手分组，v24 版本标记也不能让助手误刷新未检查的同名 provider。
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
assert.deepStrictEqual(noNexusOut['rule-providers']['rm-direct'], expectedProviders['rm-direct'], '缺少 Smart 分组时仍为无冲突的缺项安装本机 provider')

// `proxy-groups` 字段缺失也视为没有 Smart 分组：仍审计 provider，但不能丢掉用户项或规则。
const absentGroupsConflict = copy(base)
delete absentGroupsConflict['proxy-groups']
const absentGroupsLegacy = { ...expectedProviders['rm-heavy'], url: 'https://example.invalid/no-groups.txt' }
absentGroupsConflict['rule-providers'] = { 'rm-heavy': copy(absentGroupsLegacy) }
absentGroupsConflict.rules = ['RULE-SET,rm-heavy,PROXY', 'MATCH,PROXY']
const absentGroupsOut = main(absentGroupsConflict)
assert(Array.isArray(absentGroupsOut['proxy-groups']), 'proxy-groups 字段缺失时可建立可审计的分组容器')
assert.deepStrictEqual(absentGroupsOut['rule-providers']['rm-heavy'], absentGroupsLegacy, 'proxy-groups 字段缺失时保留冲突 provider')
assert(absentGroupsOut['proxy-groups'].some(x => x.name === 'RM-覆写版本-24'), 'proxy-groups 字段缺失时仍标记已审计的 v24 状态')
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
const currentMarker = { name: 'RM-覆写版本-24', type: 'select', hidden: true, proxies: ['DIRECT', 'REJECT'] }
const legacyMarker = { ...currentMarker, proxies: ['DIRECT'] }
for (const profile of [result, again, reservedLikeOut]) {
  assert.deepStrictEqual(versionGroups(profile), [currentMarker], 'v24.2 只保留一个新版隐藏标记')
}
const cleanUpgrade = copy(base)
cleanUpgrade['proxy-groups'].push(copy(legacyMarker))
assert.deepStrictEqual(versionGroups(main(cleanUpgrade)), [currentMarker], '没有旧竞速规则时可直接升级')

// 模拟 v24.1 卡片先执行：通用 443 规则排在用户直连例外之前。
const stacked = copy(result)
versionGroups(stacked)[0].proxies = ['DIRECT']
const broadRace = 'AND,((NETWORK,TCP),(DST-PORT,443)),网页竞速'
assert(stacked.rules.includes(broadRace))
stacked.rules.splice(stacked.rules.indexOf(broadRace) + 1, 0, 'DOMAIN,personal.example,DIRECT')
const upgradeLogs = []
console.log = message => upgradeLogs.push(String(message))
try {
  const stale = main(copy(stacked))
  assert.deepStrictEqual(stale.rules, stacked.rules, '不能擅自重排已存在的规则')
  assert.deepStrictEqual(versionGroups(stale), [legacyMarker], '不能把旧卡片生成的规则误报为新版')
  stale['proxy-groups'].push(copy(currentMarker))
  assert.deepStrictEqual(versionGroups(main(stale)), [legacyMarker], '混合标记不能掩盖旧规则')
} finally {
  console.log = originalConsoleLog
}
assert(upgradeLogs.some(message => message.includes('关闭重复的 RouteMind.js 卡片') && message.includes('从原始配置重载')))
const customRace = copy(base)
customRace.rules.unshift('DST-PORT,443,网页竞速')
assert.deepStrictEqual(versionGroups(main(customRace)), [currentMarker], '无旧标记时不猜测用户规则来源')

const direct = result.rules.findIndex(x => /^RULE-SET,rm-direct,/i.test(x))
const heavy = result.rules.findIndex(x => /^RULE-SET,rm-heavy,/i.test(x))
const fixed = result.rules.findIndex(x => /^DOMAIN-SUFFIX,googlevideo\.com,/i.test(x))
const medium = result.rules.findIndex(x => /^RULE-SET,rm-medium,/i.test(x))
const match = result.rules.findIndex(x => /^MATCH,/i.test(x))
assert(direct >= 0 && heavy > direct && medium > heavy && match > medium, '干净基础配置中的自动规则应在兜底前，规则优先级发生变化需重新审查')
assert.strictEqual(fixed, -1, 'v24 不应自动插入特定网站规则')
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
for (const geo of ['GEOSITE,geolocation-!cn,Overseas', 'GEOSITE,geolocation-!cn,PROXY']) {
  const profile = copy(base)
  profile['proxy-groups'].push({ name: 'Overseas', type: 'select', proxies: ['node'] })
  const prior = [geo, 'GEOIP,CN,DIRECT', 'DOMAIN,personal.example,DIRECT']
  profile.rules = [...prior, 'MATCH,PROXY']
  const next = main(profile)
  assert.deepStrictEqual(next.rules.slice(0, prior.length), prior, 'user routes must win before broad HTTPS matches')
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
    assert(out.rules.every((r, i) => !/^(RULE-SET,rm-|AND,|MATCH,|GEOSITE,geolocation-!cn,)/.test(r) || i > pos))
    assert.deepStrictEqual(out.rules.filter(r => !r.endsWith(',' + group)), [explicit, ...normal.rules])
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
  assert.strictEqual(out.listeners.length, normal.listeners.length + 3)
  for (const [service, port] of Object.entries(magpiePorts)) {
    const group = 'RM-Magpie-' + service
    const get = suffix => out['proxy-groups'].find(g => g.name === group + suffix)
    assert.deepStrictEqual(out.listeners.find(l => l.port === port), {
      name: group.toLowerCase(), port, type: 'mixed', listen: '127.0.0.1', proxy: group, udp: false
    })
    assert.deepStrictEqual(get('').proxies, [group + '-智能优选', 'node'])
    assert(!get('').hidden)
    assert(get('-v3').hidden)
    for (const suffix of ['-智能优选', '-检测', '-检测2', '-检测3', '-检测4']) {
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
assert.strictEqual(subOnly.listeners.length, 2)
for (const g of subOnly['proxy-groups'].filter(g => !g.name.endsWith('-v3') && g.type === 'select')) {
  assert.deepStrictEqual(g.use, ['feed'])
  assert.deepStrictEqual(g.proxies, [g.hidden ? 'REJECT' : g.name + '-智能优选'])
  assert(!g['exclude-filter'])
}
for (const override of [
  { listeners: {} }, { listeners: [null] }, { rules: 'bad' }, { proxies: {} }, { 'proxy-groups': [] },
  { 'proxy-providers': [] }, { 'proxy-providers': { 'RM-Magpie-OpenAI-v1': {} } },
  { 'proxy-groups': [...base['proxy-groups'], { name: 'RM-Magpie-OpenAI-备' }] },
  ...['', '-v2', '-v3', '-智能优选', '-检测', '-检测2', '-检测3', '-检测4'].map(s => ({ proxies: [...base.proxies, { name: 'RM-Magpie-Claude' + s }] })),
  { listeners: [{ name: 'rm-magpie-openai', port: 7654 }] },
  ...[47898, '47899', '7/47899', '7,47897-47900'].map(port => ({ listeners: [{ name: 'mine', port }] })),
  ...['mixed-port', 'port', 'socks-port', 'tproxy-port', 'redir-port'].map(key => ({ [key]: '47899' })),
  { 'external-controller': '127.0.0.1:47898' }, { dns: { listen: ':47899' } }
]) {
  const invalid = { ...base, ...override }
  assert.deepStrictEqual(magpie(copy(invalid)), invalid, '冲突或输入无效时两组必须一起跳过')
}
console.log('v24 规则测试通过：独立域名覆写与 Magpie 双入口互不改写')
