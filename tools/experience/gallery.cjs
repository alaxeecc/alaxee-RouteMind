// Compare opt-in image recovery in a sandboxed Edge with fully intercepted, synthetic pages.
const { execFileSync } = require('node:child_process')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const { setTimeout: delay } = require('node:timers/promises')
const { chromium } = require('playwright-core')

const sources = {
  '26.9': execFileSync('git', ['show', '984ea8b10d262e51ba3c2c7fec49e23db978659b:browser/page.js'],
    { cwd: __dirname, encoding: 'utf8' }),
  current: readFileSync(join(__dirname, '../../browser/page.js'), 'utf8'),
}
const html = '<!doctype html><body>' + Array.from({ length: 6 }, (_, index) =>
  `<img width="${40 + index * 5}" height="60" src="/${index}">`).join('')
const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20"><rect width="20" height="20" fill="green"/></svg>'

async function trial(browser, version, outage, delayMs) {
  const context = await browser.newContext({ serviceWorkers: 'block', acceptDownloads: false })
  try {
    const page = await context.newPage()
    let active = false, online = !outage, offline = 0, retries = 0, peak = 0, inFlight = 0
    await page.route('**/*', async route => {
      const type = route.request().resourceType()
      if (type === 'document') return route.fulfill({ contentType: 'text/html', body: html })
      if (type !== 'image' || !active) return route.abort('internetdisconnected')
      retries++
      if (!online) {
        offline++
        return route.abort('internetdisconnected')
      }
      peak = Math.max(peak, ++inFlight)
      await delay(delayMs)
      inFlight--
      return route.fulfill({ contentType: 'image/svg+xml', body: svg })
    })
    await page.goto('https://fixture.invalid/')
    await page.addScriptTag({ content: sources[version] })
    if (outage) await context.setOffline(true)
    active = true
    const failed = await page.evaluate(() => {
      window.completedAt = []
      document.addEventListener('load', ({ target }) => {
        if (target instanceof HTMLImageElement) completedAt.push(performance.now())
      }, true)
      window.started = performance.now()
      return inspectPage('watch').retryable
    })
    if (failed !== 6) throw Error('Expected six failed images before recovery')
    if (outage) {
      await delay(1200)
      online = true
      await context.setOffline(false)
    }
    try {
      await page.waitForFunction(() => completedAt.length === 6, null, { timeout: 3500 + 3 * delayMs })
    } catch (error) {
      if (error.name !== 'TimeoutError') throw error
    }
    const result = await page.evaluate(() => ({ recovered: inspectPage('stop').loaded,
      lastMs: completedAt.length === 6 ? Math.round(completedAt.at(-1) - started) : null }))
    return { version, outage, delayMs, offline, retries, peak, ...result }
  } finally { await context.close() }
}

async function run() {
  const browser = await chromium.launch({ channel: 'msedge', headless: true, chromiumSandbox: true,
    proxy: { server: 'http://127.0.0.1:1' }, args: ['--disable-background-networking'] })
  try {
    for (const [outage, delayMs] of [[true, 80], [false, 80], [false, 1000]]) {
      for (let round = 1; round <= 3; round++) {
        const versions = Object.keys(sources)
        if (round === 2) versions.reverse()
        for (const version of versions) console.log(JSON.stringify({ round, ...await trial(browser, version, outage, delayMs) }))
      }
    }
  } finally { await browser.close() }
}
run().catch(error => { console.error(error.name); process.exitCode = 1 })
