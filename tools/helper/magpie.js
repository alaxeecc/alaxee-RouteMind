// Magpie v4: only the helper's region-gated output is exposed to the listener.
function main(config) {
  const entries = [
    { group: 'RM-Magpie-Claude', port: 47898 },
    { group: 'RM-Magpie-OpenAI', port: 47899 },
  ]
  if (!config || typeof config !== 'object' || !Array.isArray(config['proxy-groups'])) return config
  if (config.rules !== undefined && !Array.isArray(config.rules)) return config
  if (config.listeners !== undefined && !Array.isArray(config.listeners)) return config
  if (config.proxies !== undefined && !Array.isArray(config.proxies)) return config
  const groups = config['proxy-groups']
  const smart = groups.filter(g => g && String(g.type).toLowerCase() === 'smart')
  const source = smart.find(g => g.name === 'SMART-NEXUS') || smart[0]
  if (!source || typeof source.name !== 'string' || !source.name) return config

  const proxies = config.proxies || []
  const probes = ['-检测', '-检测2', '-检测3', '-检测4']
  const names = []
  const inlets = []
  for (const [index, item] of entries.entries()) {
    for (const suffix of ['', '-地区优选', '-智能优选', ...probes, '-v4', '-v3', '-v2', '-主', '-备', '-v1']) names.push(item.group + suffix)
    const inlet = (name, port, proxy) => ({ name, type: 'mixed', listen: '127.0.0.1', port, proxy, udp: false })
    inlets.push(inlet(item.group.toLowerCase(), item.port, item.group))
    // Never change a live supplier selector to discover a candidate's exit.
    probes.forEach((suffix, lane) => {
      const port = 47900 + index * 4 + lane
      inlets.push(inlet('rm-magpie-geo-' + port, port, item.group + suffix))
    })
  }
  if (groups.concat(proxies).some(p => p && names.includes(p.name))) return config
  const pool = config['proxy-providers']
  if (pool !== undefined && (!pool || typeof pool !== 'object' || Array.isArray(pool))) return config
  const providers = Object.keys(pool || {})
  if (providers.some(name => names.includes(name))) return config

  // Ask Mihomo to expand include-all with its own regex dialect. Do not place
  // filters on the safety sentinel: exclude-filter could remove REJECT itself.
  // The helper intersects every slot with the *resolved* source Smart group,
  // including provider filters, exclude-type and explicitly listed members.
  const listed = Array.isArray(source.proxies) ? source.proxies : []
  const all = source['include-all'] || source['include-all-proxies']
  const nodes = proxies.filter(p => p && typeof p.name === 'string' && p.name && p.type && listed.includes(p.name) &&
    !/^(direct|reject|reject-?drop|pass|compatible|dns|select|smart|fallback|url-test|load-balance)$/i.test(p.type) &&
    !/^(DIRECT|REJECT|REJECT-DROP|PASS|GLOBAL|COMPATIBLE|RM-.*)$/i.test(p.name)).map(p => p.name)
  const use = source['include-all'] || source['include-all-providers'] ? providers :
    providers.filter(name => Array.isArray(source.use) && source.use.includes(name))
  if (!nodes.length && !use.length && !(all && proxies.length)) return config

  const listeners = config.listeners || []
  const conflict = value => String(value).split(/[,/]/).some(part => {
    const range = part.trim().match(/^(\d+)(?:\s*-\s*(\d+))?$/)
    if (!range) return true
    const low = Number(range[1]), high = Number(range[2] || range[1])
    return low > high || inlets.some(e => e.port >= low && e.port <= high)
  })
  if (listeners.some(l => !l || typeof l.name !== 'string' ||
    inlets.some(e => e.name === l.name) ||
    (l.port !== undefined && conflict(l.port)))) return config
  for (const key of ['port', 'socks-port', 'mixed-port', 'redir-port', 'tproxy-port']) {
    if (config[key] != null && conflict(config[key])) return config
  }
  for (const addr of [config['external-controller'], config['external-controller-tls'], config.dns && config.dns.listen]) {
    if (addr && conflict(String(addr).split(':').pop())) return config
  }

  for (const {group} of entries) {
    const auto = group + '-地区优选'
    for (const name of [auto, ...probes.map(s => group + s)]) {
      const slot = { name, type: 'select', hidden: true, proxies: ['REJECT', ...nodes], 'empty-fallback': 'REJECT' }
      if (all) slot['include-all-proxies'] = true
      if (use.length) slot.use = use.slice()
      groups.push(slot)
    }
    groups.push({ name: group, type: 'select', hidden: false, proxies: [auto, 'REJECT'], 'empty-fallback': 'REJECT' })
    groups.push({ name: group + '-v4', type: 'select', hidden: true, proxies: ['REJECT', source.name] })
  }
  config.listeners = listeners.concat(inlets)
  return config
}
