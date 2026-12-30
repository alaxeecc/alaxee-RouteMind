// Run explicitly against public fixtures. Each trial uses a disposable Edge process.
const { setTimeout: wait } = require('node:timers/promises')
const { fixture, localProxy, verifyFile, summarize, planTrials } = require('./checks.cjs')
const { withDownload } = require('./load.cjs')

const seconds = ms => Math.round(ms) / 1000

const home = 'https://huggingface.co/'
const models = home + 'models'

// Keep both pages on their normal connections. CDP applies the first matching rule.
async function limitSite(session, frameId, policy) {
  const rules = [{ urlPattern: home + '*', latency: 0, downloadThroughput: 192 * 1024, uploadThroughput: -1 }]
  if (policy === 'exempt') rules.unshift({ urlPattern: models, latency: 0, downloadThroughput: -1, uploadThroughput: -1 })
  else if (policy !== 'shared') throw Error('Unknown throttle policy')
  const { ruleIds } = await session.send('Network.emulateNetworkConditionsByRule', {
    offline: false, matchedNetworkConditions: rules,
  })
  if (ruleIds.length !== rules.length || new Set(ruleIds).size !== rules.length || !ruleIds.every(Boolean)) {
    throw Error('Missing or ambiguous network rules')
  }
  // ExtraInfo can arrive before requestWillBeSent. Redirects can reuse request IDs.
  const documents = [], applied = new Map()
  session.on('Network.requestWillBeSent', ({ type, frameId: frame, request, requestId }) => {
    if (type !== 'Document' || frame !== frameId) return
    const first = documents.length === 0
    const exact = request.url === (first ? home : models) && !request.urlFragment
    documents.push({ requestId, exact })
  })
  session.on('Network.requestWillBeSentExtraInfo', ({ requestId, appliedNetworkConditionsId }) => {
    applied.set(requestId, applied.has(requestId) ? null : appliedNetworkConditionsId)
  })
  return () => documents.length === 2 && documents[0].requestId !== documents[1].requestId &&
    documents.every(({ requestId, exact }, index) => exact && !!requestId &&
      applied.get(requestId) === (index === 0 ? ruleIds.at(-1) : ruleIds[0]))
}

// Keep connection IDs in memory only. No protocol or reuse inference on a missing response.
async function observeProtocol(ctx, page, out, throttle) {
  const session = await ctx.newCDPSession(page)
  const { frameTree } = await session.send('Page.getFrameTree')
  let homeConnection, targetId, start
  session.on('Network.requestWillBeSent', ({ type, frameId, request, requestId, timestamp }) => {
    if (type !== 'Document' || frameId !== frameTree.frame.id) return
    // Redirects can reuse the CDP request ID. Never count a different document's body.
    const target = request.url === models
    if (!target && (!targetId || targetId !== requestId)) return
    targetId = target ? requestId : undefined
    start = timestamp
    delete out.modelsProtocol
    delete out.sameConnection
    delete out.modelsDecodedBytes
    delete out.modelsLastDataMs
    delete out.modelsTransfer
  })
  session.on('Network.responseReceived', ({ type, frameId, response, requestId }) => {
    if (type !== 'Document' || frameId !== frameTree.frame.id) return
    if (response.url === home) {
      out.homeProtocol = response.protocol
      homeConnection = response.connectionId
    } else if (targetId && requestId === targetId && !out.modelsTransfer && response.url === models) {
      out.modelsProtocol = response.protocol
      if (homeConnection && response.connectionId) out.sameConnection = homeConnection === response.connectionId
      out.modelsDecodedBytes = 0
    }
  })
  session.on('Network.dataReceived', ({ requestId, dataLength, timestamp }) => {
    if (!targetId || requestId !== targetId || out.modelsDecodedBytes === undefined ||
        out.modelsTransfer || !(dataLength > 0)) return
    out.modelsDecodedBytes += dataLength
    if (timestamp >= start) out.modelsLastDataMs = Math.round((timestamp - start) * 1000)
  })
  for (const [event, state] of [['loadingFinished', 'finished'], ['loadingFailed', 'failed']]) {
    session.on(`Network.${event}`, ({ requestId }) => {
      if (targetId && requestId === targetId && !out.modelsTransfer) out.modelsTransfer = state
    })
  }
  await session.send('Network.enable')
  if (throttle !== undefined) return limitSite(session, frameTree.frame.id, throttle)
}

async function browse(browser, port, { disableHttp2, streams, deferImages, scroll, throttle, direct } = {}, bytes) {
  const ctx = await browser.newContext({ proxy: localProxy(port), viewport: { width: 1440, height: 900 } })
  const out = { errors: 0, aborted: 0, lcp: null }
  const protocol = {}
  let stage = 'setup', stopTrace, verifyRules, initialBytes
  try {
    const page = await ctx.newPage()
    if (disableHttp2 !== undefined || streams || throttle) verifyRules = await observeProtocol(ctx, page, protocol, throttle)
    if (streams) stopTrace = await require('./streams.cjs').startTrace(browser)
    const imageProbe = deferImages !== undefined || throttle ? require('./viewport.cjs') : null
    let start
    const elapsed = () => performance.now() - start
    const release = scroll ? () => elapsed() >= imageProbe.releaseMs : undefined
    // Taking a snapshot alone must not install routes or disable the HTTP cache.
    const counts = deferImages === undefined ? {} : await imageProbe.observeImages(page, deferImages, release)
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
    initialBytes = bytes?.()
    start = performance.now()
    let link = null
    if (!direct) {
      stage = 'home'
      const response = await page.goto(home, { waitUntil: 'commit', timeout: 8000 })
      out.http = response.status()
      if (!response.ok()) return Object.assign(out, { failure: 'http', stage })
      if (scroll) {
        stage = 'scroll'
        out.shots = []
        await imageProbe.scrollHome(page, counts, elapsed, out.shots)
      }
      // Cold-start comparisons click at the first opportunity. Never charge the 8 s observation to one side.
      if (direct === undefined) {
        await wait(Math.max(0, 8000 - elapsed()))
        out.lcp = await page.evaluate(() => window.lastLcp ? Math.round(window.lastLcp) / 1000 : null)
        if (imageProbe) out.viewport = await imageProbe.imageCounts(page, counts)
      } else if (out.http !== 200 || page.url() !== home) return Object.assign(out, { failure: 'home', stage })
      stage = 'link'
      link = page.locator('a[href="/models"]:visible').first()
      await link.waitFor({ timeout: 3000 })
      if (scroll || throttle || direct === false) out.clickAtMs = Math.round(elapsed())
    }
    await navigate(page, link, out)
    if (direct !== undefined && out.navigation !== undefined) out.totalMs = Math.round(elapsed())
  } catch (err) {
    out.stage = stage
    out.failure = err.name
  } finally {
    if (initialBytes !== undefined) out.downloadBytes = bytes() - initialBytes
    // A response during trace shutdown must not change the timed navigation result.
    // CDP tracks the latest target. Don't attach a replacement's body to the first request.
    if (verifyRules) out.rulesVerified = verifyRules()
    if (out.documentRequests === 1 && out.modelsRequest !== undefined) Object.assign(out, protocol)
    else if (protocol.homeProtocol) out.homeProtocol = protocol.homeProtocol
    if (stopTrace) out.stream = await stopTrace().catch(() => ({ state: 'incomplete' }))
    await ctx.close()
  }
  return out
}

// click() waits for navigation too. Separate a blocked link from a pending document.
// Keep the original deadlines; classify by observed events, not Playwright error text.
async function navigate(page, link, out) {
  const start = performance.now()
  const elapsed = () => seconds(performance.now() - start)
  let document, stage = link === null ? 'direct' : 'click', invalid
  out.documentRequests = 0
  const events = {
    request(req) {
      if (!req.isNavigationRequest()) return
      // Playwright can report a navigation before its frame exists.
      try { if (req.frame() !== page.mainFrame()) return } catch { return }
      out.documentRequests++
      // Freeze the first attempt even when the page retries or redirects on its own.
      if (out.documentRequests > 1 || req.redirectedFrom()) {
        invalid ??= req.url() === models ? 'replacement' : 'address'
        return
      }
      if (req.url() !== models) {
        invalid = 'address'
        return
      }
      document = req
      out.modelsRequest = elapsed()
      stage = 'response'
    },
    requestfinished(req) {
      if (req === document && !invalid) out.modelsFinished = elapsed()
    },
    domcontentloaded() {
      if (!invalid && out.modelsCommit !== undefined && page.url() === models) out.modelsDom = elapsed()
    },
    requestfailed(req) {
      if (req === document) invalid ??= 'request'
    },
    response(res) {
      if (!document || invalid || res.request() !== document) return
      out.modelsHttp = res.status()
      out.modelsResponse = elapsed()
      if (out.modelsHttp !== 200) invalid = 'http'
      stage = 'commit'
    },
    framenavigated(frame) {
      if (frame !== page.mainFrame() || invalid || !document) return
      if (frame.url() !== models) {
        invalid = 'address'
        return
      }
      if (out.modelsResponse === undefined) return
      out.modelsCommit ??= elapsed()
      stage = 'navigation'
    },
  }
  for (const [name, handler] of Object.entries(events)) page.on(name, handler)
  try {
    if (link === null) {
      await page.goto(models, { waitUntil: 'commit', timeout: 10000 })
    } else {
      await link.click({ timeout: 10000 })
      out.clickReturned = elapsed()
    }
    if (invalid) return
    if (stage === 'click') stage = 'navigation'
    await page.waitForURL(models, { waitUntil: 'commit', timeout: 10000 })
    if (invalid) return
    if (!document || out.modelsHttp !== 200 || out.modelsCommit === undefined) {
      invalid = stage
      return
    }
    stage = 'heading'
    await page.getByRole('heading', { name: /^Models\b/i }).first().waitFor({ timeout: 12000 })
    if (page.url() !== models) invalid ??= 'address'
    if (!invalid) out.navigation = elapsed()
  } catch (err) {
    out.stage = invalid ?? stage
    out.failure = err.name
  } finally {
    for (const [name, handler] of Object.entries(events)) page.off(name, handler)
    try { out.exact = page.url() === models } catch { out.exact = false }
    if (invalid && !out.failure) out.stage = out.failure = invalid
    if (out.failure) out.failedAfter = elapsed()
  }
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

async function trial(browser, settings) {
  const { mode, path, paired, source } = settings
  const daily = process.env.LAB_D
  if (mode === 'web') {
    const visit = async bytes => ({ web: await browse(browser, daily, settings, bytes) })
    return paired ? withDownload(visit, { waitForData: settings.direct !== undefined }) : visit()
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
  const { chromium } = require('playwright-core')
  const [scenario, ...paths] = process.argv.slice(2)
  const trials = planTrials(scenario, paths, process.env)
  const results = new Map()
  for (const settings of trials) {
    const { mode, path, parallel } = settings
    const args = parallel ? ['--enable-features=ParallelDownloading'] : []
    if (settings.disableHttp2) args.push('--disable-http2')
    const browser = await chromium.launch({ channel: 'msedge', headless: true, chromiumSandbox: true,
      proxy: localProxy(process.env.LAB_D), args })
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

module.exports = { browse, navigate, observeProtocol }
if (require.main === module) run().catch(err => { console.error(err.name); process.exitCode = 1 })
