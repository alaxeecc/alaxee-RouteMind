// RouteMind 24.9 · Magpie 供应商入口：只增加本机代理入口，不改浏览器规则。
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
  if (!source) return config

  const proxies = Array.isArray(config.proxies) ? config.proxies : []
  const probes = ['-检测', '-检测2', '-检测3', '-检测4']
  const names = []
  for (const item of entries) {
    for (const suffix of ['', '-智能优选', ...probes, '-v3', '-v2', '-主', '-备', '-v1']) names.push(item.group + suffix)
  }
  if (groups.concat(proxies).some(p => p && names.includes(p.name))) return config
  const pool = config['proxy-providers']
  if (pool !== undefined && (!pool || typeof pool !== 'object' || Array.isArray(pool))) return config
  const providers = Object.keys(pool || {})
  if (providers.some(name => names.includes(name))) return config

  const eligible = proxies.filter(p => p && typeof p.name === 'string' && p.name && p.type &&
    !/^(direct|reject|reject-?drop|pass|compatible|dns|select|smart|fallback|url-test|load-balance)$/i.test(p.type) &&
    !/^(DIRECT|REJECT|REJECT-DROP|PASS|GLOBAL|COMPATIBLE|RM-.*)$/i.test(p.name))
  const listed = Array.isArray(source.proxies) ? source.proxies : []
  const all = source['include-all'] || source['include-all-proxies']
  const nodes = eligible.map(p => p.name).filter(name => all || listed.includes(name))
  const use = source['include-all'] || source['include-all-providers'] ? providers :
    providers.filter(name => Array.isArray(source.use) && source.use.includes(name))
  if (!nodes.length && !use.length) return config

  // Validate both entries before mutating either. Mihomo accepts lists and ranges.
  const listeners = config.listeners || []
  const conflict = value => String(value).split(/[,/]/).some(part => {
    const range = part.trim().match(/^(\d+)(?:\s*-\s*(\d+))?$/)
    if (!range) return true
    const low = Number(range[1]), high = Number(range[2] || range[1])
    return low > high || entries.some(e => low <= e.port && e.port <= high)
  })
  if (listeners.some(l => !l || typeof l.name !== 'string' ||
    entries.some(e => e.group.toLowerCase() === l.name) ||
    (l.port !== undefined && conflict(l.port)))) return config
  const ports = ['port', 'socks-port', 'mixed-port', 'redir-port', 'tproxy-port']
  if (ports.some(k => config[k] != null && conflict(config[k]))) return config
  for (const addr of [config['external-controller'], config['external-controller-tls'], config.dns && config.dns.listen]) {
    if (addr && conflict(String(addr).split(':').pop())) return config
  }

  for (const item of entries) {
    // Only the user changes the outer selector. Testing a provider node must
    // never put it on the listener's live path, even for a single request.
    const auto = item.group + '-智能优选'
    for (const name of [auto, ...probes.map(s => item.group + s), item.group]) {
      const hidden = name !== item.group
      const slot = { name, type: 'select', hidden, proxies: [hidden ? 'REJECT' : auto, ...nodes], 'empty-fallback': 'REJECT' }
      if (use.length) slot.use = use.slice()
      groups.push(slot)
    }
    groups.push({ name: item.group + '-v3', type: 'select', proxies: ['REJECT'], hidden: true })
    listeners.push({
      name: item.group.toLowerCase(), type: 'mixed', listen: '127.0.0.1',
      port: item.port, proxy: item.group, udp: false
    })
  }
  config.listeners = listeners
  return config
}
