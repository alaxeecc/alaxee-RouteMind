// Apply the embedded override once to a synthetic Smart profile, never a user file.
const fs = require('node:fs')
const { script, override, nodes, cert } = JSON.parse(fs.readFileSync(0, 'utf8'))
const apply = new Function(script + ';return main')()
// Pass only the real revision marker through Smart, not the web rules or providers.
const routeMind = new Function(override + ';return main')()
const markers = routeMind({})['proxy-groups'].filter(g => /^RM-覆写版本-\d+$/.test(g.name))
if (markers.length !== 1) throw new Error('Expected one RouteMind revision marker')
const proxy = name => ({ name, type: 'http', server: '127.0.0.1', port: nodes[name] })
const profile = {
  'mixed-port': 17890, 'allow-lan': false, mode: 'rule', 'find-process-mode': 'off',
  'unified-delay': false, 'geo-auto-update': false,
  // Spelling used by Mihomo's RawTLS. Trust is local to the temporary core.
  tls: { 'custom-certifactes': [cert] },
  proxies: ['primary', 'openai', 'ordinary', 'api'].map(proxy),
  'proxy-providers': { fixture: { type: 'file', path: './fixture.yaml' } },
  'proxy-groups': [{ name: 'SMART-NEXUS', type: 'smart', 'include-all-proxies': true, 'exclude-filter': '^(ordinary|api)$',
    use: ['fixture'], url: 'http://127.0.0.1:18080/health', interval: 600, lazy: true,
    uselightgbm: false, collectdata: false }, ...markers],
  rules: ['DST-PORT,24441,api', 'DST-PORT,24442,api', 'MATCH,ordinary']
}
fs.writeFileSync(process.argv[2] + '/fixture.yaml', JSON.stringify({ proxies: [proxy('backup')] }))
fs.writeFileSync(process.argv[2] + '/config.yaml', JSON.stringify(apply(profile)))
