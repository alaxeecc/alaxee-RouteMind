// 用覆写生成端到端测试配置。用法：node gen.js <覆写.js> <输出目录>
// 测试内核（官方 mihomo）没有 smart 类型，所以 smart 换成 url-test；需要 geodata 的规则去掉。
const fs = require('fs')
const [, , overridePath, outDir] = process.argv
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
let c = main(JSON.parse(JSON.stringify(base)))
c = main(c) // 重复执行一次，确认结果不变
for (const g of c['proxy-groups']) {
  if (g.type === 'smart') { g.type = 'url-test'; for (const k of ['uselightgbm', 'collectdata', 'policy-priority']) delete g[k] }
}
c.rules = c.rules.filter((r) => !/GEOSITE|GEOIP|PROCESS-NAME/.test(r)).map((r) => r.replace('(DST-PORT,443)', '(DST-PORT,18443)')) // 测试网站的 https 在 18443
for (const g of c['proxy-groups']) if (g.url || g.type === 'load-balance' || g.type === 'fallback') g.url = 'http://127.0.0.1:18080/204' // 沙箱连不上 gstatic（没写 url 的分组默认也是 gstatic，测不通会被当成不可用）
delete c.profile
if (process.env.DL_TEST_PORT) c.listeners.push({ name: "rm-dltest", type: "mixed", listen: "127.0.0.1", port: +process.env.DL_TEST_PORT, proxy: "下载优选", udp: false }) // 模拟 IDM：直接进下载优选
fs.mkdirSync(outDir, { recursive: true })
fs.writeFileSync(outDir + '/config.yaml', JSON.stringify(c, null, 1))
fs.copyFileSync(__dirname + '/sub.yaml', outDir + '/sub.yaml')
console.log('groups:', c['proxy-groups'].map((g) => g.name).join(', '))
