// RouteMind v25
//
// 安装（v22 起）：Clash Party「覆写」页顶部「输入覆写 URL」粘贴 http://127.0.0.1:47891/RouteMind.js → 导入 → 打开「全局启用」，
//   旧的覆写关掉「全局启用」。以后助手升级、status.txt 提示覆写需要更新时，在这张卡片上点一下刷新按钮即可。
//   这份由测速助手（第 22 版起）在本机提供
// 前提：
//   - 关掉 Clash Party「内核设置 → 使用自动 Smart 规则覆写」，可按需搭配 AI 专线和 DNS-off 覆写。
//   - 同一页面关掉「使用 1-RTT 延迟测试」（覆写改不了，Clash Party 会在覆写之后写回）。
//     开着时延迟只量「连好之后的第二个请求」，Cloudflare 节点全在 33–55 ms，相差都在 tolerance 50 以内，
//     Smart 给新网站挑节点基本按列表顺序。关掉后量的是完整新连接（几百到两千多 ms），Smart 才分得出快慢。
//   - 配合 tools/helper（测速助手 v8：测每个节点的真实下载速度 + 自动给网站分档 + 按预计时间挑节点 + 网页竞速）。
// 撤销：覆写页关掉本项的「全局启用」（并双击测速助手卸载）。
//
// 做了什么：
//   1. Use existing Smart policy preferences.
//   2. 测速助手用的分组：
//        RM-测速（隐藏）+ 测速入口 listener 127.0.0.1:47890：助手经过这里量每个节点的真实下载速度。
//        测速第1名 / RM-第2名 … RM-第6名 → RM-下载池（轮流）→ 下载优选 = select [RM-下载池, SMART-NEXUS]：给 IDM。
//        v19：下载池 3 → 6 个节点（多数节点是 Cloudflare Workers，单个节点能撑住的持续速度有限，IDM 的多条连接分到更多节点上，合计更快）；
//        下载优选由 fallback 改成 select、下载池不做健康检查：IDM 把网络跑满时，内核 5 秒的健康检查容易超时，
//        以前会因此把 IDM 整个切到 Smart 选的节点上（Smart 按网页延迟挑，下载可能只有几百 KB/s），5 分钟后才切回。
//        节点能不能用、快不快由测速助手判断（内核判定不可用的、下载时中途掉速的都不放进下载池）。
//   2b. 两个按「预计等多久」挑节点的档（预计时间 = 新连接延迟 + 典型大小 ÷ 下载速度，助手计算并填位置）：
//        均衡优选   = fallback [RM-均衡1..3, SMART-NEXUS]，典型大小 1 MB：延迟为主、兼顾速度（图片多的网站、大网页）。
//        大流量优选 = fallback [RM-大流量1..3, SMART-NEXUS]，典型大小 16 MB：速度为主、兼顾延迟（视频、大文件）。
//        哪个网站进哪一档由助手按实际下载量自动判断（2 分钟内 ≥ 3 MB → 均衡，≥ 20 MB → 大流量），
//        列表经本机 http://127.0.0.1:47891/medium.txt、/heavy.txt 提供给规则集 rm-medium、rm-heavy。
//        普通网页不归档，仍交给 Smart（按网站积累经验，出错、卡死、丢包时换节点）。
//        助手没在运行时：内核用上次缓存的列表，各位置默认是 SMART-NEXUS，跟原来一样。
//   2c. 网页连接只走原兜底分组（Smart/用户选择的节点）。v25 不再启用网页 TLS 对冲竞速、自动替补和直连竞速：
//        这些会按实时探测改写实际路径，跟 TUN、浏览器直连、白名单和 IDM 下载目标冲突时难以解释。
//   2d. 不再生成 RULE-SET,rm-direct,DIRECT。国内域名/IP/内网/本机由固定规则直连，国外目标固定走代理兜底；
//        网站级直连只保留用户自己写进原配置的规则。
//   3. 浏览器：v12 的「浏览优选」和 RM-浏览1…6 去掉（新建的 smart 分组没经验；助手挑的低延迟节点按真实建连算并不快）。
//      SMART-NEXUS 移到兜底分组（PROXY）最前面：原来选着「浏览优选」的，重载后自动回到 SMART-NEXUS。
//   4. 测速网址：http://…generate_204 改成 https://（同一网址），延迟里包含打开 https 网页必有的那次加密握手；
//      请求次数不变，不额外占 Cloudflare 额度。没写网址的分组内核默认就是 https。
//   5. 规则：先匹配用户规则；内网/本机、国内域名/IP → DIRECT；IDM 国内目标 → DIRECT、国外目标 → 下载优选；
//      已知外国域名 → 原兜底分组；其余按兜底规则。国内判断失败时由兜底代理处理，不把国内目标交给下载池。
//   6. 订阅源测速间隔 ≥ 900 秒（Cloudflare 免费额度）
//
// 版本记录：v10 视频固定走测速第1名 → 浏览器不稳；v11 浏览器全回 Smart；v12 浏览优选（助手筛节点）→ 浏览器变差；
//          v13 去掉浏览优选，改为让 Smart 看到真实建连延迟（配合关掉 1-RTT）；
//          v14 YouTube 视频数据（只限 googlevideo.com）走测速前三（fallback），网页不动；
//          v15 不再一个个网站手动加：测速助手自动发现大流量网站（规则集 rm-heavy）；
//          v16 不再只看速度或只看延迟：按预计等多久选，新增「均衡」档（图片类网站）；
//          v17 网页竞速：卡住不再干等，替补节点顶上；
//          v18 按本机收集数据：同网站同时段明显偏慢的「电信优选」类节点降权（六折，不禁用）；
//          v19 IDM 下载池 6 个节点轮流、不再被内核健康检查切到 Smart；
//          v20 直连优选：经代理常常打不开、直连验证能打开的网站改走直连（助手自动判断、自动撤回）；
//          v21 直连竞速：直连验证通过的网站，网页连接同时走直连和 Smart（覆盖「直连更快」，不只是「代理打不开」）；
//          v22 由测速助手在本机提供（导入一次网址，以后点刷新更新）；关掉 Smart 收集数据。
//          v25 不再自动添加 googlevideo.com 固定规则；保留原配置已有规则及动态分档。
//          v25 确定性分流：删除网页 TLS 竞速、网站级自动直连和自动健康排序；国内/国外目标固定分流；
//              自适应学习只决定 AI 专线和下载池的节点选择，不改变直连/代理决策。

function main(config) {
  const log = (s) => console.log('[RM] ' + s)
  if (!config || typeof config !== 'object' || Array.isArray(config)) {
    log('配置不是对象：保留原值，不执行 RouteMind 覆写')
    return config
  }
  const hasOwn = (key) => Object.prototype.hasOwnProperty.call(config, key)
  if (hasOwn('proxy-groups') && !Array.isArray(config['proxy-groups'])) {
    log('proxy-groups 格式不是数组：为避免丢弃原配置，不执行覆写')
    return config
  }
  const rulesAreArray = !hasOwn('rules') || Array.isArray(config.rules)
  if (!rulesAreArray) log('rules 格式不是数组：保留原规则容器，跳过自动规则注入')
  const isSmart = (g) => g && String(g.type || '').toLowerCase() === 'smart'
  const groups = Array.isArray(config['proxy-groups']) ? config['proxy-groups'] : []
  let rules = Array.isArray(config.rules) ? config.rules : []
  const isTerminalFallback = (r) => typeof r === 'string' && /^(?:MATCH|FINAL),/i.test(r.trim())
  const fallbackTarget = (r) => isTerminalFallback(r) ? (r.trim().split(',')[1] || '').trim() : ''
  config['proxy-groups'] = groups
  const hasGroup = (n) => groups.some((g) => g && g.name === n)

  // v25：清理旧版竞速/自动直连覆写痕迹，避免旧卡片留下不确定路径。
  // 只清理 RouteMind 自己生成过的规则（精确匹配历次 IDM 规则、目标为旧竞速分组的规则）；
  // 用户自己写的国内直连、私有网段、IDM 规则原样保留，下面的 has() 判断避免重复注入。
  const RACE_GROUPS = ['RM-竞速入口', 'RM-竞速入口-均衡', '网页竞速']
  const RACE_LISTENERS = ['rm-race0', 'rm-race1', 'rm-race2', 'rm-race-direct']
  const RACE_PROXIES = [47892, 47896]
  // RouteMind 生成过的 IDM 规则（当前写法 3 条；旧写法 2 条只清理不生成）。
  // v24 的单 NOT 写法与 v25.0 的多子 NOT 写法（内核报 not rule must contain one rule）都在旧写法里，
  // 升级时清掉再补当前写法；用户自己写的其他 IDM 规则不在表里，原样保留且不再注入自动规则。
  const IDM_CURRENT_RULES = [
    'AND,((PROCESS-NAME,IDMan.exe),(GEOIP,CN)),DIRECT',
    'AND,((PROCESS-NAME,IDMan.exe),(GEOSITE,cn)),DIRECT',
    'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN))),(NOT,((GEOSITE,cn))),(NOT,((GEOSITE,private)))),下载优选'
  ]
  const IDM_STALE_RULES = new Set([
    'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN)))),下载优选',
    'AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN),(GEOSITE,cn),(GEOSITE,private)))),下载优选'
  ])
  const IDM_MANAGED_RULES = new Set(IDM_CURRENT_RULES.concat(Array.from(IDM_STALE_RULES)))
  const RACE_TARGET_RES = RACE_GROUPS.map((name) => new RegExp(',' + name.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '$'))
  const isSkipRule = (r) => {
    if (typeof r !== 'string') return false
    const s = r.trim()
    return IDM_STALE_RULES.has(s) || RACE_TARGET_RES.some((re) => re.test(s))
  }
  if (Array.isArray(config.rules)) {
    rules = rules.filter((r) => !isSkipRule(r))
    config.rules = rules
  }
  if (Array.isArray(config.listeners)) config.listeners = config.listeners.filter((l) => !l || !RACE_LISTENERS.includes(l.name))
  if (Array.isArray(config.proxies)) config.proxies = config.proxies.filter((p) => !p || !RACE_PROXIES.includes(p.port) || p.server !== '127.0.0.1')

  // v22：不再收集数据（smart_weight_data.csv 只给人分析用，内核自己从不读它；分析已做完，网页体检由测速助手量）
  for (let i = groups.length - 1; i >= 0; i--) {
    const g = groups[i]
    if (RACE_GROUPS.includes(g?.name)) { groups.splice(i, 1); continue }
    if (isSmart(g)) {
      g.uselightgbm = true
      g.collectdata = false
    }
  }

  // ---- 测速助手分组 ----
  const PROBE = 'RM-测速'
  const TOP = ['测速第1名', 'RM-第2名', 'RM-第3名', 'RM-第4名', 'RM-第5名', 'RM-第6名']
  const POOL = 'RM-下载池'
  const DL = '下载优选'
  const TIERS = [
    { group: '均衡优选', slots: ['RM-均衡1', 'RM-均衡2', 'RM-均衡3'], set: 'rm-medium', url: 'http://127.0.0.1:47891/medium.txt' },
    { group: '大流量优选', slots: ['RM-大流量1', 'RM-大流量2', 'RM-大流量3'], set: 'rm-heavy', url: 'http://127.0.0.1:47891/heavy.txt' }
  ]
  const PROBE_PORT = 47890
  const nexus = groups.find((g) => g && g.name === 'SMART-NEXUS') || groups.find(isSmart)
  const members = (extra) => {
    const o = {}
    const ps = (Array.isArray(nexus.proxies) ? nexus.proxies : []).filter((n) => n !== nexus.name)
    if (extra.length || ps.length) o.proxies = extra.concat(ps)
    if (Array.isArray(nexus.use) && nexus.use.length) o.use = nexus.use.slice()
    for (const k of ['include-all', 'include-all-proxies', 'include-all-providers', 'filter', 'exclude-filter', 'exclude-type']) {
      if (nexus[k]) o[k] = nexus[k]
    }
    return o
  }
  const add = (g) => { if (!hasGroup(g.name)) groups.push(g) }
  // 隐藏标记供助手识别覆写版本和 provider 冲突；这些标记组不承载任何路由。
  const OVERRIDE_VERSION = 25
  const PROVIDER_CONFLICT_PREFIX = 'RM-RouteMind-ProviderConflict-'
  const ROUTEMIND_CONFLICT_MARKERS = ['all', 'rm-heavy', 'rm-medium', 'rm-direct'].map(name => PROVIDER_CONFLICT_PREFIX + name)
  // v25.1 标记形状为 REJECT,DIRECT，区别于旧 v25.0（DIRECT）和 v24 遗留（DIRECT,REJECT）；
  // 沿用组名，让旧卡片后执行时也能覆盖新标记。
  const versionName = 'RM-覆写版本-' + OVERRIDE_VERSION
  const revision = ['REJECT', 'DIRECT']
  for (let i = groups.length - 1; i >= 0; i--) {
    const g = groups[i]
    if (!g || typeof g.name !== 'string') continue
    if (!/^RM-覆写版本-\d+$/.test(g.name) && !ROUTEMIND_CONFLICT_MARKERS.includes(g.name)) continue
    groups.splice(i, 1)
  }
  groups.push({ name: versionName, type: 'select', proxies: revision.slice(), hidden: true })
  const markProviderConflict = (name) => {
    const marker = PROVIDER_CONFLICT_PREFIX + name
    if (!hasGroup(marker)) groups.push({ name: marker, type: 'select', proxies: ['DIRECT'], hidden: true })
  }
  let helperReady = hasGroup(PROBE) && hasGroup(DL)
  if (nexus && !helperReady) {
    add(Object.assign({ name: PROBE, type: 'select', hidden: true }, members([])))
    TOP.forEach((n, i) => add(Object.assign({ name: n, type: 'select', hidden: i > 0 }, members([nexus.name]))))
    add({ name: POOL, type: 'load-balance', strategy: 'round-robin', proxies: TOP.slice(), hidden: true })
    add({ name: DL, type: 'select', proxies: [POOL, nexus.name] })

    config.listeners = Array.isArray(config.listeners) ? config.listeners : []
    if (!config.listeners.some((l) => l && l.name === 'rm-probe')) {
      config.listeners.push({ name: 'rm-probe', type: 'mixed', listen: '127.0.0.1', port: PROBE_PORT, proxy: PROBE, udp: false })
    }
    helperReady = true
    log('测速助手分组已就绪（测速入口 127.0.0.1:' + PROBE_PORT + '）')
  }
  // IDM 规则依赖 PROCESS-NAME；已有助手分组时也要确保进程匹配没有关闭，否则这些规则永远不命中。
  if (helperReady && config['find-process-mode'] === 'off') config['find-process-mode'] = 'strict'

  // ---- 均衡优选 / 大流量优选：助手按「预计等多久」填位置，最后退回 Smart ----
  const readyTiers = []
  const hasProviderField = Object.prototype.hasOwnProperty.call(config, 'rule-providers')
  const rawProviders = config['rule-providers']
  const providersAreObject = rawProviders && typeof rawProviders === 'object' && !Array.isArray(rawProviders)
  let rp = null
  if (!hasProviderField) {
    rp = {}
    config['rule-providers'] = rp
  } else if (providersAreObject) {
    rp = rawProviders
  } else {
    // 即使当前配置缺少 Smart/助手分组，也必须报告无效容器；否则 v25 版本标记会让助手误以为可安全刷新。
    markProviderConflict('all')
    log('rule-providers 格式不是对象：为避免丢弃原配置，不改写容器；RouteMind 动态规则暂不注入')
  }
  const ensureProvider = (name, url, path) => {
    if (!rp) return false
    const expected = { type: 'http', behavior: 'domain', format: 'text', url, path, interval: 600, proxy: 'DIRECT' }
    if (!Object.prototype.hasOwnProperty.call(rp, name)) {
      rp[name] = expected
      return true
    }
    const existing = rp[name]
    const expectedKeys = Object.keys(expected)
    const compatible = existing && typeof existing === 'object' && !Array.isArray(existing) &&
      expectedKeys.every((key) => Object.prototype.hasOwnProperty.call(existing, key) && existing[key] === expected[key]) &&
      Object.keys(existing).every((key) => expectedKeys.includes(key))
    if (!compatible) {
      markProviderConflict(name)
      log('已有规则集 ' + name + ' 与本机动态列表配置不兼容：不改写、不新增引用它的自动规则，助手不会刷新该 provider；已有规则按原样保留')
    }
    return compatible
  }
  // 冲突状态无论自动分组是否可构建都要扫描；版本标记只在覆写格式能准确报告状态时才授权助手刷新。
  const providerReady = new Map()
  for (const t of TIERS) {
    providerReady.set(t.set, ensureProvider(t.set, t.url, './ruleset/' + t.set + '.txt'))
  }
  // v25 不再使用 rm-direct：只删除 RouteMind 旧版自己装的那一个（配置与旧版完全一致时）；
  // 用户自定义的同名 provider 及其引用规则原样保留。
  if (rp && Object.prototype.hasOwnProperty.call(rp, 'rm-direct')) {
    const legacyDirect = { type: 'http', behavior: 'domain', format: 'text', url: 'http://127.0.0.1:47891/direct.txt', path: './ruleset/rm-direct.txt', interval: 600, proxy: 'DIRECT' }
    const existing = rp['rm-direct']
    const legacyKeys = Object.keys(legacyDirect)
    const isLegacyDirect = existing && typeof existing === 'object' && !Array.isArray(existing) &&
      legacyKeys.every((key) => Object.prototype.hasOwnProperty.call(existing, key) && existing[key] === legacyDirect[key]) &&
      Object.keys(existing).every((key) => legacyKeys.includes(key))
    if (isLegacyDirect) {
      delete rp['rm-direct']
      if (Array.isArray(config.rules)) {
        rules = rules.filter((r) => !(typeof r === 'string' && /^RULE-SET,rm-direct,/i.test(r.trim())))
        config.rules = rules
      }
      log('已移除网站级自动直连规则集 rm-direct；直连/代理只由固定规则决定')
    } else {
      log('检测到自定义规则集 rm-direct：保留其配置和引用规则，RouteMind 不再生成该规则集')
    }
  }

  if (nexus && helperReady) {
    for (const t of TIERS) {
      t.slots.forEach((n) => add(Object.assign({ name: n, type: 'select', hidden: true }, members([nexus.name]))))
      const g = { name: t.group, type: 'fallback', proxies: t.slots.concat([nexus.name]), url: 'https://www.gstatic.com/generate_204', lazy: true, interval: 300 }
      add(g)
      if (providerReady.get(t.set)) readyTiers.push(t)
    }
    if (readyTiers.length === TIERS.length) {
      log('均衡优选、大流量优选已就绪（只选择节点，不改变直连/代理决策）')
    } else {
      log('测速助手分组已就绪；因 provider 冲突或容器格式问题，部分 RouteMind 动态规则未注入')
    }
  }

  // ---- 浏览器：交给 SMART-NEXUS ----
  const OLD = ['浏览优选', 'RM-浏览1', 'RM-浏览2', 'RM-浏览3', 'RM-浏览4', 'RM-浏览5', 'RM-浏览6']
  for (let i = groups.length - 1; i >= 0; i--) {
    if (groups[i] && OLD.includes(groups[i].name)) groups.splice(i, 1)
  }
  for (const g of groups) {
    if (g && Array.isArray(g.proxies)) g.proxies = g.proxies.filter((n) => !OLD.includes(n) && !RACE_GROUPS.includes(n))
  }
  const matchR = rules.find(isTerminalFallback)
  const mg = matchR ? groups.find((g) => g && g.name === fallbackTarget(matchR)) : null
  if (nexus && mg && mg !== nexus && String(mg.type || '').toLowerCase() === 'select' && Array.isArray(mg.proxies) && mg.proxies.includes(nexus.name)) {
    mg.proxies = [nexus.name].concat(mg.proxies.filter((n) => n !== nexus.name))
    log(mg.name + '：SMART-NEXUS 放到最前面（浏览器默认走它）')
  }

  // ---- 测速网址：http → https（同一网址）----
  const toHttps = (u) => (typeof u === 'string' && /^http:\/\/(www\.gstatic\.com|connectivitycheck\.gstatic\.com|www\.google\.com|cp\.cloudflare\.com)\/generate_204/i.test(u)) ? u.replace(/^http:/i, 'https:') : u
  let upgraded = 0
  for (const g of groups) {
    if (g && g.url && toHttps(g.url) !== g.url) { g.url = toHttps(g.url); upgraded++ }
  }
  for (const p of Object.values(config['proxy-providers'] || {})) {
    const hc = p && p['health-check']
    if (hc && hc.url && toHttps(hc.url) !== hc.url) { hc.url = toHttps(hc.url); upgraded++ }
  }
  if (upgraded) log('测速网址改成 https：' + upgraded + ' 处')

  // ---- 规则 ----
  const PRIVATE_V4 = ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '127.0.0.0/8', '100.64.0.0/10', '169.254.0.0/16']
  const PRIVATE_V6 = ['fc00::/7', 'fe80::/10', '::1/128']
  const has = (re) => rules.some((r) => typeof r === 'string' && re.test(r))
  const matchRule = rules.find(isTerminalFallback)
  const fallback = matchRule ? fallbackTarget(matchRule) : (hasGroup('PROXY') ? 'PROXY' : '')
  const head = []
  if (!has(/^GEOSITE,cn,/i)) {
    head.push('GEOSITE,private,DIRECT')
    for (const c of PRIVATE_V4) head.push('IP-CIDR,' + c + ',DIRECT,no-resolve')
    for (const c of PRIVATE_V6) head.push('IP-CIDR6,' + c + ',DIRECT,no-resolve')
    head.push('GEOSITE,cn,DIRECT')
  }
  if (helperReady) {
    // 用户自己写的 IDM 规则优先：只要存在非 RouteMind 生成的 IDM 规则就整组不注入。
    const hasCustomIdm = rules.some((r) => typeof r === 'string' && /IDMan\.exe/i.test(r) && !IDM_MANAGED_RULES.has(r.trim()))
    if (!hasCustomIdm) {
      // 只补缺失的当前写法规则：已有且写法正确的保留原位，保证重复覆写幂等。
      for (const r of IDM_CURRENT_RULES) if (!rules.some((x) => typeof x === 'string' && x.trim() === r)) head.push(r)
    }
  }
  const heavyT = readyTiers.find((t) => t.set === 'rm-heavy')
  const mediumT = readyTiers.find((t) => t.set === 'rm-medium')
  if (heavyT && !has(/^RULE-SET,rm-heavy,/i)) head.push('RULE-SET,rm-heavy,' + heavyT.group)
  if (mediumT && !has(/^RULE-SET,rm-medium,/i)) head.push('RULE-SET,rm-medium,' + mediumT.group)
  if (fallback && fallback !== 'DIRECT' && hasGroup(fallback) && !has(/^GEOSITE,geolocation-!cn,/i)) head.push('GEOSITE,geolocation-!cn,' + fallback)
  if (!has(/^GEOIP,CN,/i)) head.push('GEOIP,CN,DIRECT')
  const tail = rules.slice()
  // A foreign-domain rule is not a generic fallback if it selects a
  // different group. A broad `GEOSITE,geolocation-!cn,<fallback>` rule would swallow the IDM
  // foreign targets and the dynamic lists that follow it, so the generated block goes in front
  // of the first such rule; geolocation rules with a dedicated target keep their priority.
  const terminal = tail.findIndex(isTerminalFallback)
  let insert = terminal < 0 ? tail.length : terminal
  if (fallback && fallback !== 'DIRECT' && hasGroup(fallback)) {
    const geo = tail.findIndex((r, i) => i < insert && typeof r === 'string' &&
      /^GEOSITE,geolocation-!cn,/i.test(r.trim()) && r.trim().split(',').length === 3 &&
      r.trim().split(',')[2].trim() === fallback)
    if (geo >= 0) insert = geo
  }
  tail.splice(insert, 0, ...head)
  if (rulesAreArray) {
    config.rules = tail
    if (rules.some((r) => typeof r === 'string' && /^DOMAIN-SUFFIX,googlevideo\.com,/i.test(r))) {
      log('原配置已有 googlevideo.com 规则：来源不明，按原顺序保留；它可能使动态名单撤回后仍沿用原目标')
    }
    log('规则：原有 ' + rules.length + ' 条，新增 ' + head.length + ' 条')
  } else {
    log('规则容器无效：保留输入值，不注入 RouteMind 自动规则')
  }

  let slowed = 0
  for (const p of Object.values(config['proxy-providers'] || {})) {
    const hc = p && p['health-check']
    if (hc && hc.enable && Number(hc.interval || 0) < 900) {
      hc.interval = 900
      slowed++
    }
  }
  if (slowed) log('订阅源测速间隔改为 900 秒：' + slowed + ' 个')

  log('完成（v25）。请确认：内核设置里的「使用自动 Smart 规则覆写」已关闭，可按需搭配 AI 专线和 DNS-off 覆写')
  return config
}
