const { test } = require('node:test')
const assert = require('node:assert/strict')
const { mkdtemp, writeFile, rm } = require('node:fs/promises')
const { tmpdir } = require('node:os')
const { join } = require('node:path')
const { localProxy, verifyFile, summarize, validateRange, planTrials, responseInfo, videoTrials } = require('./checks.cjs')

test('navigation timeouts distinguish a pending document from a blocked click or rendering', async () => {
  const { EventEmitter } = require('node:events')
  const { navigate } = require('./edge.cjs')
  for (const [fault, expected] of [['blocked', 'click'], ['pending', 'response'], ['failed', 'request'],
    ['headers', 'commit'], ['http', 'http'], ['noNavigation', 'navigation'], ['wrongTarget', 'address'],
    ['wrongCommit', 'address'], ['wrongFinal', 'address'], ['heading', 'heading'], ['ok', null]]) {
    const page = new EventEmitter()
    let currentUrl = 'https://huggingface.co/'
    const frame = { url: () => currentUrl }
    page.mainFrame = () => frame
    page.url = frame.url
    const target = { isNavigationRequest: () => true, url: () => 'https://huggingface.co/models', frame: () => frame, redirectedFrom: () => null }
    const timeout = () => { throw Object.assign(Error(), { name: 'TimeoutError' }) }
    const link = { click: async opts => {
      assert.equal(opts.timeout, 10000)
      page.emit('request', { ...target, frame: () => ({}) })
      page.emit('request', { ...target, isNavigationRequest: () => false })
      page.emit('request', { ...target, frame: () => { throw Error('no frame yet') } })
      if (fault === 'blocked') timeout()
      if (fault === 'noNavigation') return
      if (fault === 'wrongTarget') {
        page.emit('request', { ...target, url: () => 'https://huggingface.co/models?different' })
        return
      }
      page.emit('request', target)
      if (fault === 'pending') timeout()
      if (fault === 'failed') { page.emit('requestfailed', target); timeout() }
      page.emit('response', { request: () => target, status: () => fault === 'http' ? 503 : 200 })
      if (fault === 'headers') timeout()
      if (fault === 'http') return
      currentUrl = target.url()
      if (fault === 'wrongCommit') currentUrl += '?different'
      page.emit('framenavigated', frame)
    } }
    page.waitForURL = async (matches, options) => {
      assert.deepEqual(options, { waitUntil: 'commit', timeout: 10000 })
      if (fault === 'noNavigation') timeout()
      assert.equal(matches, 'https://huggingface.co/models')
    }
    page.getByRole = () => ({ first: () => ({ waitFor: async options => {
      assert.equal(options.timeout, 12000)
      if (fault === 'heading') timeout()
      if (fault === 'wrongFinal') currentUrl += '#changed'
    } }) })
    const out = {}
    await navigate(page, link, out)
    assert.equal(out.stage ?? null, expected, fault)
    if (expected) {
      assert.equal(out.failure, ['http', 'address', 'replacement'].includes(expected) ? expected : 'TimeoutError')
      assert.equal(out.navigation, undefined)
    } else assert.ok(out.navigation >= out.modelsCommit)
    assert.equal(page.eventNames().length, 0)
  }
})

test('a visible heading cannot rescue missing evidence, a redirect or a failed first document', async () => {
  const { EventEmitter } = require('node:events')
  const { navigate } = require('./edge.cjs')
  for (const [fault, stage] of [['history', 'navigation'], ['missingHeaders', 'response'], ['missingCommit', 'commit'],
    ['redirect', 'replacement'], ['retry', 'request'], ['status', 'http'], ['duringHeading', 'replacement']]) {
    const page = new EventEmitter()
    const frame = { url: () => 'https://huggingface.co/models' }
    const first = { isNavigationRequest: () => true, frame: () => frame, url: frame.url, redirectedFrom: () => null }
    const next = { ...first, redirectedFrom: () => fault === 'redirect' ? first : null }
    const respond = (req, code) => page.emit('response', { request: () => req, status: () => code })
    function replace() {
      page.emit('request', next)
      respond(next, 200)
      page.emit('framenavigated', frame)
      page.emit('requestfinished', next)
      page.emit('domcontentloaded')
    }
    page.mainFrame = () => frame
    page.url = frame.url
    page.waitForURL = async () => {}
    page.getByRole = () => ({ first: () => ({ waitFor: async () => {
      if (fault === 'duringHeading') replace()
    } }) })
    const out = {}
    await navigate(page, { click: async () => {
      if (fault === 'history') return
      page.emit('request', first)
      if (fault === 'retry') {
        page.emit('requestfailed', first)
        respond(first, 200)
        page.emit('framenavigated', frame)
        page.emit('requestfinished', first)
        page.emit('domcontentloaded')
      } else if (fault !== 'missingHeaders') respond(first, fault === 'status' ? 204 : 200)
      if (['retry', 'status', 'redirect'].includes(fault)) replace()
      else if (fault !== 'missingCommit') page.emit('framenavigated', frame)
    } }, out)
    assert.equal(out.stage, stage, fault)
    assert.equal(out.failure, stage, fault)
    assert.equal(out.navigation, undefined)
    assert.equal(out.exact, true)
    assert.equal(out.modelsFinished, undefined)
    assert.equal(out.modelsDom, undefined)
    if (fault === 'retry') assert.equal(out.modelsHttp, undefined)
    if (fault === 'status') assert.equal(out.modelsHttp, 204)
    if (stage === 'replacement') assert.equal(out.documentRequests, 2)
    assert.equal(page.eventNames().length, 0)
  }
  const closed = new EventEmitter()
  closed.waitForURL = async () => { throw Object.assign(Error('closed'), { name: 'TargetClosedError' }) }
  closed.url = () => { throw Error('closed') }
  const out = {}
  await navigate(closed, { click: async () => {} }, out)
  assert.equal(out.exact, false)
  assert.equal(out.stage, 'navigation')
  assert.equal(out.failure, 'TargetClosedError')
  assert.equal(closed.eventNames().length, 0)
})

test('document completion and DOM readiness are distinct from heading visibility', async () => {
  const { EventEmitter } = require('node:events')
  const { navigate } = require('./edge.cjs')
  for (const state of ['partial', 'finished', 'dom']) {
    const page = new EventEmitter()
    const frame = { url: () => 'https://huggingface.co/models' }
    const req = { isNavigationRequest: () => true, frame: () => frame, url: frame.url, redirectedFrom: () => null }
    const replacement = { ...req, redirectedFrom: () => req }
    page.mainFrame = () => frame
    page.url = frame.url
    page.waitForURL = async () => {}
    page.getByRole = () => ({ first: () => ({ waitFor: async () => {
      throw Object.assign(Error(), { name: 'TimeoutError' })
    } }) })
    const out = {}
    await navigate(page, { click: async () => {
      const respond = r => page.emit('response', { request: () => r, status: () => 200 })
      page.emit('request', req)
      respond(req)
      page.emit('framenavigated', frame)
      if (state !== 'partial') page.emit('requestfinished', req)
      if (state === 'dom') page.emit('domcontentloaded')
    } }, out)
    assert.equal(out.stage, 'heading')
    assert.equal(out.failure, 'TimeoutError')
    assert.equal(out.documentRequests, 1)
    assert.equal(out.exact, true)
    assert.equal(out.navigation, undefined)
    assert.equal(Number.isFinite(out.modelsFinished), state !== 'partial')
    assert.equal(Number.isFinite(out.modelsDom), state === 'dom')
    assert.equal(page.eventNames().length, 0)
    const frozen = { ...out }
    page.emit('requestfinished', replacement)
    page.emit('domcontentloaded')
    assert.deepEqual(out, frozen)
  }
})

test('video compares only read-ahead, reverses order and ends at the baseline', () => {
  assert.throws(() => videoTrials('other'))
  assert.equal(videoTrials('smoke')[0].segments, 2)
  const base = videoTrials('baseline')
  assert.equal(base.length, 3)
  const trials = videoTrials('compare')
  assert.deepEqual(trials.map(t => t.readAhead), [24, 12, 12, 24, 24, 12])
  assert.deepEqual(trials.filter(t => t.readAhead === 12), base)
  assert.deepEqual(trials.filter(t => t.readAhead === 24), base.map(t => ({ ...t, readAhead: 24 })))
})

test('web and 1080p load pairs alternate only the download, then restore solo playback', () => {
  const web = planTrials('load', [], { LAB_D: '7890' })
  const video = videoTrials('load')
  for (const trials of [web, video]) {
    assert.deepEqual(trials.map(t => t.round), [1, 1, 2, 2, 3, 3])
    assert.deepEqual(trials.map(t => t.paired), [true, false, false, true, true, false])
  }
  assert.ok(web.every(t => t.path === 'D' && t.mode === 'web' && !t.parallel))
  assert.throws(() => planTrials('load', ['A'], { LAB_D: '7890' }))
  assert.throws(() => planTrials('load', [], {}))
  assert.ok(video.every(t => t.height === 1080 && t.readAhead === 12 && t.segments === 15 && t.maxSeconds === 90))
  const [long] = videoTrials('long')
  assert.ok(long.height === 1080 && !long.paired && long.segments * 4 === 300 && long.maxSeconds > 300)
})

test('protocol observations require main document responses and omit connection IDs and headers', async () => {
  const { EventEmitter } = require('node:events')
  const { observeProtocol } = require('./edge.cjs')
  const session = new EventEmitter()
  session.send = async method => {
    if (method === 'Page.getFrameTree') return { frameTree: { frame: { id: 'root' } } }
    assert.equal(method, 'Network.enable')
  }
  const out = {}
  await observeProtocol({ newCDPSession: async () => session }, {}, out)
  const emit = (path, connectionId, frameId = 'root', type = 'Document') => {
    const response = { url: `https://huggingface.co/${path}`, protocol: 'h2', connectionId, headers: {} }
    session.emit('Network.responseReceived', { type, frameId, response, requestId: path + connectionId })
  }
  const request = requestId => session.emit('Network.requestWillBeSent', {
    type: 'Document', frameId: 'root', requestId, request: { url: 'https://huggingface.co/models' },
  })
  emit('', 1)
  emit('models', 1)
  assert.deepEqual(out, { homeProtocol: 'h2' })
  request('models1')
  emit('models', 1, 'child')
  emit('models', 1, 'root', 'Fetch')
  assert.deepEqual(out, { homeProtocol: 'h2' })
  emit('models', 1)
  assert.deepEqual(out, { homeProtocol: 'h2', modelsProtocol: 'h2', sameConnection: true, modelsDecodedBytes: 0 })
  request('models2')
  emit('models', 2)
  assert.equal(out.sameConnection, false)
  request('models3')
  assert.deepEqual(out, { homeProtocol: 'h2' })
})

test('CDP counts only the current Models document body through the first terminal event', async () => {
  const { EventEmitter } = require('node:events')
  const { observeProtocol } = require('./edge.cjs')
  const session = new EventEmitter()
  session.send = async () => ({ frameTree: { frame: { id: 'root' } } })
  const out = {}
  await observeProtocol({ newCDPSession: async () => session }, {}, out)
  const doc = { type: 'Document', frameId: 'root' }
  const url = 'https://huggingface.co/models'
  const request = (requestId, href = url) => session.emit('Network.requestWillBeSent', {
    ...doc, requestId, timestamp: 7, request: { url: href },
  })
  const response = requestId => session.emit('Network.responseReceived', {
    ...doc, requestId, response: { url, protocol: 'http/1.1', connectionId: 12 },
  })
  const data = (requestId, dataLength, timestamp) => session.emit('Network.dataReceived', {
    requestId, dataLength, timestamp, encodedDataLength: 777, data: 'private',
  })
  request('first')
  data('first', 10, 7.1)
  assert.deepEqual(out, {})
  response('first')
  data('first', 8, 7.2)
  request('second')
  response('first')
  assert.deepEqual(out, {})
  response('second')
  data('first', 20, 7.3)
  session.emit('Network.loadingFailed', { requestId: 'first' })
  assert.deepEqual(out, { modelsProtocol: 'http/1.1', modelsDecodedBytes: 0 })
  data('second', 4, 7.4)
  data('second', 12, 7.55)
  data('second', 0, 7.8)
  session.emit('Network.loadingFinished', { requestId: 'second' })
  session.emit('Network.loadingFailed', { requestId: 'second' })
  data('second', 8, 7.9)
  assert.deepEqual(out, { modelsProtocol: 'http/1.1', modelsDecodedBytes: 16,
    modelsLastDataMs: 550, modelsTransfer: 'finished' })
  request('third')
  response('third')
  request('third', 'https://huggingface.co/other')
  response('third')
  data('third', 8, 8)
  session.emit('Network.loadingFinished', { requestId: 'third' })
  assert.deepEqual(out, {})
  request('fourth')
  session.emit('Network.loadingFailed', { requestId: 'fourth' })
  assert.deepEqual(out, { modelsTransfer: 'failed' })
})

test('stream diagnostics keep the original load pairs and never accept other paths', () => {
  const env = { LAB_D: '7890' }
  assert.deepEqual(planTrials('streams', [], env), planTrials('load', [], env).map(t => ({ ...t, streams: true })))
  assert.throws(() => planTrials('streams', ['A'], env))
  assert.throws(() => planTrials('streams', [], {}))
})

test('viewport trials pair the same load, reverse order and finish with unmodified visits', () => {
  const env = { LAB_D: '7890' }
  const trials = planTrials('viewport', [], env)
  assert.throws(() => planTrials('viewport', ['D'], env))
  assert.throws(() => planTrials('viewport', [], {}))
  assert.deepEqual(trials.slice(12), planTrials('load', [], env))
  assert.equal(trials.length, 18)
  for (const paired of [false, true]) {
    const group = trials.slice(0, 12).filter(t => t.paired === paired)
    assert.deepEqual(group.map(t => t.round), [1, 1, 2, 2, 3, 3])
    assert.deepEqual(group.map(t => t.deferImages), [!paired, paired, paired, !paired, !paired, paired])
    assert.ok(group.every(t => t.streams && t.path === 'D' && t.mode === 'web' && !t.parallel && !t.disableHttp2))
  }
})

test('scroll pairs include a finite hold, reversed workload order and six standard visits', () => {
  const env = { LAB_D: '7890' }
  assert.throws(() => planTrials('scroll', ['D'], env))
  assert.throws(() => planTrials('scroll', [], {}))
  const trials = planTrials('scroll', [], env)
  const reference = planTrials('viewport', [], env)
  assert.deepEqual(trials.slice(0, 12), reference.slice(0, 12).map(t => ({
    ...t, scroll: true, deferImages: !t.deferImages,
  })))
  assert.deepEqual(trials.slice(12), planTrials('load', [], env))
})

test('scroll deadline releases hidden requests and stops inspecting new ones', { timeout: 2000 }, async () => {
  const { observeImages } = require('./viewport.cjs')
  const { EventEmitter } = require('node:events')
  const page = new EventEmitter()
  let expired = false, inspected = 0, passed = 0
  page.route = async (_, handle) => { page.handle = handle }
  page.evaluate = async () => { inspected++; return false }
  const counts = await observeImages(page, true, () => expired)
  const request = () => page.handle({
    request: () => ({ url: () => 'https://huggingface.co/hidden', resourceType: () => 'image' }),
    fallback: async () => { passed++ },
  })
  const pending = request()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(counts.held, 1)
  assert.equal(passed, 0)
  expired = true
  await pending
  await request()
  assert.equal(inspected, 1)
  assert.equal(passed, 2)
  assert.deepEqual(counts, { held: 1, released: 0, releasedAtLimit: 1, unmatched: 0, errors: 0 })
})

test('scroll snapshots distinguish an empty view, an incomplete document and a return to the top', async () => {
  const { scrollHome, releaseMs } = require('./viewport.cjs')
  const positions = [], shots = []
  const context = require('node:vm').createContext({
    document: { documentElement: { scrollHeight: 4100 }, images: [], readyState: 'interactive' },
    innerHeight: 900, innerWidth: 1440, window: {}, scrollY: 0,
    performance: { now: () => 8000, getEntriesByType: () => [{}], getEntriesByName: () => [] },
    scrollTo({ top }) {
      positions.push(top)
      context.scrollY = top
      if (!top) context.document.readyState = 'complete'
    },
  })
  const page = { evaluate: async (fn, step) => {
    context.step = step
    return require('node:vm').runInContext(`(${fn})(step)`, context)
  } }
  assert.equal(releaseMs, 5600)
  await scrollHome(page, {}, () => 8000, shots)
  assert.deepEqual(positions, [800, 1600, 2400, 3200, 0])
  assert.deepEqual(shots.map(s => s.step), [1, 2, 3, 4, 0])
  assert.ok(shots.slice(0, 4).every(s => s.scrolled && !s.complete && !s.images))
  assert.ok(!shots[4].scrolled && shots[4].complete)
})

test('viewport routing defers only hidden same-origin images and stops on navigation', async () => {
  const { observeImages } = require('./viewport.cjs')
  const { EventEmitter } = require('node:events')
  const home = 'https://huggingface.co/'
  const page = new EventEmitter()
  const frame = { url: () => home + 'models' }
  page.mainFrame = () => frame
  page.route = async (_, callback) => { page.handle = callback }
  const img = top => ({ src: home + 'fixture', checkVisibility: () => true,
    getBoundingClientRect: () => ({ top, bottom: top + 10, left: 0, right: 10 }) })
  let calls = 0, passed = 0, images = [img(1000)]
  page.evaluate = async (fn, url) => {
    calls++
    return require('node:vm').runInNewContext(`(${fn})(url)`, {
      url, document: { images }, location: { href: home }, innerWidth: 1440, innerHeight: 900,
    })
  }
  const request = (url = home + 'fixture', type = 'image') => page.handle({
    request: () => ({ url: () => url, resourceType: () => type }), fallback: async () => { passed++ },
  })
  const control = await observeImages(page, false)
  await request()
  assert.equal(control.held, 0)
  const counts = await observeImages(page, true)
  await request(home + 'models', 'document')
  await request('https://example.org/other')
  assert.equal(calls, 1)
  const scrolling = request()
  await new Promise(resolve => setImmediate(resolve))
  assert.equal(counts.held, 1)
  assert.equal(passed, 3)
  images.push(img(10))
  await scrolling
  assert.equal(counts.released, 1)
  await request(home + 'unmatched')
  assert.equal(counts.unmatched, 1)
  page.evaluate = async () => { throw Error('inspection failed') }
  await request()
  assert.equal(counts.errors, 1)
  page.emit('framenavigated', frame)
  await request()
  assert.equal(counts.errors, 1)
  assert.equal(passed, 7)
  assert.doesNotMatch(JSON.stringify(counts), /fixture|https/)
})

test('HTTP/2 diagnostics require a unique stream and never return raw trace fields', async () => {
  const { startTrace } = require('./streams.cjs')
  const { EventEmitter } = require('node:events')
  const event = (name, time, id, params = {}, created = 1) => ({
    cat: 'netlog', name, ts: time * 1000, pid: 7, id2: { local: id },
    args: { params: { source_start_time: created, headers: ['private'], ...params } },
  })
  const bind = event('HTTP_STREAM_REQUEST_BOUND_TO_JOB', 4, 'req', { source_dependency: { id: 8 } })
  const sent = event('HTTP2_SESSION_SEND_HEADERS', 6, 'session', { source_dependency: { id: 8 }, stream_id: 3 })
  const reply = event('HTTP2_SESSION_RECV_HEADERS', 325, 'session', { stream_id: 3 })
  const rows = [
    event('URL_REQUEST_START_JOB', 0, 'req', { url: 'https://huggingface.co/models' }),
    event('HTTP_STREAM_REQUEST_BOUND_TO_JOB', 2, 'req', { source_dependency: { id: 6 } }, 9),
    bind, event('HTTP_TRANSACTION_HTTP2_SEND_REQUEST_HEADERS', 5, 'req'), sent,
    event('HTTP2_SESSION_RECV_HEADERS', 8, 'session', { stream_id: 3 }, 9),
    event('HTTP2_SESSION_RECV_DATA', 10, 'session', { stream_id: 5 }),
  ]
  async function run(value, lost = false) {
    const session = new EventEmitter()
    session.detach = async () => { session.closed = true }
    session.send = async method => {
      if (method !== 'Tracing.end') return
      session.emit('Tracing.dataCollected', { value })
      session.emit('Tracing.tracingComplete', { dataLossOccurred: lost })
    }
    const stop = await startTrace({ newBrowserCDPSession: async () => session })
    const result = await stop()
    assert.ok(session.closed)
    assert.doesNotMatch(JSON.stringify(result), /private|https|"req"|"session"/)
    return result
  }
  const pending = await run(rows)
  assert.equal(pending.state, 'matched')
  assert.equal(pending.sendMs, 6)
  assert.equal(pending.replyMs, undefined)
  assert.equal(pending.otherFramesWhileWaiting, 1)
  assert.equal(pending.socketBytes, undefined)
  assert.equal((await run([...rows, reply])).replyMs, 325)
  const data = (time, fin) => event('HTTP2_SESSION_RECV_DATA', time, 'session', { stream_id: 3, fin })
  const body = await run([...rows, data(325, true), reply, data(326, false),
    { ...data(327, true), pid: 12 }, event('HTTP2_SESSION_RECV_DATA', 328, 'session', { stream_id: 7, fin: true }),
    event('HTTP2_SESSION_RECV_DATA', 329, 'session', { stream_id: 3, fin: true }, 2),
    data(355, true), data(370, false)])
  assert.deepEqual([body.firstDataMs, body.lastDataMs, body.endMs], [326, 355, 355])
  const partial = await run([...rows, reply, data(326, false), data(331, undefined)])
  assert.deepEqual([partial.firstDataMs, partial.lastDataMs, partial.endMs], [326, 331, undefined])
  const noBody = await run([...rows, event('HTTP2_SESSION_RECV_HEADERS', 325, 'session', { stream_id: 3, fin: true })])
  assert.equal(noBody.endMs, 325)
  assert.equal(noBody.firstDataMs, undefined)
  for (const terminal of ['HTTP2_SESSION_SEND_RST_STREAM', 'HTTP2_SESSION_RECV_RST_STREAM', 'HTTP2_SESSION_CLOSE']) {
    const stopped = await run([...rows, reply, data(326, false),
      event(terminal, 330, 'session', { stream_id: 3 }), data(340, true)])
    assert.equal(stopped.lastDataMs, 326)
    assert.equal(stopped.endMs, undefined)
  }
  assert.equal((await run([...rows, data(330, true)])).endMs, undefined)
  assert.equal((await run([...rows, reply, data(330, true)], true)).endMs, undefined)

  const dependency = id => ({ source_dependency: { id } })
  const alive = event('SOCKET_ALIVE', 0, 'sock', dependency(40))
  const pool = event('SOCKET_POOL_BOUND_TO_SOCKET', 3, 'pool', dependency(42))
  const job = event('SOCKET_POOL_BOUND_TO_CONNECT_JOB', 2, 'pool', dependency(40))
  const init = event('HTTP2_SESSION_INITIALIZED', 4, 'session', dependency(42))
  const bytes = (time, count, created) => event('SOCKET_BYTES_RECEIVED', time, 'sock', { byte_count: count }, created)
  const io = [...rows, reply, alive, job, pool, init, bytes(1, 500), bytes(7, 110), bytes(8, 130),
    bytes(10, 600, 2), { ...bytes(9, 800), pid: 10 }, bytes(325, 700), bytes(360, 900),
    event('SOCKET_BYTES_SENT', 6, 'sock', { byte_count: 80, bytes: 'private' })]
  assert.deepEqual((await run(io)).socketBytes, { sent: 80, received: 240, receivedBefore: 500 })
  const resetAtSend = event('HTTP2_SESSION_SEND_RST_STREAM', 6, 'session', { stream_id: 3 })
  assert.deepEqual((await run([...io, resetAtSend])).socketBytes, { sent: 0, received: 0, receivedBefore: 500 })
  assert.deepEqual((await run(io.filter(row => row !== reply))).socketBytes, { sent: 80, received: 1840, receivedBefore: 500 })
  const tls = (time, count) => event('SSL_SOCKET_BYTES_RECEIVED', time, 'sock', { byte_count: count, bytes: 'private' })
  const window = (time, size) => event('HTTP2_SESSION_UPDATE_RECV_WINDOW', time, 'session', { window_size: size })
  const header = stream_id => event('HTTP2_SESSION_RECV_HEADERS', 3, 'session', { stream_id, fin: false })
  const flow = await run([...io, tls(4, 420), tls(6, 93), tls(325, 555), window(2, 600), window(5, 500),
    window(6, 300), window(325, 0), header(1), header(5), header(7),
    event('HTTP2_SESSION_RECV_DATA', 4, 'session', { stream_id: 5, fin: true }),
    event('HTTP2_SESSION_RECV_RST_STREAM', 5, 'session', { stream_id: 7 })])
  assert.equal(flow.receiveWindowBefore, 500)
  assert.equal(flow.minReceiveWindow, 300)
  assert.equal(flow.priorOpenResponses, 1)
  assert.deepEqual(flow.socketBytes, { sent: 80, received: 240, receivedBefore: 500, tlsReceivedBefore: 420, tlsReceived: 93 })
  assert.equal((await run([...io, tls(4, 420)])).socketBytes.tlsReceived, 0)
  assert.equal((await run([...io, tls(7, 93)])).socketBytes.tlsReceived, undefined)
  assert.equal((await run([...io, window(2, 0)])).receiveWindowBefore, 0)
  const otherSession = await run([...io, { ...window(5, 0), pid: 8 }, { ...header(3), pid: 8 },
    event('SSL_SOCKET_BYTES_RECEIVED', 4, 'sock', { byte_count: 20 }, 2)])
  assert.equal(otherSession.receiveWindowBefore, undefined)
  assert.equal(otherSession.minReceiveWindow, undefined)
  assert.equal(otherSession.priorOpenResponses, 0)
  assert.equal(otherSession.socketBytes.tlsReceivedBefore, undefined)
  assert.equal((await run([...io, window(2, 15), window(7, 0), resetAtSend])).minReceiveWindow, 15)
  assert.equal((await run([...io, event('HTTP2_SESSION_RECV_HEADERS', 4, 'session', { stream_id: 5 })])).priorOpenResponses, undefined)
  assert.equal((await run(io, true)).socketBytes, undefined)
  assert.equal((await run(io.map(row => row === job ? { ...row, pid: 10 } : row))).socketBytes, undefined)
  const earlier = (ms, stream_id, size) => event('HTTP2_SESSION_RECV_DATA', ms, 'session', { stream_id, size })
  const backlog = [
    ...rows, reply,
    event('HTTP2_SESSION_SEND_HEADERS', 1, 'session', { stream_id: 1 }),
    event('HTTP2_SESSION_SEND_HEADERS', 2, 'session', { stream_id: 7 }),
    event('HTTP2_SESSION_SEND_HEADERS', 9, 'session', { stream_id: 9 }),
    event('HTTP2_SESSION_SEND_RST_STREAM', 5, 'session', { stream_id: 7 }),
    earlier(4, 1, 90), earlier(6, 1, 45), earlier(7, 7, 123), earlier(7, 3, 500),
    earlier(8, 1, 0), earlier(11, 9, 400), earlier(12, 11, 500), earlier(325, 1, 800),
    { ...earlier(10, 1, 900), pid: 9 }, { ...earlier(11, 1, 50), id2: { local: 'other' } },
  ]
  assert.deepEqual((await run(backlog)).earlierData, { streams: 2, frames: 3, bytes: 168, afterReset: 1 })
  for (const size of [undefined, -1, 1.5]) {
    assert.equal((await run([...backlog, earlier(50, 7, size)])).earlierData.bytes, undefined)
  }
  assert.deepEqual((await run([...backlog, event('HTTP2_SESSION_RECV_RST_STREAM', 7, 'session',
    { stream_id: 3 })])).earlierData, { streams: 1, frames: 1, bytes: 45, afterReset: 0 })
  assert.equal((await run(backlog, true)).earlierData, undefined)
  const close = event('HTTP2_SESSION_CLOSE', 8, 'session', { net_error: -352 })
  assert.deepEqual((await run([...io, close])).socketBytes, { sent: 80, received: 110, receivedBefore: 500 })
  for (const link of [alive, job, pool, init]) {
    assert.equal((await run([...io, link])).socketBytes, undefined)
    assert.equal((await run(io.filter(row => row !== link))).socketBytes, undefined)
  }
  assert.equal((await run(io.filter(row => row.ts !== 1000))).socketBytes, undefined)
  assert.equal((await run(io.map(row => row === pool ? { ...row, ts: 5000 } : row))).socketBytes, undefined)
  const ping = (ms, ack) => event('HTTP2_SESSION_PING', ms, 'session', { is_ack: ack })
  const prior = (name, stream) => event(`HTTP2_SESSION_${name}`, 2, 'session', { stream_id: stream })
  const active = await run([...rows, prior('SEND_HEADERS', 1), prior('SEND_HEADERS', 5),
    prior('RECV_HEADERS', 5), prior('SEND_HEADERS', 7), prior('SEND_RST_STREAM', 7),
    ping(7, false), ping(8, true), reply])
  assert.equal(active.firstStream, false)
  assert.equal(active.priorWithoutHeaders, 1)
  assert.equal(active.pingMs, 7)
  assert.equal(active.pingAckMs, 8)
  const reset = await run([...rows, event('HTTP2_SESSION_RECV_RST_STREAM', 9, 'session', { stream_id: 3 }),
    ping(7, false), ping(11, true)])
  assert.equal(reset.resetMs, 9)
  assert.equal(reset.otherFramesWhileWaiting, 0)
  assert.equal(reset.pingAckMs, undefined)
  assert.equal((await run([...rows, sent])).state, 'unmatched')
  assert.equal((await run([...rows, bind])).state, 'unmatched')
  assert.equal((await run(rows, true)).state, 'incomplete')
})

test('throttling changes only the Models rule and finishes with six uninstrumented visits', () => {
  const env = { LAB_D: '7890' }
  const trials = planTrials('throttle', [], env)
  assert.throws(() => planTrials('throttle', ['D'], env))
  assert.throws(() => planTrials('throttle', [], {}))
  assert.deepEqual(trials.slice(12), planTrials('load', [], env))
  const pairs = trials.slice(0, 12)
  assert.ok(pairs.every(t => t.streams && t.mode === 'web' && t.path === 'D' && !t.parallel &&
    t.deferImages === undefined && t.disableHttp2 === undefined))
  for (const paired of [true, false]) {
    const rows = pairs.filter(t => t.paired === paired)
    assert.deepEqual(rows.map(t => t.round), [1, 1, 2, 2, 3, 3])
    assert.deepEqual(rows.map(t => t.throttle), ['exempt', 'shared', 'shared', 'exempt', 'exempt', 'shared'])
  }
})

test('CDP throttling requires matching evidence on both main documents in either event order', async () => {
  const { EventEmitter } = require('node:events')
  const { observeProtocol } = require('./edge.cjs')
  const home = 'https://huggingface.co/'
  const site = { urlPattern: home + '*', latency: 0, downloadThroughput: 192 * 1024, uploadThroughput: -1 }
  const target = { ...site, urlPattern: home + 'models', downloadThroughput: -1 }
  async function setup(policy, ruleIds) {
    const session = new EventEmitter()
    session.send = async (method, params) => {
      if (method === 'Page.getFrameTree') return { frameTree: { frame: { id: 'root' } } }
      if (method === 'Network.enable') return
      assert.equal(method, 'Network.emulateNetworkConditionsByRule')
      assert.deepEqual(params, { offline: false, matchedNetworkConditions: policy === 'shared' ? [site] : [target, site] })
      return { ruleIds }
    }
    const out = {}
    const verify = await observeProtocol({ newCDPSession: async () => session }, {}, out, policy)
    const request = (requestId, url, frameId = 'root', type = 'Document') => session.emit('Network.requestWillBeSent',
      { requestId, type, frameId, request: { url } })
    const extra = (requestId, appliedNetworkConditionsId) => session.emit('Network.requestWillBeSentExtraInfo',
      { requestId, appliedNetworkConditionsId, headers: { private: 'secret' } })
    return { out, verify, request, extra }
  }
  await assert.rejects(setup('unknown', []), /Unknown throttle/)
  await assert.rejects(setup('exempt', ['one']), /ambiguous network rules/)
  await assert.rejects(setup('exempt', ['one', 'one']), /ambiguous network rules/)
  for (const policy of ['exempt', 'shared']) {
    const ids = policy === 'exempt' ? ['free', 'limited'] : ['limited']
    const { out, verify, request, extra } = await setup(policy, ids)
    extra('first', 'limited')
    request('first', home)
    request('frame', target.urlPattern, 'child')
    request('fetch', target.urlPattern, 'root', 'Fetch')
    request('second', target.urlPattern)
    assert.equal(verify(), false)
    extra('second', ids[0])
    assert.equal(verify(), true)
    assert.deepEqual(out, {})
    extra('second', ids[0])
    assert.equal(verify(), false)
  }
  for (const fault of ['home', 'target', 'url', 'replacement', 'reused']) {
    const { verify, request, extra } = await setup('exempt', ['free', 'limited'])
    request('first', home)
    extra('first', fault === 'home' ? 'free' : 'limited')
    request(fault === 'reused' ? 'first' : 'second', target.urlPattern + (fault === 'url' ? '?q' : ''))
    extra('second', fault === 'target' ? 'limited' : 'free')
    if (fault === 'replacement') request('third', target.urlPattern)
    assert.equal(verify(), false, fault)
  }
})

test('direct visits are a separate comparison to clicks, with the same protocol and load', () => {
  const env = { LAB_D: '7890' }
  assert.throws(() => planTrials('direct', ['D'], env))
  assert.throws(() => planTrials('direct', [], {}))
  const trials = planTrials('direct', [], env)
  assert.equal(trials.length, 12)
  for (const paired of [true, false]) {
    const rows = trials.filter(t => t.paired === paired)
    assert.deepEqual(rows.map(t => t.direct), [true, false, false, true, true, false])
    assert.deepEqual(rows.map(t => t.round), [1, 1, 2, 2, 3, 3])
    assert.ok(rows.every(t => t.path === 'D' && !t.parallel && t.streams && !t.disableHttp2))
  }
  assert.equal(trials.at(-1).paired, false)
})

test('direct visits require one exact 200 document, a commit and a visible heading', async () => {
  const { EventEmitter } = require('node:events')
  const { navigate } = require('./edge.cjs')
  for (const fault of ['http', 'address', 'replacement', 'response', 'heading', null]) {
    const page = new EventEmitter()
    const url = 'https://huggingface.co/models'
    const frame = { url: () => url }
    page.mainFrame = () => frame
    page.url = frame.url
    page.waitForURL = async () => {}
    const timeout = () => { throw Object.assign(Error(), { name: 'TimeoutError' }) }
    page.getByRole = () => ({ first: () => ({ waitFor: async () => { if (fault === 'heading') timeout() } }) })
    const visits = []
    page.goto = async (target, options) => {
      visits.push([target, options])
      const req = { frame: () => frame, isNavigationRequest: () => true, redirectedFrom: () => null,
        url: () => fault === 'address' ? url + '?other' : url }
      page.emit('request', req)
      if (fault === 'response') timeout()
      page.emit('response', { request: () => req, status: () => fault === 'http' ? 500 : 200 })
      if (fault === 'replacement') page.emit('request', { ...req })
      page.emit('framenavigated', frame)
    }
    const out = {}
    await navigate(page, null, out)
    assert.deepEqual(visits, [[url, { waitUntil: 'commit', timeout: 10000 }]])
    assert.equal(out.stage ?? null, fault)
    assert.equal(out.clickReturned, undefined)
    assert.equal(out.navigation !== undefined, !fault)
    assert.equal(page.eventNames().length, 0)
  }
})

test('cold visits measure only the selected path, including bytes received before a failure', async t => {
  const { EventEmitter } = require('node:events')
  const { browse } = require('./edge.cjs')
  const home = 'https://huggingface.co/', models = home + 'models'
  let clock = 0
  t.mock.method(performance, 'now', () => clock)
  for (const { direct, fail, path, total, received, click } of [
    { direct: true, path: [models], total: 120, received: 12 },
    { direct: false, path: [home, models], total: 220, received: 22, click: 100 },
    { direct: false, fail: true, path: [home], received: 10 },
  ]) {
    const visits = []
    let bytes = 100, current = 'about:blank', closed = false
    const page = new EventEmitter()
    const frame = { url: () => current }
    page.mainFrame = () => frame
    page.url = frame.url
    page.addInitScript = async () => { bytes += 5; clock += 50 }
    function document(url) {
      visits.push(url)
      current = url
      clock += 100
      bytes += 10
      const req = { frame: () => frame, url: () => url, isNavigationRequest: () => true,
        redirectedFrom: () => null, resourceType: () => 'document' }
      const response = { request: () => req, status: () => fail ? 503 : 200, ok: () => !fail }
      page.emit('request', req)
      page.emit('response', response)
      page.emit('framenavigated', frame)
      return response
    }
    page.goto = document
    page.locator = () => ({ first: () => ({ waitFor() {}, click: () => document(models) }) })
    page.waitForURL = () => {}
    page.getByRole = () => ({ first: () => ({ waitFor() { clock += 20; bytes += 2 } }) })
    const browser = { newContext: () => ({ newPage: () => page, close() { closed = true; bytes += 10 } }) }
    const result = await browse(browser, '8123', { direct }, () => bytes)
    assert.equal(closed, true)
    assert.deepEqual(visits, path)
    assert.equal(result.stage, fail ? 'home' : undefined)
    assert.equal(result.totalMs, total)
    assert.equal(result.downloadBytes, received)
    assert.equal(result.clickAtMs, click)
  }
})

test('protocol pairs keep the entry and workload fixed, ending on defaults', () => {
  const trials = planTrials('protocol', [], { LAB_D: '7890' })
  assert.throws(() => planTrials('protocol', ['D'], { LAB_D: '7890' }))
  assert.throws(() => planTrials('protocol', [], {}))
  assert.equal(trials.length, 12)
  for (const paired of [true, false]) {
    const rows = trials.filter(t => t.paired === paired)
    assert.deepEqual(rows.map(t => t.round), [1, 1, 2, 2, 3, 3])
    assert.deepEqual(rows.map(t => t.disableHttp2), [true, false, false, true, true, false])
    assert.ok(rows.every(t => t.path === 'D' && t.mode === 'web' && !t.parallel))
  }
  assert.equal(trials.at(-1).paired, false)
})

test('quality changes only the representation, without a competing download', () => {
  const trials = videoTrials('quality')
  assert.deepEqual(trials.map(t => t.height), [720, 1080, 1080, 720, 720, 1080])
  assert.deepEqual(trials.map(t => ({ ...t, height: 1080 })), videoTrials('load').map(t => ({ ...t, paired: false })))
})

test('viewport counts distinguish loaded, pending, broken and absent images', () => {
  const { snapshot } = require('./web.cjs')
  const images = []
  const measure = () => require('node:vm').runInNewContext(`(${snapshot})()`, {
    document: { images }, innerWidth: 1440, innerHeight: 900, window: { metrics: {} },
    performance: { now: () => 8000, getEntriesByType: () => [{}], getEntriesByName: () => [] },
  })
  assert.equal(measure().images, 0)
  const image = (currentSrc, complete, naturalWidth, top = 0) => ({
    currentSrc, complete, naturalWidth, getAttribute: () => 'image.jpg',
    getBoundingClientRect: () => ({ width: 10, height: 10, left: 0, right: 10, top, bottom: top + 10 }),
  })
  images.push(image('ok', true, 10), image('broken', true, 0), image('waiting', false, 0),
    image('', false, 0), image('below', true, 10, 900))
  const result = measure()
  assert.deepEqual([result.images, result.loaded, result.pending, result.broken], [4, 1, 2, 1])
})

test('background load accounts for interruption, reports failure and stops on errors', async t => {
  const { EventEmitter } = require('node:events')
  const { withDownload } = require('./load.cjs')
  const before = process.env.LAB_D
  t.after(() => {
    if (before === undefined) delete process.env.LAB_D
    else process.env.LAB_D = before
  })
  let child
  t.mock.method(require('node:child_process'), 'spawn', () => {
    child = new EventEmitter()
    child.stdout = new EventEmitter()
    child.kill = () => { child.killed = true; child.emit('close', null) }
    return child
  })
  delete process.env.LAB_D
  await assert.rejects(withDownload(() => assert.fail('started without proxy')), /proxy port/)
  process.env.LAB_D = '7890'
  const { load } = await withDownload(() => child.stdout.emit('data', Buffer.from('part')))
  assert.equal(load.bytes, 4)
  assert.equal(load.completed, 0)
  assert.equal(child.killed, true)
  const warmed = withDownload(async bytes => {
    assert.equal(bytes(), 5)
    child.stdout.emit('data', Buffer.from('during'))
    return { received: bytes() }
  }, { waitForData: true })
  child.stdout.emit('data', Buffer.from('first'))
  const sample = await warmed
  assert.equal(sample.load.bytes, 11)
  assert.equal(sample.received, 11)
  assert.equal(sample.load.ready, true)
  const failed = withDownload(bytes => ({ received: bytes() }), { waitForData: true })
  child.emit('close', 1)
  const earlyExit = await failed
  assert.equal(earlyExit.load.ready, false)
  assert.equal(earlyExit.load.failed, true)
  assert.equal(earlyExit.received, 0)
  const truncated = await withDownload(() => child.emit('close', 0))
  assert.equal(truncated.load.failed, true)
  await assert.rejects(withDownload(() => { throw Error('page') }), /page/)
  assert.equal(child.killed, true)
})

test('use the final response and only a strong tag or valid UTC date for If-Range', () => {
  const date = 'Wed, 21 Oct 2015 07:28:00 GMT'
  const headers = `HTTP/1.1 200 Connection established\r\nETag: "proxy"\r\n\r\nHTTP/2 206\r\n` +
    `Content-Range: bytes 4-9/11133606\r\nLast-Modified: ${date}\r\n`
  assert.deepEqual(responseInfo(headers + 'ETag: "file"\r\n\r\n'), {
    status: '206', range: 'bytes 4-9/11133606', validator: '"file"',
  })
  assert.equal(responseInfo(headers + 'ETag: W/"weak"').validator, date)
  assert.equal(responseInfo('HTTP/1.1 200 OK\nETag: W/"weak"\nLast-Modified: invalid').validator, undefined)
  assert.equal(responseInfo('HTTP/2 200\nETag: "file" invalid').validator, undefined)
})

const ports = { LAB_D: '7890', LAB_A: '18001', LAB_B: '18002' }

test('validate every entry and scenario before starting the first trial', () => {
  for (const [scenario, paths, env] of [
    ['solo', [], ports], ['unknown', ['D'], ports], ['solo', ['D', 'X'], ports],
    ['web', ['A'], ports], ['routes', ['D', 'A', 'A'], ports], ['routes', ['A', 'B'], ports],
    ['paired', ['D', 'B'], { LAB_D: '7890' }], ['compare', ['A'], { LAB_D: '1', LAB_A: '1' }],
  ]) assert.throws(() => planTrials(scenario, paths, env))
  assert.deepEqual(planTrials('web', ['D', 'D'], { LAB_D: '7890' }), [
    { mode: 'web', path: 'D', parallel: false }, { mode: 'web', path: 'D', parallel: false },
  ])
})

test('large downloads alternate sources for the same archive and restore solo browsing', () => {
  const { fixture } = require('./checks.cjs')
  assert.throws(() => fixture('https://example.org'))
  assert.throws(() => planTrials('large', ['A'], ports))
  assert.throws(() => planTrials('large', [], {}))
  const trials = planTrials('large', [], ports)
  assert.equal(trials.length, 12)
  assert.ok(trials.every(t => t.path === 'D' && !t.parallel))
  const google = fixture('google')
  const aliyun = fixture('aliyun')
  assert.notEqual(google.url, aliyun.url)
  assert.deepEqual({ ...aliyun, url: google.url }, google)
  validateRange('206', 'bytes 76262296-76262298/76262299', 76262296, 76262298, 3, google.size)
  assert.throws(() => validateRange('206', 'bytes 4-9/11133606', 4, 9, 6, google.size))
  for (const source of ['google', 'aliyun']) {
    const rows = trials.filter(t => t.source === source)
    assert.deepEqual(rows.map(t => t.round), [1, 1, 2, 2, 3, 3])
    assert.deepEqual(rows.map(t => t.mode), ['paired', 'solo', 'solo', 'paired', 'paired', 'solo'])
  }
})

test('each route runs once per round and workload, rotating positions', () => {
  const trials = planTrials('routes', ['A', 'B', 'D'], ports)
  assert.equal(trials.length, 18)
  assert.ok(trials.every(t => !t.parallel))
  for (const mode of ['solo', 'paired']) {
    const orders = [1, 2, 3].map(round => trials.filter(t => t.mode === mode && t.round === round).map(t => t.path))
    for (const row of orders) assert.deepEqual([...row].sort(), ['A', 'B', 'D'])
    for (let i = 0; i < 3; i++) assert.equal(new Set(orders.map(row => row[i])).size, 3)
  }
})

test('compare keeps the path fixed across adjacent pairs and reverses feature order', () => {
  const trials = planTrials('compare', ['D'], ports)
  assert.equal(trials.length, 12)
  assert.ok(trials.every(t => t.path === 'D'))
  for (const mode of ['paired', 'solo']) {
    const first = new Set()
    for (const round of [1, 2, 3]) {
      const pair = trials.filter(t => t.mode === mode && t.round === round)
      assert.equal(pair.length, 2)
      assert.equal(trials.indexOf(pair[1]), trials.indexOf(pair[0]) + 1)
      assert.equal(pair[1].parallel, !pair[0].parallel)
      first.add(pair[0].parallel)
    }
    assert.equal(first.size, 2)
  }
})

test('resume ranges cover only the missing bytes, in order, with up to four requests', () => {
  const { resumeRanges } = require('./checks.cjs')
  for (const [offset, size] of [[0, 10], [10, 10], [11, 10], [1.5, 10], [1, Infinity]]) {
    assert.throws(() => resumeRanges(offset, size, true))
  }
  for (const size of [2, 3, 5, 15, 76262299]) {
    const offset = size > 100 ? 4194304 : 1
    assert.deepEqual(resumeRanges(offset, size, false), [{ start: offset, end: size - 1 }])
    const parts = resumeRanges(offset, size, true)
    assert.equal(parts.length, Math.min(4, size - offset))
    let cursor = offset
    for (const { start, end } of parts) {
      assert.equal(start, cursor)
      assert.ok(end >= start && end < size)
      cursor = end + 1
    }
    assert.equal(cursor, size)
  }
})

test('split resume pins If-Range, assembles out of order and cleans up after failures', async t => {
  const { existsSync, writeFileSync } = require('node:fs')
  const { dirname } = require('node:path')
  const body = Buffer.from('abcdefghijklmno')
  const digest = require('node:crypto').createHash('sha256').update(body).digest('hex')
  const before = process.env.LAB_D
  process.env.LAB_D = '7890'
  t.after(() => {
    if (before === undefined) delete process.env.LAB_D
    else process.env.LAB_D = before
    delete require.cache[require.resolve('./resume.cjs')]
  })
  t.mock.method(require('./checks.cjs'), 'fixture', () => ({ size: body.length, digest, url: 'https://fixture.invalid/' }))
  let root, fault, finished
  const pending = new Map()
  async function fakeCurl(cmd, args) {
    const arg = name => args[args.indexOf(name) + 1]
    const file = arg('--output')
    const headers = arg('--dump-header')
    if (!args.includes('--range')) {
      root = dirname(headers)
      writeFileSync(file, body.subarray(0, 3))
      writeFileSync(headers, 'HTTP/2 200\r\nETag: "v1"\r\n\r\n')
      throw Object.assign(Error('interrupted'), { code: 28 })
    }
    assert.equal(arg('--header'), 'If-Range: "v1"')
    const [start, end] = arg('--range').split('-').map(Number)
    const wrong = fault && start === 6
    writeFileSync(headers, `HTTP/2 206\r\nContent-Range: bytes ${wrong ? '0-2' : arg('--range')}/15\r\n\r\n`)
    writeFileSync(file, body.subarray(start, end + 1))
    await new Promise(resolve => {
      pending.set(start, resolve)
      if (pending.size === 4) queueMicrotask(() => {
        for (const offset of [12, 9, 6, 3]) pending.get(offset)()
        pending.clear()
      })
    })
    finished.push(start)
  }
  const { run } = require('./resume.cjs')
  await assert.rejects(run(['interrupt', 'python', 'unknown'], fakeCurl), /Expected single or split/)
  for (fault of [false, true]) {
    finished = []
    const job = run(['interrupt', 'python', 'split'], fakeCurl)
    if (fault) await assert.rejects(job, /Unexpected partial response/)
    else assert.equal((await job).parts, 4)
    assert.equal(finished.length, 4)
    assert.equal(finished.at(-1), 3)
    assert.equal(existsSync(root), false)
  }
})

test('reject ignored ranges, wrong offsets, changed totals and truncated bodies', () => {
  validateRange('206', 'bytes 4-9/11133606', 4, 9, 6)
  for (const [status, range, length] of [
    ['200', undefined, 11133606], ['206', 'bytes 0-5/11133606', 6],
    ['206', 'bytes 4-9/11133607', 6], ['206', 'bytes 4-9/11133606', 5],
  ]) assert.throws(() => validateRange(status, range, 4, 9, length))
})

test('only explicit loopback ports, no fallback to direct', () => {
  for (const port of ['1','7890','65535']) {
    assert.deepEqual(localProxy(port), { server: `http://127.0.0.1:${port}` })
  }
  for (const port of [null, undefined, 0, '0', '65536', '7890 ', '01', '7890@host', 'http://example.com']) {
    assert.throws(() => localProxy(port))
  }
})

test('only exact size and hash count as completed', async t => {
  const root = await mkdtemp(join(tmpdir(), 'fixture-'))
  t.after(() => rm(root, { recursive: true, force: true }))
  const path = join(root, 'sample')
  const expected = { size: 3, digest: 'ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad' }
  for (const text of ['abc', 'abd', 'ab', 'abcd', '']) {
    await writeFile(path, text)
    assert.equal(await verifyFile(path, expected), text === 'abc')
  }
  await assert.rejects(verifyFile(join(root, 'missing'), expected))
})

test('completion denominator includes every failure and timeout, median only uses successes', () => {
  const rows = [{ status: 'timeout', seconds: 30 }, { status: 'failed' }, { status: 'invalid' }]
  assert.deepEqual(summarize(rows), { total: 3, timeout: 1, failed: 1, invalid: 1, ok: 0, medianSuccessSeconds: null })
  rows.push({ status: 'ok', seconds: 10 }, { status: 'ok', seconds: 3 })
  assert.deepEqual(summarize(rows), { total: 5, timeout: 1, failed: 1, invalid: 1, ok: 2, medianSuccessSeconds: 6.5 })
  rows.push({ status: 'ok', seconds: 30 })
  assert.equal(summarize(rows).medianSuccessSeconds, 10)
})

test('reject incomplete and inconsistent measurements', () => {
  assert.throws(() => summarize([]))
  for (const seconds of [-1, 30.01, Infinity, null, undefined]) {
    assert.throws(() => summarize([{ status: 'ok', seconds }]))
  }
  assert.throws(() => summarize([{ status: 'unknown' }]))
})
