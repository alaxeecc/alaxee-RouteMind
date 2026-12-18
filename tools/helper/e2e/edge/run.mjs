// Windows Actions only. No user profile, external test hosts or installed extension.
import assert from 'node:assert/strict'
import { copyFile, mkdir, writeFile } from 'node:fs/promises'
import { dirname, join } from 'node:path'
import { pathToFileURL } from 'node:url'
import { createInterface } from 'node:readline'
import { setTimeout as delay } from 'node:timers/promises'

assert.ok(process.env.GITHUB_ACTIONS === 'true' && process.env.RUNNER_ENVIRONMENT === 'github-hosted' &&
  process.platform === 'win32', 'Requires a disposable GitHub-hosted Windows runner')
const [source, dir, port, directPort, spki] = process.argv.slice(2)
const load = file => import(pathToFileURL(join(source, file)).href)
const { chromium } = await import('playwright-core')
const { resolveRuntimeFiles } = await load('scripts/runtime-files.mjs')
const { buildChromeProxyConfig } = await load('src/core.js')
const settings = {
  mode: 'proxy', scheme: 'http', host: '127.0.0.1', port,
  localBypass: true, failoverDirect: false,
  whitelist: [{ host: 'allowed.example', includeSubdomains: true }],
  blacklist: [{ host: 'forced.allowed.example', includeSubdomains: true }]
}
const extension = join(dir, 'extension')
const { files, missing, bareImports, manifest } = await resolveRuntimeFiles(source)
assert.deepEqual([...missing, ...bareImports], [])
for (const file of files) {
  const dest = join(extension, file)
  await mkdir(dirname(dest), { recursive: true })
  await copyFile(join(source, file), dest)
}
// Pre-grant only the smart trial's existing optional permissions in this copy.
// The Proxy repo tests the interactive permission prompt with the original manifest.
assert.ok(manifest.optional_permissions.includes('webRequest'))
assert.deepEqual(manifest.optional_host_permissions, ['<all_urls>'])
manifest.optional_permissions = manifest.optional_permissions.filter(p => p !== 'webRequest')
manifest.permissions.push('webRequest')
manifest.host_permissions = manifest.optional_host_permissions
delete manifest.optional_host_permissions
await writeFile(join(extension, 'manifest.json'), JSON.stringify(manifest))
await writeFile(join(extension, 'fixture.html'), '<!doctype html><title>Route test</title>')

const context = await chromium.launchPersistentContext(join(dir, 'profile'), {
  channel: 'msedge', headless: false, chromiumSandbox: true, timeout: 30000,
  ignoreDefaultArgs: ['--disable-extensions'],
  args: [
    `--disable-extensions-except=${extension}`, `--load-extension=${extension}`,
    `--ignore-certificate-errors-spki-list=${spki}`,
    `--host-resolver-rules=MAP *.example 127.0.0.1:${directPort}, MAP * ~NOTFOUND, EXCLUDE 127.0.0.1`,
    '--disable-background-networking', '--no-first-run', '--disable-sync', '--disable-quic'
  ]
})
const input = createInterface({ input: process.stdin })
const phases = input[Symbol.asyncIterator]()
async function checkpoint(name, next) {
  console.log(name)
  assert.equal((await phases.next()).value, next)
}

try {
  console.error('Edge:', context.browser()?.version())
  const isProxy = worker => worker.url().endsWith('/background.js')
  const worker = context.serviceWorkers().find(isProxy) ??
    await context.waitForEvent('serviceworker', { predicate: isProxy, timeout: 15000 })
  const fixture = await context.newPage()
  await fixture.goto(new URL('/fixture.html', worker.url()).href)
  const loadedVersion = await fixture.evaluate(() => chrome.runtime.getManifest().version)
  assert.equal(loadedVersion, manifest.version, 'Edge must load the pinned extension version')
  console.error('Edge loaded Alaxee Proxy:', loadedVersion)
  const send = (type, fields = {}) => fixture.evaluate(msg => chrome.runtime.sendMessage(msg), { type, ...fields })
  const value = buildChromeProxyConfig(settings)
  const write = await send('MANUAL_PROXY_WRITE', { settings, value })
  assert.ok(['applied', 'unchanged'].includes(write.status), JSON.stringify(write))
  const page = await context.newPage()
  const url = (host, path) => `https://${host}/edge/${path}`
  async function visit(host, path, node) {
    const response = await page.goto(url(host, path), { timeout: 10000 })
    assert.equal(response.status(), 200, path)
    assert.equal(await response.text(), `${node}:/edge/${path}`, path)
    console.error(`Edge HTTPS ${path}: ${node}`)
  }
  const learned = 'learned.example'
  const forced = 'child.forced.allowed.example'
  const allowed = 'child.allowed.example'
  await visit('browser.example', 'normal', 'ordinary')
  await visit(allowed, 'normal-allow', 'direct')
  await visit(forced, 'normal-force', 'ordinary')
  const start = await send('SMART_BETA_START', { consent: true, directTrialConsent: true })
  assert.equal(start.status, 'started')
  const status = () => send('SMART_BETA_STATUS')
  const route = async host => (await send('SMART_BETA_CURRENT_ROUTE', { host })).route
  async function waitRoute(want) {
    const deadline = Date.now() + 8000
    while (Date.now() < deadline) {
      if (await route(learned) === want) return
      await delay(100)
    }
    assert.fail(`Expected ${learned} ${want}: ${JSON.stringify(await status())}`)
  }
  assert.equal((await status()).proxyFailureTrialConsent, false)
  await visit(allowed, 'smart-allow', 'direct')
  await visit(forced, 'smart-force', 'ordinary')
  await visit(learned, 'train', 'ordinary')
  // Three comparable requests in a regular tab drive the product observer.
  // Don't inject a PAC or a learned decision into the running extension.
  const sample = path => page.evaluate(async path => {
    const response = await fetch(`/edge/${path}`, { cache: 'no-store' })
    return response.text()
  }, path)
  for (let i = 0; i < 3; i++) {
    assert.equal(await sample(`sample-${i}`), `ordinary:/edge/sample-${i}`)
    await delay(250)
  }
  await waitRoute('direct')
  assert.equal(await sample('trial'), 'direct:/edge/trial')
  await waitRoute('proxy')
  assert.equal(await sample('reverted'), 'ordinary:/edge/reverted')
  console.error('Edge smart learning: 3 ordinary samples -> direct trial -> ordinary')
  await visit('browser.example', 'before', 'ordinary')
  await checkpoint('before-switch', 'switched')
  await visit('browser.example', 'after', 'ordinary')
  await visit(forced, 'after-force', 'ordinary')
  await visit('offline.example', 'online-control', 'ordinary')
  await checkpoint('after-switch', 'offline')

  // The same reachable DIRECT server remains running while Mihomo is down.
  for (const [i, host] of ['offline.example', 'offline.example', 'offline.example', forced].entries()) {
    // A warm tunnel can reset when the core exits. Require the exact failed
    // navigation, not a timeout, a DNS error or an unrelated page failure.
    const target = url(host, `offline-${i}`)
    const probe = await context.newPage()
    try {
      await assert.rejects(probe.goto(target, { timeout: 10000 }), error => {
        const code = /net::ERR_(PROXY_CONNECTION_FAILED|TUNNEL_CONNECTION_FAILED|CONNECTION_RESET) at /.exec(error.message)?.[1]
        if (!code || !error.message.includes(` at ${target}\n`)) return false
        console.error(`Edge offline ${i}: ${host} ERR_${code}`)
        return true
      })
      assert.equal(await route(host), 'proxy')
    } finally {
      await probe.close()
    }
  }
  await visit(allowed, 'offline-allow', 'direct')
  const state = await status()
  assert.equal(state.status, 'active')
  assert.equal(state.proxyFailureTrialConsent, false)
  assert.equal(state.progress.trials, 0)
  assert.equal((await send('SMART_BETA_STOP')).status, 'off')
  const restored = await fixture.evaluate(() => chrome.proxy.settings.get({ incognito: false }))
  assert.equal(restored.levelOfControl, 'controlled_by_this_extension')
  assert.equal(restored.value.pacScript.data, value.pacScript.data)
  console.error('Edge offline: 4 proxy errors, whitelist reachable, baseline restored')
  console.log('offline-checked')
} finally {
  input.close()
  await context.close()
}
