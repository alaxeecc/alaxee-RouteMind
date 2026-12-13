// Only import the CI-pinned extension modules. No browser or real profile is used.
const assert = require('node:assert/strict')
const fs = require('node:fs')
const path = require('node:path')
const { pathToFileURL } = require('node:url')
const vm = require('node:vm')

async function check(source, fixture) {
  const load = name => import(pathToFileURL(path.join(source, 'src', name)).href)
  const { buildChromeProxyConfig } = await load('core.js')
  const { createSmartBetaPolicy, buildSmartBetaPac } = await load('smart-beta-policy.js')
  // magpie.js writes JSON, which is also accepted by the test core as YAML.
  const profile = JSON.parse(fs.readFileSync(path.join(fixture, 'config.yaml'), 'utf8'))
  const port = profile['mixed-port']
  assert.ok(Number.isInteger(port) && port > 0 && port <= 65535)
  assert.ok(!profile.listeners.some(entry => entry.port === port))
  const settings = {
    mode: 'proxy', scheme: 'http', host: '127.0.0.1', port: String(port),
    localBypass: true, failoverDirect: false,
    whitelist: [{ host: 'allowed.example', includeSubdomains: true }],
    blacklist: [{ host: 'forced.allowed.example', includeSubdomains: true }]
  }
  const context = { enabled: true, consent: true, directTrialConsent: true,
    observationAuthorized: true, hostsAuthorized: true, epoch: 'fixture' }
  const policy = createSmartBetaPolicy()
  const now = Date.now()
  for (const host of ['learned.example', 'forced.allowed.example']) {
    assert.equal(policy.setMeasuredRoute(host, 'direct', context, now), true)
  }
  const ordinary = buildChromeProxyConfig(settings).pacScript.data
  const smart = buildSmartBetaPac(settings, policy, context, now)
  function verify(pac, learnedRoute) {
    const find = vm.runInNewContext(`${pac}\nFindProxyForURL`, {}, { timeout: 1000 })
    const route = host => find(`https://${host}/browser`, host)
    const expected = `PROXY 127.0.0.1:${port}`
    const browser = route('browser.example')
    assert.equal(browser, expected)
    assert.equal(route('localhost'), 'DIRECT')
    assert.equal(route('child.allowed.example'), 'DIRECT')
    assert.equal(route('forced.allowed.example'), expected)
    assert.equal(route('child.forced.allowed.example'), expected)
    assert.equal(route('learned.example'), learnedRoute ?? expected)
    return Number(browser.split(':').at(-1))
  }
  const endpoint = verify(ordinary)
  assert.equal(verify(smart, 'DIRECT'), endpoint)
  return endpoint
}

check(process.argv[2], process.argv[3]).then(port => console.log(port)).catch(error => {
  console.error(error)
  process.exitCode = 1
})
