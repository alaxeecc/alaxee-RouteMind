// RouteMind 24.5 · 每张卡片仅对一个服务生效。先在代理页选主节点，备用可留 REJECT。
function main(config) {
  const service = '__SERVICE__'
  const domains = {
    Claude: ['anthropic.com', 'claude.ai', 'claude.com', 'claudeusercontent.com', 'claudeassets.com'],
    OpenAI: ['openai.com', 'chatgpt.com', 'oaistatic.com', 'oaiusercontent.com'],
    OpenCode: ['opencode.ai']
  }[service]
  const groups = config && config['proxy-groups']
  if (!domains || !Array.isArray(groups) || !Array.isArray(config.rules)) return config
  const smart = groups.filter(g => g && String(g.type).toLowerCase() === 'smart')
  const source = smart.find(g => g.name === 'SMART-NEXUS') || smart[0]
  if (!source) return config
  const group = 'RM-AI-' + service
  const slots = [group + '-主', group + '-备']
  const marker = group + '-v1'
  const names = [group, ...slots, marker]
  const proxies = Array.isArray(config.proxies) ? config.proxies : []
  // Existing groups may belong to the user; do not change them or inject references.
  if (groups.concat(proxies).some(p => p && names.includes(p.name))) return config
  const eligible = proxies.filter(p => p && typeof p.name === 'string' && p.name && p.type &&
    !/^(direct|reject|reject-?drop|pass|compatible|dns|select|smart|fallback|url-test|load-balance)$/i.test(p.type) &&
    !/^(DIRECT|REJECT|REJECT-DROP|PASS|GLOBAL|COMPATIBLE|RM-.*)$/i.test(p.name))
  const listed = Array.isArray(source.proxies) ? source.proxies : []
  const all = source['include-all'] || source['include-all-proxies']
  const nodes = eligible.map(p => p.name).filter(n => all || listed.includes(n))
  const pool = config['proxy-providers'] || {}
  if (typeof pool !== 'object' || Array.isArray(pool)) return config
  const providers = Object.keys(pool)
  if (providers.some(n => names.includes(n))) return config
  const use = source['include-all'] || source['include-all-providers'] ? providers :
    providers.filter(n => Array.isArray(source.use) && source.use.includes(n))
  if (!nodes.length && !use.length) return config
  for (const name of slots) {
    // Smart filters can remove or reorder REJECT. Expose the selected sources
    // for manual choice without letting a filter pick the first real node.
    const slot = { name, type: 'select', proxies: ['REJECT', ...nodes], 'empty-fallback': 'REJECT' }
    if (use.length) slot.use = use.slice()
    groups.push(slot)
  }
  groups.push({ name: group, type: 'select', proxies: slots })
  groups.push({ name: marker, type: 'select', proxies: ['REJECT'], hidden: true })
  // Keep explicit user rules ahead of us, but never put generated web/download rules first.
  const i = config.rules.findIndex(r => typeof r === 'string' &&
    /^(?:MATCH,|FINAL,|GEOSITE,geolocation-!cn,|RULE-SET,rm-(?:medium|heavy|direct),|AND,.*,(?:网页竞速|下载优选)$)/i.test(r.trim()))
  const rules = domains.map(d => 'DOMAIN-SUFFIX,' + d + ',' + group)
  config.rules.splice(i < 0 ? config.rules.length : i, 0, ...rules)
  return config
}
