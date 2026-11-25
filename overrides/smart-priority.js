// RouteMind 优化覆写 v10 —— 网页交给 Smart；下载和视频交给「测速助手」实测出来的最快节点
//
// 适用：Alaxee-Merged-Mihomo（体检结果见 docs/ENV_FINDINGS.md 第 7 节）。
// 前提：关掉 Clash Party「内核设置 → 使用自动 Smart 规则覆写」，并且覆写页只开本项。
// 撤销：覆写页面关掉本项的「全局启用」。
//
// 做了什么：
//   1. 删掉所有 smart 分组上的 policy-priority，不偏袒任何节点（v7 起）。
//      依据：smart.go filterProxies 排序时，系数比延迟优先；CalculateWeight 算出的权重还要乘以系数。
//   2. 接管 Smart 学习设置：uselightgbm / collectdata / smart-collector-size。
//   3. 测速助手用的分组（v10，配合 tools/helper 里的后台程序）：
//        RM-测速（隐藏，select）：成员 = SMART-NEXUS 的全部节点。助手逐个切换它，通过测速入口量下载速度。
//        测速入口：mihomo listener，127.0.0.1:47890，固定走 RM-测速，不经过任何规则。
//        测速第1名 / RM-第2名 / RM-第3名（select）：第一个成员是 SMART-NEXUS，所以助手没在运行时
//          它们就等于 Smart。助手运行时，会把它们设成实测下载最快的三个节点。
//        RM-下载池（隐藏，load-balance round-robin）= [第1名, 第2名, 第3名]：IDM 的多条连接分给最快的三个节点。
//        下载优选 = fallback [RM-下载池, SMART-NEXUS]；视频优选 = fallback [测速第1名, SMART-NEXUS]。
//          选中的节点突然不通时，5 分钟内自动退回 Smart。
//      为什么视频只用第 1 名：视频地址常常和 IP 绑定，几条线路轮流用可能出错。
//   4. 规则（从上往下）：局域网、国内域名 → 直连；IDM（目标不是国内 IP）→ 下载优选；
//      视频网站 → 视频优选；已知的外国域名 → 原来的兜底分组（省掉一次本地 DNS 查询）；
//      国内 IP → 直连；其余照旧。
//   5. 节点订阅源测速间隔 300 秒 → 900 秒（节省 Cloudflare 每天的免费额度）。
//   6. VPS-A 经 Cloudflare Tunnel 接入：VPS-A-CF 加到 SMART-NEXUS 末尾、VPS-MANUAL 最前面。
//      仓库里 UUID 是占位符，占位符没替换时自动跳过（需要先在 VPS 上运行 tools/vps/cf-tunnel-setup.sh）。
//
// 已核实：Clash Party 测速/健康检查只发 HEAD 请求（adapter.go URLTest），量不出下载速度，所以需要助手；
// PROCESS-NAME 匹配不区分大小写；listener 的 proxy 字段（listener/inbound/base.go SpecialProxy）；
// Clash Party 支持 hidden 分组。规则和分组已用真实 mihomo 1.19.34 内核 `-t` 校验，并做过端到端测试。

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
  const VIDEO = '视频优选'
  const PROBE_PORT = 47890
  const nexus = groups.find((g) => g && g.name === 'SMART-NEXUS') || groups.find(isSmart)
  let helperReady = hasGroup(PROBE) && hasGroup(DL) && hasGroup(VIDEO)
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
    add({ name: VIDEO, type: 'fallback', proxies: [TOP[0], nexus.name], lazy: true, interval: 300 })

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
  const VIDEO_SITES = ['youtube', 'netflix', 'disney', 'hbo', 'primevideo', 'twitch', 'vimeo']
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
  if (helperReady) {
    for (const s of VIDEO_SITES) if (!has(new RegExp('^GEOSITE,' + s + ',', 'i'))) head.push('GEOSITE,' + s + ',' + VIDEO)
  }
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

  log('完成（v10）。请确认：内核设置里的「使用自动 Smart 规则覆写」已关闭，覆写页只开本项')
  return config
}
