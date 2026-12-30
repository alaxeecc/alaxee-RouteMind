// These checks only return timings and aggregate counts from isolated public pages.
const { localProxy, loadOrder } = require('./checks.cjs')
const { withDownload } = require('./load.cjs')
const { setTimeout: wait } = require('node:timers/promises')

const sites = {
  github: 'https://github.com/',
  commons: 'https://commons.wikimedia.org/wiki/Main_Page',
  baidu: 'https://www.baidu.com/',
}

function observe() {
  const metrics = window.metrics = { longTaskMs: 0, lcp: null, fontsDone: null }
  new PerformanceObserver(list => {
    for (const entry of list.getEntries()) {
      metrics.lcp = Math.round(entry.startTime)
      metrics.element = entry.element?.tagName
    }
  }).observe({ type: 'largest-contentful-paint', buffered: true })
  new PerformanceObserver(list => {
    for (const entry of list.getEntries()) metrics.longTaskMs += Math.round(entry.duration)
  }).observe({ type: 'longtask', buffered: true })
  document.fonts.addEventListener('loadingdone', () => { metrics.fontsDone = Math.round(performance.now()) })
}

function snapshot() {
  const nav = performance.getEntriesByType('navigation')[0]
  const resources = performance.getEntriesByType('resource')
  const last = predicate => Math.round(Math.max(0, ...resources.filter(predicate).map(r => r.responseEnd))) || null
  const visible = [...document.images].filter(im => {
    const r = im.getBoundingClientRect()
    return r.width > 0 && r.height > 0 && r.bottom > 0 && r.right > 0 &&
      r.top < innerHeight && r.left < innerWidth && (im.currentSrc || im.getAttribute('src') || im.srcset)
  })
  // A lazy image may not have a selected source yet. Don't count it as loaded or broken.
  const loaded = visible.filter(im => im.complete && im.naturalWidth > 0).length
  const broken = visible.filter(im => im.currentSrc && im.complete && !im.naturalWidth).length
  return {
    ...window.metrics,
    lastScript: last(r => r.initiatorType === 'script'),
    lastCss: last(r => r.initiatorType === 'link' && new URL(r.name).pathname.endsWith('.css')),
    lastBlocking: last(r => r.renderBlockingStatus === 'blocking'),
    cacheHits: resources.filter(r => r.deliveryType === 'cache').length,
    observationMs: Math.round(performance.now()),
    ttfb: Math.round(nav.responseStart),
    htmlEnd: Math.round(nav.responseEnd) || null,
    dom: Math.round(nav.domContentLoadedEventEnd) || null,
    fcp: Math.round(performance.getEntriesByName('first-contentful-paint')[0]?.startTime) || null,
    images: visible.length, loaded, broken, pending: visible.length - loaded - broken,
  }
}

async function measure(ctx, site, disableCache, followUp = false) {
  const out = { site, errors: {}, aborted: 0 }
  const page = await ctx.newPage()
  const count = req => {
    const type = req.resourceType()
    out.errors[type] = (out.errors[type] || 0) + 1
  }
  page.on('requestfailed', req => {
    if (req.failure()?.errorText === 'net::ERR_ABORTED') out.aborted++
    else count(req)
  })
  page.on('response', res => { if (res.status() >= 400) count(res.request()) })
  try {
    if (disableCache !== undefined) {
      const session = await ctx.newCDPSession(page)
      await session.send('Network.enable')
      await session.send('Network.setCacheDisabled', { cacheDisabled: disableCache })
    }
    await page.addInitScript(observe)
    const start = performance.now()
    const response = await page.goto(sites[site], { waitUntil: 'commit', timeout: 12000 })
    out.http = response.status()
    if (!response.ok()) return { ...out, failure: 'http' }
    await wait(Math.max(0, 8000 - (performance.now() - start)))
    Object.assign(out, await page.evaluate(snapshot))
    if (followUp && (!out.lcp || !out.images || out.pending || out.broken)) {
      await wait(Math.max(0, 15000 - (performance.now() - start)))
      out.late = await page.evaluate(snapshot)
    }
  } catch (err) {
    out.failure = err.name
  } finally {
    await page.close()
  }
  return out
}

async function run() {
  const { chromium } = require('playwright-core')
  const mode = process.argv[2] ?? 'sites'
  if (!['sites', 'cache', 'load'].includes(mode)) throw Error('Expected sites, cache or load')
  const browser = await chromium.launch({ channel: 'msedge', headless: true, chromiumSandbox: true, proxy: localProxy(process.env.LAB_D) })
  try {
    const names = Object.keys(sites)
    for (let n = 0; n < 3; n++) {
      const order = mode === 'cache' ? ['github'] : names.slice(n).concat(names.slice(0, n))
      for (const site of order) for (const paired of mode === 'load' ? loadOrder(n + 1) : [false]) {
        const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } })
        try {
          const visit = () => measure(ctx, site, undefined, mode === 'load')
          const initial = paired ? await withDownload(visit) : await visit()
          console.log(JSON.stringify({ round: n + 1, visit: 'initial', ...initial }))
          if (mode !== 'cache') continue
          // Share the initial visit in each pair. Bypass applies to one new page only.
          for (const disable of n % 2 ? [false, true] : [true, false]) {
            const result = await measure(ctx, site, disable)
            console.log(JSON.stringify({ round: n + 1, visit: disable ? 'bypass' : 'normal', ...result }))
          }
        } finally {
          await ctx.close()
        }
      }
    }
  } finally {
    await browser.close()
  }
}

if (require.main === module) run().catch(err => { console.error(err.name); process.exitCode = 1 })
module.exports = { measure, snapshot }
