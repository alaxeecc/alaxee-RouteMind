// RouteMind 优化覆写 v12 —— 下载看吞吐量，浏览器看「吞吐量 + 延迟」，每个网站具体用哪个仍由 Smart 决定
//
// 前提：关掉 Clash Party「内核设置 → 使用自动 Smart 规则覆写」，覆写页只开本项。配合 tools/helper（测速助手 v3）。
// 撤销：覆写页关掉本项的「全局启用」（并双击测速助手卸载）。
//
// 做了什么：
//   1. 删掉 smart 分组上的 policy-priority，不偏袒任何节点；接管 Smart 学习设置。
//   2. 测速助手用的分组：
//        RM-测速（隐藏）+ 测速入口 listener 127.0.0.1:47890：助手经过这里量每个节点的真实下载速度。
//        测速第1名 / RM-第2名 / RM-第3名 → RM-下载池（轮流）→ 下载优选 = fallback [RM-下载池, SMART-NEXUS]：给 IDM。
//        RM-浏览1…6（隐藏）：助手放进「下载速度够用、延迟又低」的 6 个节点（同一订阅源最多 3 个）。
//        浏览优选 = smart [RM-浏览1…6, SMART-NEXUS]：浏览器流量。每个网站用哪个由 Smart 按经验选；
//          6 个都不行的网站，Smart 会改走 SMART-NEXUS（全部节点）。
//        浏览优选 加进兜底分组（MATCH 指向的 select 分组，例如 PROXY）最前面；助手第一次选好节点后才把 PROXY 切过去，
//          卸载时切回 SMART-NEXUS。助手不在时，这些位置都等于 SMART-NEXUS，跟原来一样。
//   3. 规则：局域网、国内域名 → 直连；IDM（目标不是国内 IP）→ 下载优选；已知外国域名 → 原兜底分组；国内 IP → 直连。
//      视频网站不单独处理（v11 起），跟网页一起走 浏览优选。
//   4. 订阅源测速间隔 ≥ 900 秒；VPS-A 经 Cloudflare Tunnel 接入（占位符没替换时跳过）。
//
// 版本记录：v10 视频固定走测速第1名 → 浏览器不稳；v11 浏览器全回 Smart；v12 浏览器改用吞吐量 + 延迟筛过的节点再交给 Smart。

function main(config) {
  const log = (s) => console.log('[RM] ' + s)
  const isSmart = (g) => g && String(g.type || '').toLowerCase() === 'smart'
  const groups = Array.isArray(config['proxy-groups']) ? config['proxy-groups'] : []
  const rules = Array.isArray(config.rules) ? config.rules : []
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
  log('节点偏好：已全部取消（清除 ' + cleared + ' 处）')

  config.profile = config.profile || {}
  if (!config.profile['smart-collector-size']) config.profile['smart-collector-size'] = 100
  for (const g of groups) {
    if (isSmart(g)) {
      g.uselightgbm = true
      g.collectdata = true
    }
  }

  // ---- 测速助手分组 ----
  const PROBE = 'RM-测速'
  const TOP = ['测速第1名', 'RM-第2名', 'RM-第3名']
  const POOL = 'RM-下载池'
  const DL = '下载优选'
  const BROWSE = '浏览优选'
  const SLOTS = ['RM-浏览1', 'RM-浏览2', 'RM-浏览3', 'RM-浏览4', 'RM-浏览5', 'RM-浏览6']
  const PROBE_PORT = 47890
  const nexus = groups.find((g) => g && g.name === 'SMART-NEXUS') || groups.find(isSmart)
  let helperReady = hasGroup(PROBE) && hasGroup(DL) && hasGroup(BROWSE)
  if (nexus && !helperReady) {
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
    add(Object.assign({ name: PROBE, type: 'select', hidden: true }, members([])))
    TOP.forEach((n, i) => add(Object.assign({ name: n, type: 'select', hidden: i > 0 }, members([nexus.name]))))
    add({ name: POOL, type: 'load-balance', strategy: 'round-robin', proxies: TOP.slice(), hidden: true, lazy: true, interval: 300 })
    add({ name: DL, type: 'fallback', proxies: [POOL, nexus.name], lazy: true, interval: 300 })
    SLOTS.forEach((n) => add(Object.assign({ name: n, type: 'select', hidden: true }, members([nexus.name]))))
    const browse = { name: BROWSE, type: 'smart', proxies: SLOTS.concat([nexus.name]), uselightgbm: true, collectdata: true }
    for (const k of ['tolerance', 'url', 'interval', 'lazy', 'timeout', 'max-failed-times', 'expected-status', 'sample-rate', 'prefer-asn', 'strategy']) {
      if (nexus[k] !== undefined) browse[k] = nexus[k]
    }
    add(browse)
    // 浏览优选 放进兜底分组（MATCH 规则指向的 select 分组，通常是 PROXY）最前面；选不选它由测速助手决定
    const mr = rules.find((r) => typeof r === 'string' && /^MATCH,/i.test(r))
    const mg = mr ? groups.find((g) => g && g.name === mr.split(',')[1].trim()) : null
    if (mg && mg.type === 'select' && Array.isArray(mg.proxies) && mg.proxies.includes(nexus.name) && !mg.proxies.includes(BROWSE)) {
      mg.proxies.unshift(BROWSE)
    }

    config.listeners = Array.isArray(config.listeners) ? config.listeners : []
    if (!config.listeners.some((l) => l && l.name === 'rm-probe')) {
      config.listeners.push({ name: 'rm-probe', type: 'mixed', listen: '127.0.0.1', port: PROBE_PORT, proxy: PROBE, udp: false })
    }
    if (config['find-process-mode'] === 'off') config['find-process-mode'] = 'strict'
    helperReady = true
    log('测速助手分组已就绪（测速入口 127.0.0.1:' + PROBE_PORT + '）')
  }

  // ---- 规则 ----
  const PRIVATE_V4 = ['10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '127.0.0.0/8', '100.64.0.0/10', '169.254.0.0/16']
  const PRIVATE_V6 = ['fc00::/7', 'fe80::/10', '::1/128']
  const has = (re) => rules.some((r) => typeof r === 'string' && re.test(r))
  const matchRule = rules.find((r) => typeof r === 'string' && /^MATCH,/i.test(r))
  const fallback = matchRule ? matchRule.split(',')[1].trim() : (hasGroup('PROXY') ? 'PROXY' : '')
  const head = []
  if (!has(/^GEOSITE,cn,/i)) {
    head.push('GEOSITE,private,DIRECT')
    for (const c of PRIVATE_V4) head.push('IP-CIDR,' + c + ',DIRECT,no-resolve')
    for (const c of PRIVATE_V6) head.push('IP-CIDR6,' + c + ',DIRECT,no-resolve')
    head.push('GEOSITE,cn,DIRECT')
  }
  if (helperReady && !has(/IDMan\.exe/i)) head.push('AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN)))),' + DL)
  if (fallback && fallback !== 'DIRECT' && !has(/^GEOSITE,geolocation-!cn,/i)) head.push('GEOSITE,geolocation-!cn,' + fallback)
  if (!has(/^GEOIP,CN,/i)) head.push('GEOIP,CN,DIRECT')
  config.rules = head.concat(rules)
  log('规则：原有 ' + rules.length + ' 条，新增 ' + head.length + ' 条')

  let slowed = 0
  for (const p of Object.values(config['proxy-providers'] || {})) {
    const hc = p && p['health-check']
    if (hc && hc.enable && Number(hc.interval || 0) < 900) {
      hc.interval = 900
      slowed++
    }
  }
  if (slowed) log('订阅源测速间隔改为 900 秒：' + slowed + ' 个')

  log('完成（v12）。请确认：内核设置里的「使用自动 Smart 规则覆写」已关闭，覆写页只开本项')
  return config
}
