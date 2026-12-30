// Only for a fresh Edge process running the public Models test. Never write a trace.
const { once } = require('node:events')

const home = 'https://huggingface.co/'
const models = home + 'models'
const events = new Set([
  'URL_REQUEST_START_JOB', 'HTTP_STREAM_REQUEST_BOUND_TO_JOB',
  'HTTP_TRANSACTION_HTTP2_SEND_REQUEST_HEADERS', 'HTTP2_SESSION_SEND_HEADERS',
  'HTTP2_SESSION_RECV_HEADERS', 'HTTP2_SESSION_RECV_DATA', 'HTTP2_SESSION_RECV_RST_STREAM',
  'HTTP2_SESSION_SEND_RST_STREAM', 'HTTP2_SESSION_CLOSE', 'HTTP2_SESSION_RECV_GOAWAY',
  'HTTP2_SESSION_PING', 'HTTP2_SESSION_INITIALIZED', 'SOCKET_POOL_BOUND_TO_SOCKET',
  'SOCKET_POOL_BOUND_TO_CONNECT_JOB', 'SOCKET_ALIVE', 'SOCKET_BYTES_SENT', 'SOCKET_BYTES_RECEIVED',
  'SSL_SOCKET_BYTES_RECEIVED', 'HTTP2_SESSION_UPDATE_RECV_WINDOW',
])

// Discard headers, URLs, socket addresses and unrelated events at ingestion.
function select(event) {
  if (event.cat !== 'netlog' || !events.has(event.name)) return
  const p = event.args?.params
  if (!p) return
  const name = event.name
  let document
  if (name === 'URL_REQUEST_START_JOB') {
    if (p.url !== home && p.url !== models) return
    document = p.url === home ? 'home' : 'models'
  }
  return {
    name, document, time: event.ts, process: event.pid, id: event.id2?.local,
    created: p.source_start_time, job: p.source_dependency?.id, stream: p.stream_id,
    bytes: Number.isSafeInteger(p.byte_count) && p.byte_count > 0 ? p.byte_count : undefined,
    dataSize: name === 'HTTP2_SESSION_RECV_DATA' && Number.isSafeInteger(p.size) && p.size >= 0 ? p.size : undefined,
    windowSize: name === 'HTTP2_SESSION_UPDATE_RECV_WINDOW' && Number.isSafeInteger(p.window_size) ? p.window_size : undefined,
    fin: typeof p.fin === 'boolean' ? p.fin : undefined,
    error: Number.isInteger(p.net_error) ? p.net_error : undefined,
    ack: typeof p.is_ack === 'boolean' ? p.is_ack : undefined,
  }
}

// Local IDs can be reused. Bind the URL request to a stream job and then to
// exactly one HEADERS event. Never select the nearest event by timestamp.
function sameSource(a, b) {
  return a.process === b.process && a.id === b.id && a.created === b.created
}

function match(rows, document) {
  const starts = rows.filter(e => e.document === document)
  const start = starts[0]
  if (starts.length !== 1 || !start.id || start.created == null || start.process == null) return
  const own = rows.filter(e => sameSource(e, start) && e.time >= start.time)
  const jobs = own.filter(e => e.name === 'HTTP_STREAM_REQUEST_BOUND_TO_JOB')
  const writes = own.filter(e => e.name === 'HTTP_TRANSACTION_HTTP2_SEND_REQUEST_HEADERS')
  if (jobs.length !== 1 || jobs[0].job == null || writes.length !== 1) return
  const sends = rows.filter(e => e.name === 'HTTP2_SESSION_SEND_HEADERS' &&
    e.process === start.process && e.job === jobs[0].job && e.time >= jobs[0].time)
  const sent = sends[0]
  if (sends.length !== 1 || !sent.id || sent.created == null || !Number.isInteger(sent.stream)) return
  return { start, sent }
}

// NetLog dependency IDs and trace-local IDs are different namespaces. Follow the
// socket pool's two bindings through the connect job. Never compare across traces.
function socketActivity(rows, session, sent, until) {
  const only = events => events.length === 1 ? events[0] : undefined
  const init = only(session.filter(e => e.name === 'HTTP2_SESSION_INITIALIZED'))
  if (!Number.isSafeInteger(init?.job) || init.time > sent.time) return
  const local = rows.filter(e => e.process === sent.process)
  const pool = only(local.filter(e => e.name === 'SOCKET_POOL_BOUND_TO_SOCKET' && e.job === init.job))
  if (!pool?.id || pool.created == null || pool.time > init.time) return
  const job = only(local.filter(e => e.name === 'SOCKET_POOL_BOUND_TO_CONNECT_JOB' && sameSource(e, pool)))
  if (!Number.isSafeInteger(job?.job) || job.time > pool.time) return
  const socket = only(local.filter(e => e.name === 'SOCKET_ALIVE' && e.job === job.job))
  if (!socket?.id || socket.created == null || socket.time > job.time) return
  const io = local.filter(e => sameSource(e, socket) && e.bytes && e.time >= socket.time && e.time < until)
  if (!io.some(e => e.time <= init.time && (e.name === 'SOCKET_BYTES_SENT' || e.name === 'SOCKET_BYTES_RECEIVED'))) return
  const before = io.filter(e => e.time < sent.time)
  const waiting = io.filter(e => e.time >= sent.time)
  const total = (events, name) => events.reduce((n, e) => n + (e.name === name ? e.bytes : 0), 0)
  // Both layers count traffic for the whole connection. Never add them together.
  const result = {
    sent: total(waiting, 'SOCKET_BYTES_SENT'), received: total(waiting, 'SOCKET_BYTES_RECEIVED'),
    receivedBefore: total(before, 'SOCKET_BYTES_RECEIVED'),
  }
  const tlsBefore = total(before, 'SSL_SOCKET_BYTES_RECEIVED')
  if (tlsBefore) {
    result.tlsReceivedBefore = tlsBefore
    result.tlsReceived = total(waiting, 'SSL_SOCKET_BYTES_RECEIVED')
  }
  return result
}

// Count only frames on streams for which this trace saw an earlier send on this
// session. A local reset can precede queued response data; it is not a drain.
function earlierTraffic(session, sent, until) {
  const earlier = new Set(), reset = new Set(), active = new Set()
  let frames = 0, bytes = 0, afterReset = 0, missingSize = false
  for (const event of session) {
    if (event.time >= until) break
    const id = event.stream
    if (!Number.isInteger(id) || id <= 0 || id === sent.stream) continue
    if (event.name === 'HTTP2_SESSION_SEND_HEADERS' && event.time < sent.time) earlier.add(id)
    if (!earlier.has(id)) continue
    if (event.name === 'HTTP2_SESSION_SEND_RST_STREAM') reset.add(id)
    if (event.time < sent.time || event.name !== 'HTTP2_SESSION_RECV_DATA') continue
    active.add(id)
    frames++
    if (event.dataSize === undefined) missingSize = true
    else bytes += event.dataSize
    if (reset.has(id)) afterReset++
  }
  return { streams: active.size, frames, bytes: missingSize ? undefined : bytes, afterReset }
}

function summarize(rows, lost) {
  if (lost !== false) return { state: 'incomplete' }
  const target = match(rows, 'models')
  if (!target) return { state: 'unmatched' }
  const { start, sent } = target
  const first = match(rows, 'home')
  const session = rows.filter(e => sameSource(e, sent)).sort((a, b) => a.time - b.time)
  const after = session.filter(e => e.time >= sent.time)
  const incoming = e => e.name === 'HTTP2_SESSION_RECV_HEADERS' || e.name === 'HTTP2_SESSION_RECV_DATA'
  const previous = session.filter(e => e.time < sent.time && incoming(e)).at(-1)
  const reply = after.find(e => e.stream === sent.stream && e.name === 'HTTP2_SESSION_RECV_HEADERS')
  const reset = after.find(e => e.stream === sent.stream && e.name.endsWith('_RST_STREAM'))
  const close = after.find(e => e.name === 'HTTP2_SESSION_CLOSE')
  const until = Math.min(reply?.time ?? Infinity, reset?.time ?? Infinity, close?.time ?? Infinity)
  const waiting = after.filter(e => e.time < until)
  const other = waiting.filter(e => e.stream !== sent.stream && incoming(e))
  // Count observed sends still waiting for their first headers, not all active streams.
  const pending = new Set(), open = new Set()
  let windowBefore, minWindow, unknownFin = false
  for (const e of session) {
    if (e.time < until && e.windowSize !== undefined) {
      if (e.time < sent.time) windowBefore = e.windowSize
      minWindow = Math.min(minWindow ?? Infinity, e.windowSize)
    }
    if (e.time >= sent.time || !Number.isInteger(e.stream)) continue
    if (e.name === 'HTTP2_SESSION_SEND_HEADERS') pending.add(e.stream)
    if (e.name === 'HTTP2_SESSION_RECV_HEADERS' || e.name.endsWith('_RST_STREAM')) pending.delete(e.stream)
    if (incoming(e)) {
      if (e.fin === undefined) unknownFin = true
      if (e.fin === false) open.add(e.stream)
    }
    if ((incoming(e) && e.fin === true) || e.name.endsWith('_RST_STREAM')) open.delete(e.stream)
  }
  const ms = e => e && Math.round((e.time - start.time) / 1000)
  // The browser may commit the document before the response stream ends.
  // These observations can extend past the click deadline into trace shutdown.
  let firstData, lastData, end
  if (reply) {
    let started = false
    for (const e of after) {
      if (e === reset || e === close) break
      if (e === reply) started = true
      if (!started || e.stream !== sent.stream || !incoming(e)) continue
      if (e.name === 'HTTP2_SESSION_RECV_DATA') {
        firstData ??= e
        lastData = e
      }
      if (e.fin === true) {
        end = e
        break
      }
    }
  }
  return {
    state: 'matched', sameHomeSession: first && sameSource(first.sent, sent),
    firstDataMs: ms(firstData), lastDataMs: ms(lastData), endMs: ms(end),
    firstStream: sent.stream === 1, priorWithoutHeaders: pending.size,
    priorOpenResponses: unknownFin ? undefined : open.size,
    receiveWindowBefore: windowBefore, minReceiveWindow: minWindow,
    socketBytes: socketActivity(rows, session, sent, until),
    earlierData: earlierTraffic(session, sent, until),
    pingMs: ms(waiting.find(e => e.name === 'HTTP2_SESSION_PING' && e.ack === false)),
    pingAckMs: ms(waiting.find(e => e.name === 'HTTP2_SESSION_PING' && e.ack === true)),
    sendMs: ms(sent), replyMs: ms(reply), lastInboundBeforeSendMs: ms(previous),
    otherFramesWhileWaiting: other.length, lastOtherMs: ms(other.at(-1)),
    resetMs: ms(reset), closeMs: ms(close), closeError: close?.error,
    goAwayMs: ms(after.find(e => e.name === 'HTTP2_SESSION_RECV_GOAWAY')),
  }
}

async function startTrace(browser) {
  const session = await browser.newBrowserCDPSession()
  const rows = []
  session.on('Tracing.dataCollected', ({ value }) => {
    for (const event of value) {
      const row = select(event)
      if (row) rows.push(row)
    }
  })
  try {
    await session.send('Tracing.start', { categories: '-*,netlog', transferMode: 'ReportEvents' })
  } catch {
    await session.detach()
    return async () => ({ state: 'incomplete' })
  }
  return async () => {
    try {
      const done = once(session, 'Tracing.tracingComplete', { signal: AbortSignal.timeout(10000) })
      const [[result]] = await Promise.all([done, session.send('Tracing.end')])
      return summarize(rows, result.dataLossOccurred)
    } finally {
      await session.detach()
    }
  }
}

module.exports = { startTrace }
