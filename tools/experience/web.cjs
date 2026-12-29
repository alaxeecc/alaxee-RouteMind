// These checks only return timings and aggregate counts from isolated public pages.
const { chromium } = require('playwright-core')
const { localProxy } = require('./checks.cjs')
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
      r.top < innerHeight && r.left < innerWidth && !!im.currentSrc
  })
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
    images: visible.length,
    loaded: visible.filter(im => im.complete && im.naturalWidth > 0).length,
  }
}

async function measure(ctx, site, disableCache) {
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
  } catch (err) {
    out.failure = err.name
  } finally {
    await page.close()
  }
  return out
}

async function run() {
  const mode = process.argv[2] ?? 'sites'
  if (!['sites', 'cache'].includes(mode)) throw Error('Expected sites or cache')
  const browser = await chromium.launch({ channel: 'msedge', headless: true, proxy: localProxy(process.env.LAB_D) })
  try {
    const names = Object.keys(sites)
    for (let n = 0; n < 3; n++) {
      const order = mode === 'cache' ? ['github'] : names.slice(n).concat(names.slice(0, n))
      for (const site of order) {
        const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 } })
        try {
          const initial = await measure(ctx, site)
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

run().catch(err => { console.error(err.name); process.exitCode = 1 })
