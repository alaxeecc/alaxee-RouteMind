// Compare opt-in image recovery in a sandboxed Edge with fully intercepted, synthetic pages.
const { execFileSync } = require('node:child_process')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')
const { setTimeout: delay } = require('node:timers/promises')
const { chromium } = require('playwright-core')

const sources = {
  '26.10': execFileSync('git', ['show', '0588912fa45de263efbb9c6e04d10a6167f19989:browser/page.js'],
    { cwd: __dirname, encoding: 'utf8' }),
  current: readFileSync(join(__dirname, '../../browser/page.js'), 'utf8'),
}
const cases = [
  { name: 'offline', outage: true, delayMs: 80 },
  { name: 'fast', delayMs: 80 },
  { name: 'slow', delayMs: 1000 },
  { name: 'mixed', delayMs: 400, slowFirst: true },
  { name: 'recovering', delayMs: 80, slowPair: true },
  { name: 'gallery', delayMs: 80, count: 15 },
]
const svg = '<svg xmlns="http://www.w3.org/2000/svg" width="20" height="20"><rect width="20" height="20" fill="green"/></svg>'

async function trial(browser, version, { name, outage, delayMs, slowFirst, slowPair, count = 6 }) {
  const goal = Math.min(count, 12)
  const html = '<!doctype html><body>' + Array.from({ length: count }, (_, index) =>
    `<img width="${40 + index * 5}" height="60" src="/${index}">`).join('')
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
      const index = Number(new URL(route.request().url()).pathname.slice(1))
      const latency = slowFirst && index === count - 1 ? 1800 : slowPair && index >= count - 2 ? 1000 : delayMs
      await delay(latency)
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
    if (failed !== count) throw Error('Unexpected initial failure count')
    if (outage) {
      await delay(1200)
      online = true
      await context.setOffline(false)
    }
    try {
      await page.waitForFunction(n => completedAt.length >= n, goal, { timeout: 7000 })
    } catch (error) {
      if (error.name !== 'TimeoutError') throw error
    }
    const result = await page.evaluate(n => ({ recovered: inspectPage('stop').loaded,
      largest: [...document.images].slice(-n).filter(image => image.naturalWidth).length,
      firstMs: completedAt.length ? Math.round(completedAt[0] - started) : null,
      lastMs: completedAt.length === n ? Math.round(completedAt.at(-1) - started) : null }), goal)
    return { version, name, offline, retries, peak, ...result }
  } finally { await context.close() }
}

async function run() {
  const browser = await chromium.launch({ channel: 'msedge', headless: true, chromiumSandbox: true,
    proxy: { server: 'http://127.0.0.1:1' }, args: ['--disable-background-networking'] })
  try {
    for (const scenario of cases) {
      for (let round = 1; round <= 3; round++) {
        const versions = Object.keys(sources)
        if (round === 2) versions.reverse()
        for (const version of versions) {
          try {
            const result = await trial(browser, version, scenario)
            console.log(JSON.stringify({ round, ...result }))
            if (result.lastMs === null || result.offline || result.peak > 4 || result.retries !== result.recovered) process.exitCode = 1
          } catch (error) {
            console.log(JSON.stringify({ round, version, name: scenario.name, error: error.name }))
            process.exitCode = 1
          }
        }
      }
    }
  } finally { await browser.close() }
}
run().catch(error => { console.error(error.name); process.exitCode = 1 })
