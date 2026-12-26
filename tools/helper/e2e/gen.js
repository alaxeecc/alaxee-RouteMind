// 用覆写生成端到端测试配置。用法：node gen.js <覆写.js> <输出目录>
// 传入隔离端口时使用 Smart 内核、真实覆写规则和最小的本地 Geo 数据。
const fs = require('fs')
const [, , overridePath, outDir, mixed, control, probe, nodePort, healthPort] = process.argv
const main = new Function(fs.readFileSync(overridePath, 'utf8') + ';return main')()
const base = {
  'mixed-port': 17890, 'external-controller': '127.0.0.1:19090', secret: 'testsecret', 'log-level': 'warning',
  proxies: [{ name: 'Alaxee-VPS-B', type: 'http', server: '127.0.0.1', port: 21004 }],
  'proxy-providers': { SUB: { type: 'file', path: './sub.yaml' } },
  'proxy-groups': [
    { name: 'SMART-NEXUS', type: 'smart', proxies: ['Alaxee-VPS-B'], use: ['SUB'], url: 'http://127.0.0.1:18080/204', interval: 600, tolerance: 50 },
    { name: 'VPS-MANUAL', type: 'select', proxies: ['Alaxee-VPS-B'] },
    { name: 'PROXY', type: 'select', proxies: ['SMART-NEXUS', 'VPS-MANUAL'] },
    { name: 'MANUAL-SELECT', type: 'select', proxies: ['SMART-NEXUS'], use: ['SUB'] }
  ],
  rules: ['MATCH,PROXY']
}
if (mixed) {
  base['mixed-port'] = +mixed
  base['external-controller'] = '127.0.0.1:' + control
  base['geodata-mode'] = true
  base['geodata-loader'] = 'standard'
  base['geox-url'] = { geoip: 'http://127.0.0.1:1/geoip', geosite: 'http://127.0.0.1:1/geosite' }
  base.proxies[0].port = +nodePort
  delete base['proxy-providers']
  base['proxy-groups'] = base['proxy-groups'].slice(0, 3)
  delete base['proxy-groups'][0].use
  base['proxy-groups'][0].url = `http://127.0.0.1:${healthPort}/health`
  // The test node maps only these two documentation IPs to local fixtures.
  // No hosts entry for either sniffer test: CONNECT must carry the restored name.
  base.hosts = { 'shell.example': '192.0.2.10', 'media.example': '192.0.2.11' }
  base.rules = [
    'DOMAIN,sniff-http.example,SMART-NEXUS', 'DOMAIN,example.com,SMART-NEXUS',
    // Block Edge's background destinations before even GEOIP can trigger DNS.
    'NOT,((OR,((DOMAIN,shell.example),(DOMAIN,media.example)))),REJECT',
    'MATCH,PROXY',
  ]
}
let c = main(JSON.parse(JSON.stringify(base)))
const onceRules = c.rules.slice()
c = main(c) // 重复执行一次，确认结果不变
if (JSON.stringify(c.rules) !== JSON.stringify(onceRules)) throw new Error('override rules are not idempotent')
fs.mkdirSync(outDir, { recursive: true })
if (mixed) {
  c.listeners.find(l => l.name === 'rm-probe').port = +probe
  // Geo{Site,IP}List protobuf: every field here is shorter than 128 bytes.
  const field = (tag, data) => [tag, data.length, ...data]
  const entry = (name, data) => field(10, [...field(10, Buffer.from(name)), ...field(18, data)])
  const site = (name, host) => entry(name, [8, 3, ...field(18, Buffer.from(host))])
  fs.writeFileSync(outDir + '/GeoSite.dat', Buffer.from([
    ...site('PRIVATE', 'lan.example'), ...site('CN', 'cn.example'),
    ...site('GEOLOCATION-!CN', 'media.example'),
  ]))
  fs.writeFileSync(outDir + '/GeoIP.dat', Buffer.from(entry('CN', [10, 4, 203, 0, 113, 0, 16, 24])))
} else {
  // Keep the standalone fakenet fixture compatible with non-Smart cores.
  for (const g of c['proxy-groups']) {
    if (g.type === 'smart') g.type = 'url-test'
    if (g.url || g.type === 'load-balance' || g.type === 'fallback') g.url = 'http://127.0.0.1:18080/204'
  }
  c.rules = c.rules.filter(r => !/GEOSITE|GEOIP|PROCESS-NAME/.test(r))
  if (process.env.DL_TEST_PORT) c.listeners.push({ name: 'rm-dltest', type: 'mixed', listen: '127.0.0.1', port: +process.env.DL_TEST_PORT, proxy: '下载优选', udp: false })
  fs.copyFileSync(__dirname + '/sub.yaml', outDir + '/sub.yaml')
}
delete c.profile
fs.writeFileSync(outDir + '/config.yaml', JSON.stringify(c, null, 1))
console.log('groups:', c['proxy-groups'].map((g) => g.name).join(', '))
