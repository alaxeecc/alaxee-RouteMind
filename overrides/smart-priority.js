// RouteMind 优化覆写 v24（开发中，未发布）—— v22 + 不再自动添加 YouTube 固定规则
//
// 安装（v22 起）：Clash Party「覆写」页顶部「输入覆写 URL」粘贴 http://127.0.0.1:47891/RouteMind.js → 导入 → 打开「全局启用」，
//   旧的覆写关掉「全局启用」。以后助手升级、status.txt 提示覆写需要更新时，在这张卡片上点一下刷新按钮即可。
//   这份由测速助手（第 22 版起）在本机提供；VPS-A-CF 的连接信息由助手从你原来的覆写里读出后填进去（只在本机）。
// 前提：
//   - 关掉 Clash Party「内核设置 → 使用自动 Smart 规则覆写」，覆写页只开本项。
//   - 同一页面关掉「使用 1-RTT 延迟测试」（覆写改不了，Clash Party 会在覆写之后写回）。
//     开着时延迟只量「连好之后的第二个请求」，Cloudflare 节点全在 33–55 ms，相差都在 tolerance 50 以内，
//     Smart 给新网站挑节点基本按列表顺序。关掉后量的是完整新连接（几百到两千多 ms），Smart 才分得出快慢。
//   - 配合 tools/helper（测速助手 v8：测每个节点的真实下载速度 + 自动给网站分档 + 按预计时间挑节点 + 网页竞速）。
// 撤销：覆写页关掉本项的「全局启用」（并双击测速助手卸载）。
//
// 做了什么：
//   1. 删掉 smart 分组上原有的 policy-priority，接管 Smart 学习设置。
//   1b. v18：Smart 分组只设一条降权 policy-priority = 「电信优选:0.6」（依据是数据，不是偏好）。
//        本机「收集数据」两周 12 万条连接：同一网站、同一 3 小时内，名字含「电信优选」的节点
//        首包等待中位数 1175 ms，按 IP 优选的节点 597 ms；988 组对比里后者 75% 更快，晚上 88%，每天都如此。
//        这类节点却拿到了约 31% 的连接。0.6 只是把 Smart 给它们的分数打六折：
//        别的节点都不行时照样会用，不会断网。名字里没有这几个字时这一条不起作用。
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
//   2c. 网页竞速（v17）：Smart 只在「连接失败」时换节点；连上了但对面迟迟不回应时不会重试，网页就一顿一顿的。
//        加密网页（TCP 443）交给助手（RM-竞速入口 = 127.0.0.1:47892）：先经过原兜底分组（Smart）走，
//        超过「正常应该回应的时间」还没回应，再经过「均衡优选」前两名各发一次，谁先回应用谁（对冲请求）。
//        助手经过 listener rm-race0/1/2（127.0.0.1:47893–47895，分别绑原兜底分组、RM-均衡1、RM-均衡2）出去。
//        图片类网站（均衡优选）用 RM-竞速入口-均衡（47896）：先走均衡第 1 名，没回应再叫 Smart。
//        网页竞速 = fallback [RM-竞速入口, 原兜底分组]：助手没运行时，失败 2 次就自动改走原兜底分组。
//   2d. 直连竞速（v21，取代 v20 的直连优选）：新增 listener rm-race-direct（127.0.0.1:47897 → DIRECT），是 Clash 自己的直连出口。
//        测速助手 v21 经过它验证网站能不能直连（证书必须正确；只比较 HEAD 状态码和跳转，不核对页面正文），通过后网页竞速多一路「直连」，
//        和 Smart 同时出发，谁先回应用谁；直连失败或可疑就暂停这个网站的直连。代替浏览器扩展的「智能分流」。
//        规则集 rm-direct（http://127.0.0.1:47891/direct.txt）→ DIRECT，放在国内直连之后：只放「直连验证通过、经代理打不开」的网站，
//        覆盖不经过网页竞速的连接。助手没运行时列表为空、竞速入口不可用，跟 v19 一样。
//   3. 浏览器：v12 的「浏览优选」和 RM-浏览1…6 去掉（新建的 smart 分组没经验；助手挑的低延迟节点按真实建连算并不快）。
//      SMART-NEXUS 移到兜底分组（PROXY）最前面：原来选着「浏览优选」的，重载后自动回到 SMART-NEXUS。
//   4. 测速网址：http://…generate_204 改成 https://（同一网址），延迟里包含打开 https 网页必有的那次加密握手；
//      请求次数不变，不额外占 Cloudflare 额度。没写网址的分组内核默认就是 https。
//   5. 规则：局域网、国内域名 → 直连；IDM（目标不是国内 IP）→ 下载优选；已知外国域名 → 原兜底分组；国内 IP → 直连。
//   6. 订阅源测速间隔 ≥ 900 秒（Cloudflare 免费额度）；VPS-A 经 Cloudflare Tunnel 接入（占位符没替换时跳过）。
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
//          v24 不再自动添加 googlevideo.com 固定规则；保留原配置已有规则及动态分档。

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
  const rules = Array.isArray(config.rules) ? config.rules : []
  const isTerminalFallback = (r) => typeof r === 'string' && /^(?:MATCH|FINAL),/i.test(r.trim())
  const fallbackTarget = (r) => isTerminalFallback(r) ? (r.trim().split(',')[1] || '').trim() : ''
  config['proxy-groups'] = groups
  const hasGroup = (n) => groups.some((g) => g && g.name === n)

  const VPSA = { host: '__HOST__', uuid: '__UUID__', path: '__WSPATH__' }
  if (!/^__/.test(VPSA.uuid)) {
    const name = 'VPS-A-CF'
    config.proxies = Array.isArray(config.proxies) ? config.proxies : []
    if (!config.proxies.some((p) => p && p.name === name)) {
      config.proxies.push({
        name, type: 'vless', server: VPSA.host, port: 443, uuid: VPSA.uuid, udp: true,
        tls: true, servername: VPSA.host, 'client-fingerprint': 'chrome',
        network: 'ws', 'ws-opts': { path: VPSA.path, headers: { Host: VPSA.host } }
      })
    }
    for (const gname of ['SMART-NEXUS', 'VPS-MANUAL']) {
      const g = groups.find((x) => x && x.name === gname)
      if (!g) continue
      g.proxies = Array.isArray(g.proxies) ? g.proxies : []
      if (g.proxies.includes(name)) continue
      if (gname === 'SMART-NEXUS') g.proxies.push(name)
      else g.proxies.unshift(name)
    }
    log('已加入 VPS-A-CF')
  }

  let cleared = 0
  for (const g of groups) {
    if (isSmart(g) && g['policy-priority']) {
      delete g['policy-priority']
      cleared++
    }
  }
  log('原有节点偏好：已清除 ' + cleared + ' 处')
  const DEMOTE = '电信优选:0.6'
  for (const g of groups) {
    if (isSmart(g)) g['policy-priority'] = DEMOTE
  }
  log('实测偏慢的一类节点降权：' + DEMOTE)

  // v22：不再收集数据（smart_weight_data.csv 只给人分析用，内核自己从不读它；分析已做完，网页体检由测速助手量）
  for (const g of groups) {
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
  const RACE = { entry: 'RM-竞速入口', entryMedium: 'RM-竞速入口-均衡', group: '网页竞速', port: 47892, mediumPort: 47896, paths: [47893, 47894, 47895] }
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
  const OVERRIDE_VERSION = 24
  const PROVIDER_CONFLICT_PREFIX = 'RM-RouteMind-ProviderConflict-'
  const ROUTEMIND_CONFLICT_MARKERS = ['all', 'rm-heavy', 'rm-medium', 'rm-direct'].map(name => PROVIDER_CONFLICT_PREFIX + name)
  for (let i = groups.length - 1; i >= 0; i--) {
    const name = groups[i] && groups[i].name
    if (typeof name === 'string' && (/^RM-覆写版本-\d+$/.test(name) || ROUTEMIND_CONFLICT_MARKERS.includes(name))) groups.splice(i, 1)
  }
  groups.push({ name: 'RM-覆写版本-' + OVERRIDE_VERSION, type: 'select', proxies: ['DIRECT'], hidden: true })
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
    if (config['find-process-mode'] === 'off') config['find-process-mode'] = 'strict'
    helperReady = true
    log('测速助手分组已就绪（测速入口 127.0.0.1:' + PROBE_PORT + '）')
  }

  // ---- 网页竞速的前提：原兜底分组；没有任何分组用 include-all（否则入口会被自动塞进 Smart，绕成圈）----
  const matchRule0 = rulesAreArray ? rules.find(isTerminalFallback) : null
  const base = !rulesAreArray ? '' : (matchRule0 ? fallbackTarget(matchRule0) : (hasGroup('PROXY') ? 'PROXY' : ''))
  const includeAll = groups.some((g) => g && (g['include-all'] || g['include-all-proxies'] || g['include-all-providers']))
  const raceOK = !!(rulesAreArray && nexus && helperReady && base && base !== 'DIRECT' && hasGroup(base) && !includeAll)
  if (nexus && helperReady && !raceOK) {
    log('网页竞速没有启用：' + (!rulesAreArray ? 'rules 格式无效' : includeAll ? '有分组用了 include-all' : '找不到原兜底分组'))
  }
  if (raceOK) {
    config.proxies = Array.isArray(config.proxies) ? config.proxies : []
    for (const [name, port] of [[RACE.entry, RACE.port], [RACE.entryMedium, RACE.mediumPort]]) {
      if (!config.proxies.some((p) => p && p.name === name)) config.proxies.push({ name, type: 'http', server: '127.0.0.1', port, udp: false })
    }
    config.listeners = Array.isArray(config.listeners) ? config.listeners : []
    const targets = [base, 'RM-均衡1', 'RM-均衡2']
    RACE.paths.forEach((port, i) => {
      const name = 'rm-race' + i
      if (!config.listeners.some((l) => l && l.name === name)) config.listeners.push({ name, type: 'mixed', listen: '127.0.0.1', port, proxy: targets[i], udp: false })
    })
    if (!config.listeners.some((l) => l && l.name === 'rm-race-direct')) config.listeners.push({ name: 'rm-race-direct', type: 'mixed', listen: '127.0.0.1', port: 47897, proxy: 'DIRECT', udp: false })
    add({ name: RACE.group, type: 'fallback', proxies: [RACE.entry, base], url: 'https://www.gstatic.com/generate_204', interval: 120, timeout: 5000, 'max-failed-times': 2 })
  }

  // ---- 均衡优选 / 大流量优选：助手按「预计等多久」填位置，最后退回 Smart ----
  const readyTiers = []
  let directProviderReady = false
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
    // 即使当前配置缺少 Smart/助手分组，也必须报告无效容器；否则 v24 版本标记会让助手误以为可安全刷新。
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
  const directReady = ensureProvider('rm-direct', 'http://127.0.0.1:47891/direct.txt', './ruleset/rm-direct.txt')

  if (nexus && helperReady) {
    for (const t of TIERS) {
      t.slots.forEach((n) => add(Object.assign({ name: n, type: 'select', hidden: true }, members([nexus.name]))))
      const first = raceOK && t.set === 'rm-medium' ? [RACE.entryMedium] : []
      const g = { name: t.group, type: 'fallback', proxies: first.concat(t.slots, [nexus.name]), url: 'https://www.gstatic.com/generate_204', lazy: true, interval: 300 }
      if (first.length) Object.assign(g, { lazy: false, interval: 120, timeout: 5000, 'max-failed-times': 2 })
      add(g)
      if (providerReady.get(t.set)) readyTiers.push(t)
    }
    directProviderReady = directReady
    if (readyTiers.length === TIERS.length && directProviderReady) {
      log('均衡优选、大流量优选已就绪（网站分档和挑节点由测速助手自动完成）')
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
    if (g && Array.isArray(g.proxies)) g.proxies = g.proxies.filter((n) => !OLD.includes(n))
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
  if (directProviderReady && !has(/^RULE-SET,rm-direct,/i)) head.push('RULE-SET,rm-direct,DIRECT')
  if (helperReady && !has(/IDMan\.exe/i)) head.push('AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN)))),' + DL)
  const heavyT = readyTiers.find((t) => t.set === 'rm-heavy')
  const mediumT = readyTiers.find((t) => t.set === 'rm-medium')
  if (heavyT && !has(/^RULE-SET,rm-heavy,/i)) head.push('RULE-SET,rm-heavy,' + heavyT.group)
  if (mediumT && !has(/^RULE-SET,rm-medium,/i)) head.push('RULE-SET,rm-medium,' + mediumT.group)
  if (raceOK && !has(/,网页竞速$/)) head.push('AND,((NETWORK,TCP),(DST-PORT,443),(GEOSITE,geolocation-!cn)),' + RACE.group)
  if (fallback && fallback !== 'DIRECT' && hasGroup(fallback) && !has(/^GEOSITE,geolocation-!cn,/i)) head.push('GEOSITE,geolocation-!cn,' + fallback)
  if (!has(/^GEOIP,CN,/i)) head.push('GEOIP,CN,DIRECT')
  // 其余走原兜底分组的加密网页（MATCH/FINAL 之前）也交给网页竞速；国内 IP 前面已经直连
  const tail = rules.slice()
  if (raceOK && fallback === base && !tail.some((r) => typeof r === 'string' && /^AND,\(\(NETWORK,TCP\),\(DST-PORT,443\)\),/.test(r))) {
    head.push('AND,((NETWORK,TCP),(DST-PORT,443)),' + RACE.group)
  }
  // 保留输入规则的原有顺序：自动规则置于可识别的通用 fallback 前，通常在具体既有规则之后。
  // 未识别的宽规则仍保持原位，可能遮蔽自动规则；对旧覆写输出不猜来源、不删除或重排。
  const isGenericFallback = (r) => {
    if (typeof r !== 'string') return false
    const s = r.trim()
    return isTerminalFallback(s) || /^GEOSITE,geolocation-!cn,/i.test(s)
  }
  const fallbackIndex = tail.findIndex(isGenericFallback)
  tail.splice(fallbackIndex < 0 ? tail.length : fallbackIndex, 0, ...head)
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

  log('完成（v24）。请确认：内核设置里的「使用自动 Smart 规则覆写」已关闭，覆写页只开本项')
  return config
}
