// Run explicitly against public fixtures. Each trial uses a disposable Edge process.
const { chromium } = require('playwright-core')
const { setTimeout: wait } = require('node:timers/promises')
const { fixture, localProxy, verifyFile, summarize, planTrials } = require('./checks.cjs')
const { withDownload } = require('./load.cjs')

const seconds = ms => Math.round(ms) / 1000

async function browse(browser, port) {
  const ctx = await browser.newContext({ proxy: localProxy(port), viewport: { width: 1440, height: 900 } })
  const out = { errors: 0, aborted: 0, lcp: null }
  let stage = 'setup'
  try {
    const page = await ctx.newPage()
    const tracked = req => ['image', 'xhr', 'fetch', 'stylesheet', 'script', 'font'].includes(req.resourceType())
    page.on('requestfailed', req => {
      if (!tracked(req)) return
      if (req.failure()?.errorText === 'net::ERR_ABORTED') out.aborted++
      else out.errors++
    })
    page.on('response', res => { if (tracked(res.request()) && res.status() >= 400) out.errors++ })
    await page.addInitScript(() => {
      new PerformanceObserver(list => { window.lastLcp = list.getEntries().at(-1).startTime })
        .observe({ type: 'largest-contentful-paint', buffered: true })
    })
    stage = 'home'
    const start = performance.now()
    const response = await page.goto('https://huggingface.co/', { waitUntil: 'commit', timeout: 8000 })
    out.http = response.status()
    if (!response.ok()) return { ...out, failure: 'http', stage }
    await wait(Math.max(0, 8000 - (performance.now() - start)))
    out.lcp = await page.evaluate(() => window.lastLcp ? Math.round(window.lastLcp) / 1000 : null)
    stage = 'link'
    const link = page.locator('a[href="/models"]:visible').first()
    await link.waitFor({ timeout: 3000 })
    // click() waits for navigation too. Separate a blocked link from a pending document.
    stage = 'click'
    const click = performance.now()
    const target = req => req.isNavigationRequest() && new URL(req.url()).pathname === '/models' &&
      req.frame() === page.mainFrame()
    page.on('request', req => {
      if (target(req)) out.modelsRequest = seconds(performance.now() - click)
    })
    page.on('response', res => {
      if (target(res.request())) {
        out.modelsHttp = res.status()
        out.modelsResponse = seconds(performance.now() - click)
      }
    })
    await link.click({ timeout: 10000 })
    stage = 'navigation'
    await page.waitForURL('**/models*', { waitUntil: 'commit', timeout: 10000 })
    if (out.modelsHttp >= 400) return { ...out, failure: 'http', stage }
    stage = 'heading'
    await page.getByRole('heading', { name: /^Models\b/i }).first().waitFor({ timeout: 12000 })
    out.navigation = seconds(performance.now() - click)
  } catch (err) {
    out.stage = stage
    out.failure = err.name
  } finally {
    await ctx.close()
  }
  return out
}

async function download(page, sample) {
  let timer
  const start = performance.now()
  async function transfer() {
    const [file] = await Promise.all([
      page.waitForEvent('download', { timeout: 30000 }),
      page.locator('a').click({ noWaitAfter: true, timeout: 30000 }),
    ])
    const path = await file.path()
    const fileReady = seconds(performance.now() - start)
    const verified = await verifyFile(path, sample)
    const ms = performance.now() - start
    if (ms > 30000) return { status: 'timeout' }
    return { status: verified ? 'ok' : 'invalid', seconds: seconds(ms), fileReady }
  }
  try {
    const deadline = new Promise(resolve => { timer = setTimeout(() => resolve({ status: 'timeout' }), 30000) })
    return await Promise.race([transfer(), deadline])
  } catch (err) {
    return { status: err.name === 'TimeoutError' ? 'timeout' : 'failed' }
  } finally {
    clearTimeout(timer)
  }
}

async function trial(browser, { mode, path, paired, source }) {
  const daily = process.env.LAB_D
  if (mode === 'web') {
    const visit = async () => ({ web: await browse(browser, daily) })
    return paired ? withDownload(visit) : visit()
  }
  const ctx = await browser.newContext({ proxy: localProxy(process.env[`LAB_${path}`]), acceptDownloads: true })
  try {
    const page = await ctx.newPage()
    const sample = fixture(source)
    await page.setContent(`<a href="${sample.url}">Download</a>`)
    // Close the download context at its deadline even if navigation is still pending.
    const job = download(page, sample).finally(() => ctx.close())
    if (mode === 'solo') return await job
    const browsing = wait(1200).then(() => browse(browser, daily))
    const [out, web] = await Promise.all([job, browsing])
    return { ...out, web }
  } finally {
    await ctx.close()
  }
}

async function run() {
  const [scenario, ...paths] = process.argv.slice(2)
  const trials = planTrials(scenario, paths, process.env)
  const results = new Map()
  for (const settings of trials) {
    const { mode, path, parallel } = settings
    const args = parallel ? ['--enable-features=ParallelDownloading'] : []
    const browser = await chromium.launch({ channel: 'msedge', headless: true, proxy: localProxy(process.env.LAB_D), args })
    try {
      const result = { version: browser.version(), ...settings, ...await trial(browser, settings) }
      console.log(JSON.stringify(result))
      if (result.status) {
        const group = `${settings.source ? settings.source + ':' : ''}${path}:${mode}:${parallel ? 'parallel' : 'default'}`
        if (!results.has(group)) results.set(group, [])
        results.get(group).push(result)
      }
    } finally {
      await browser.close()
    }
  }
  for (const [group, rows] of results) console.log(JSON.stringify({ group, summary: summarize(rows) }))
}

run().catch(err => { console.error(err.name); process.exitCode = 1 })
