// RouteMind v26（26.4：Smart 体验与 PowerShell 代理状态）
//
// 安装：Clash Party「覆写」页顶部「输入覆写 URL」粘贴 http://127.0.0.1:47891/RouteMind.js → 导入 → 打开「全局启用」，
//   旧覆写关掉「全局启用」。以后助手升级带来新覆写，status.txt 提示后在卡片右上角点刷新即可。
// 前提：
//   - 关掉 Clash Party「内核设置 → 使用自动 Smart 规则覆写」，可按需搭配 DNS-off 覆写。
//   - 同一页面关掉「使用 1-RTT 延迟测试」，让 Smart 量完整新连接延迟，否则不同节点分不出快慢。
//   - 配合 tools/helper（测速助手 v26：空闲时经每个节点真实测速，按吞吐挑出下载池）。
// 撤销：覆写页关掉本项的「全局启用」（并双击测速助手卸载）。
//
// 做了什么（v26.4）：
//   1. 不动用户原有 Smart 分组与自定义规则。
//   2. 测速助手分组：RM-测速（隐藏）+ 127.0.0.1:47890 测速入口；
//      测速第1名 / RM-第2名 … RM-第6名 → RM-下载池（轮流）→ 下载优选 = select [RM-下载池, SMART-NEXUS]，只给 IDM。
//      下载池不做内核健康检查（IDM 跑满时 5 秒健康检查容易超时），节点可用性由测速助手判断。
//   3. 浏览器、PowerShell 服从用户规则和终端兜底组，不建均衡/大流量/竞速/直连分组。
//   4. 分流：内网/本机/国内域名/IP → DIRECT；IDM 国内目标 → DIRECT、国外目标 → 下载优选；
//      其余按用户原有规则与兜底。订阅源测速间隔 ≥ 900 秒。
//   5. 当用户未显式指定时，对纯 IP 入站启用 TLS/HTTP SNI/Host 目标覆盖，
//      使本地解析后发给 SOCKS 的 IP 流量也能按域名规则重匹配；用户设置优先。
//   6. DNS 分流（26.2）：内置 DNS 开启时，国内域名走国内 DoH 直连，内网域名走系统解析，
//      需要代理的域名经 SMART-NEXUS 解析，直连出口固定用国内 DoH；用户已有的解析策略优先。
//
// 历史：v10–v25 陆续试过视频固定节点、浏览优选、网站分档、网页竞速、自动直连、AI 专线；
//       v26 移除这些自动改写，只保留「测速 → IDM 下载池」和「Smart 兜底」。
//       清理旧版 RouteMind 自己生成的规则、分组、监听器和规则集，用户自定义规则原样保留。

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
  const isTerminalFallback = (r) => typeof r === 'string' && /^(?:MATCH|FINAL)\s*,/i.test(r.trim())
  const fallbackTarget = (r) => isTerminalFallback(r) ? (r.trim().split(',')[1] || '').trim() : ''
  config['proxy-groups'] = groups
  const hasGroup = (n) => groups.some((g) => g && g.name === n)

  // v26：清理旧版分档/竞速/自动直连覆写痕迹，避免旧卡片留下不确定路径。
  // 只清理 RouteMind 自己生成过的规则（精确匹配历次 IDM 规则、目标为旧竞速分组的规则）；
  // 用户自己写的国内直连、私有网段、IDM 规则原样保留，下面的 has() 判断避免重复注入。
  const RACE_GROUPS = ['RM-竞速入口', 'RM-竞速入口-均衡', '网页竞速', 'RM-Magpie-Claude', 'RM-Magpie-OpenAI']
  const RACE_LISTENERS = ['rm-race0', 'rm-race1', 'rm-race2', 'rm-race-direct', 'rm-magpie-claude', 'rm-magpie-openai']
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

  // 保留 Smart 原有设置，不改写 uselightgbm / collectdata。
  for (let i = groups.length - 1; i >= 0; i--) {
    if (RACE_GROUPS.includes(groups[i]?.name)) groups.splice(i, 1)
  }

  // ---- 测速助手分组 ----
  const PROBE = 'RM-测速'
  const TOP = ['测速第1名', 'RM-第2名', 'RM-第3名', 'RM-第4名', 'RM-第5名', 'RM-第6名']
  const POOL = 'RM-下载池'
  const DL = '下载优选'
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
  const OVERRIDE_VERSION = 26
  const PROVIDER_CONFLICT_PREFIX = 'RM-RouteMind-ProviderConflict-'
  const ROUTEMIND_CONFLICT_MARKERS = ['all', 'rm-heavy', 'rm-medium'].map(name => PROVIDER_CONFLICT_PREFIX + name)
  // 26.4 标记形状为 PASS,REJECT,DIRECT（只用内核内置名）；旧 v26 修订均需刷新卡片。
  // 沿用组名，让旧卡片后执行时也能覆盖新标记。
  const versionName = 'RM-覆写版本-' + OVERRIDE_VERSION
  const revision = ['PASS', 'REJECT', 'DIRECT']
  const previouslyManaged = groups.some(g => g && g.name === versionName && g.hidden === true &&
    Array.isArray(g.proxies) && g.proxies.join(',') === revision.join(','))
  for (let i = groups.length - 1; i >= 0; i--) {
    const g = groups[i]
    if (!g || typeof g.name !== 'string') continue
    if (!/^RM-覆写版本-\d+$/.test(g.name) && !ROUTEMIND_CONFLICT_MARKERS.includes(g.name)) continue
    groups.splice(i, 1)
  }
  groups.push({ name: versionName, type: 'select', proxies: revision.slice(), hidden: true })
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

  // ---- 纯 IP 连接域名恢复（26.4）----
  // 已有配置可能限协议、限端口、只嗅探不覆盖，或采用旧版 sniffing/port-whitelist。
  // 不把这些显式设置改成目标覆盖，也不替换关闭或异常的配置。
  if (config.sniffer === undefined) {
    config.sniffer = {
      enable: true,
      'parse-pure-ip': true,
      'force-dns-mapping': true,
      'override-destination': true,
      sniff: {
        HTTP: { ports: [80, 443], 'override-destination': true },
        TLS: { ports: [443], 'override-destination': true },
        QUIC: { ports: [443], 'override-destination': true },
      },
    }
    log('域名恢复：为缺失的 sniffer 配置启用 HTTP/TLS/QUIC SNI/Host 覆盖')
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
  const has = (re) => rules.some((r) => typeof r === 'string' && re.test(r.trim()))
  const matchRule = rules.find(isTerminalFallback)
  const fallback = matchRule ? fallbackTarget(matchRule) : (hasGroup('PROXY') ? 'PROXY' : '')
  // 国内目标固定直连；把 IDM 与国内规则放在通用国外兜底之前，避免被吞掉。
  const head = []
  if (!has(/^GEOSITE,private,/i)) head.push('GEOSITE,private,DIRECT')
  const existingNetworks = new Set(rules.filter(r => typeof r === 'string').map(r => r.trim().split(',', 2).join(',').toLowerCase()))
  for (const c of PRIVATE_V4.concat(PRIVATE_V6)) {
    const network = (c.includes(':') ? 'IP-CIDR6,' : 'IP-CIDR,') + c
    if (!existingNetworks.has(network.toLowerCase())) head.push(network + ',DIRECT,no-resolve')
  }
  if (!has(/^GEOSITE,cn,/i)) {
    head.push('GEOSITE,cn,DIRECT')
  }
  if (!has(/^GEOIP,CN,/i)) head.push('GEOIP,CN,DIRECT')
  if (helperReady) {
    // 用户自己写的 IDM 规则优先：只要存在非 RouteMind 生成的 IDM 规则就整组不注入。
    const hasCustomIdm = rules.some((r) => typeof r === 'string' && /IDMan\.exe/i.test(r) && !IDM_MANAGED_RULES.has(r.trim()))
    if (!hasCustomIdm) {
      // 只补缺失的当前写法规则：已有且写法正确的保留原位，保证重复覆写幂等。
      for (const r of IDM_CURRENT_RULES) if (!rules.some((x) => typeof x === 'string' && x.trim() === r)) head.push(r)
    }
  }
  // ---- PowerShell 与浏览器：只使用已明确指定的兜底组 ----
  const BROWSER_PROCESSES = ['chrome.exe', 'msedge.exe', 'firefox.exe', 'brave.exe', 'opera.exe', 'vivaldi.exe']
  const MANAGED_PROCESS_NAMES = ['pwsh.exe', 'powershell.exe'].concat(BROWSER_PROCESSES)
  const groupFallback = fallback && hasGroup(fallback) && !/^(DIRECT|REJECT|REJECT-DROP|PASS)$/i.test(fallback)
  const processBlock = target => MANAGED_PROCESS_NAMES.map(proc => 'PROCESS-NAME,' + proc + ',' + target)
  // 只重建带标记、顺序及内容完整的旧块；不把散落的用户进程规则归为旧块。
  if (previouslyManaged) {
    for (let i = rules.length - MANAGED_PROCESS_NAMES.length; i >= 0; i--) {
      const first = typeof rules[i] === 'string' && /^PROCESS-NAME,pwsh\.exe,([^,]+)$/.exec(rules[i])
      if (!first) continue
      const old = processBlock(first[1])
      if (old.every((r, j) => rules[i + j] === r)) {
        rules.splice(i, old.length)
        break
      }
    }
  }
  const tail = rules.slice()
  // A foreign-domain rule is not a generic fallback if it selects a
  // different group. A broad `GEOSITE,geolocation-!cn,<fallback>` rule would swallow the IDM
  // foreign targets and the dynamic lists that follow it, so the generated block goes in front
  // of the first such rule; geolocation rules with a dedicated target keep their priority.
  const terminal = tail.findIndex(isTerminalFallback)
  let insert = terminal < 0 ? tail.length : terminal
  const firstGeo = tail.findIndex((r, i) => i < insert && typeof r === 'string' &&
    /^GEOSITE,geolocation-!cn,/i.test(r.trim()) && r.trim().split(',').length === 3 &&
    r.trim().split(',')[2].trim() === fallback)
  if (groupFallback && firstGeo >= 0) insert = firstGeo
  tail.splice(insert, 0, ...head)
  // 若通用 geosite 后还有用户策略，进程规则只放在 MATCH 前，避免吞掉例外。
  if (helperReady && groupFallback && terminal >= 0) {
    const processIdx = (firstGeo >= 0 && firstGeo === terminal - 1 ? firstGeo : terminal) + head.length
    tail.splice(processIdx, 0, ...processBlock(fallback))
  }
  if (groupFallback && !has(/^GEOSITE,geolocation-!cn,/i)) {
    const terminalIdx = tail.findIndex(isTerminalFallback)
    tail.splice(terminalIdx < 0 ? tail.length : terminalIdx, 0, 'GEOSITE,geolocation-!cn,' + fallback)
  }
  if (rulesAreArray) {
    config.rules = tail
    log('规则：保留 ' + rules.length + ' 条，新增 ' + (tail.length - rules.length) + ' 条')
  } else {
    log('规则容器无效：保留输入值，不注入 RouteMind 自动规则')
  }

  // ---- DNS 分流（26.2）----
  // 只在内置 DNS 已开启时补充解析策略；关闭 DNS（含 DNS-off 覆写）或格式异常时原样保留。
  // 用户已有的 nameserver-policy / direct-nameserver 优先，不覆盖、不重复添加。
  const DNS_CN = ['https://doh.pub/dns-query', 'https://dns.alidns.com/dns-query']
  const proxyName = (nexus && typeof nexus.name === 'string' && nexus.name) ? nexus.name : ''
  const DNS_PROXY = proxyName ? ['https://8.8.8.8/dns-query#' + proxyName, 'https://8.8.4.4/dns-query#' + proxyName] : []
  const dns = config.dns
  if (dns && typeof dns === 'object' && !Array.isArray(dns) && dns.enable === true) {
    const policy = dns['nameserver-policy']
    const policyOK = policy === undefined || (policy && typeof policy === 'object' && !Array.isArray(policy))
    if (!policyOK) {
      log('DNS 分流跳过：nameserver-policy 不是映射，保留原 DNS 设置')
    } else {
      if (policy === undefined) dns['nameserver-policy'] = {}
      const map = dns['nameserver-policy']
      const keys = new Set(Object.keys(map).map((k) => String(k).toLowerCase()))
      let added = 0
      const put = (key, servers) => {
        if (keys.has(key)) return
        map[key] = servers.slice()
        keys.add(key)
        added++
      }
      put('geosite:private', ['system'])
      put('geosite:cn', DNS_CN)
      if (DNS_PROXY.length) put('geosite:geolocation-!cn', DNS_PROXY)
      let directAdded = false
      if (dns['direct-nameserver'] === undefined) {
        dns['direct-nameserver'] = DNS_CN.slice()
        directAdded = true
      }
      log('DNS 分流：新增 ' + added + ' 条解析策略' + (directAdded ? '，直连出口用国内 DoH' : '') +
        (DNS_PROXY.length ? '，代理域名经 ' + proxyName + ' 解析' : '，未找到代理组，跳过代理侧解析'))
    }
  } else {
    log('DNS 未开启或格式异常：保留原 DNS 设置，不注入 DNS 分流')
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

  log('完成（v26.4）。请确认：内核设置里的「使用自动 Smart 规则覆写」已关闭；域名恢复依赖可见的 TLS SNI/HTTP Host，ECH/无 SNI 流量不保证')
  return config
}
