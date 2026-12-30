const { createHash } = require('node:crypto')
const { createReadStream } = require('node:fs')

// Python 3.12.10 x64 embedded package. SHA-256 in both .sigstore and .spdx.json.
const sample = {
  url: 'https://www.python.org/ftp/python/3.12.10/python-3.12.10-embed-amd64.zip',
  size: 11133606,
  digest: '4acbed6dd1c744b0376e3b1cf57ce906f9dc9e95e68824584c8099a63025a3c3',
}

// Same archive at both sources. Size and digest from https://go.dev/dl/?mode=json&include=all
function fixture(source = 'python') {
  if (source === 'python') return sample
  if (!['google', 'aliyun'].includes(source)) throw Error('Unknown download source')
  const base = source === 'google' ? 'https://dl.google.com/go/' : 'https://mirrors.aliyun.com/golang/'
  return {
    url: base + 'go1.22.5.windows-amd64.zip',
    size: 76262299,
    digest: '59968438b8d90f108fd240d4d2f95b037e59716995f7409e0a322dcb996e9f42',
  }
}

function localProxy(port) {
  if (typeof port !== 'string' || !/^[1-9]\d{0,4}$/.test(port) || Number(port) > 65535) {
    throw new Error('Specify a local HTTP proxy port between 1 and 65535')
  }
  return { server: `http://127.0.0.1:${port}` }
}

async function verifyFile(path, expected = sample) {
  const hash = createHash('sha256')
  let size = 0
  for await (const chunk of createReadStream(path)) {
    size += chunk.length
    if (size > expected.size) return false
    hash.update(chunk)
  }
  return size === expected.size && hash.digest('hex') === expected.digest
}

function summarize(records) {
  if (!records.length) throw new Error('Missing results')
  const counts = { ok: 0, timeout: 0, invalid: 0, failed: 0 }
  const times = []
  for (const { status, seconds } of records) {
    if (!Object.hasOwn(counts, status)) throw new Error('Unknown outcome')
    counts[status]++
    if (status === 'ok') {
      if (!Number.isFinite(seconds) || seconds < 0 || seconds > 30) throw new Error('Invalid completion time')
      times.push(seconds)
    }
  }
  times.sort((a, b) => a - b)
  const mid = Math.floor(times.length / 2)
  const median = times.length % 2 ? times[mid] : (times[mid - 1] + times[mid]) / 2
  return { total: records.length, ...counts, medianSuccessSeconds: times.length ? median : null }
}

function responseInfo(raw) {
  const block = raw.trim().split(/\r?\n\r?\n/).at(-1)
  const header = name => block.match(new RegExp(`^${name}:[ \\t]*([^\\r\\n]+)`, 'im'))?.[1].trim()
  const tag = header('etag')
  const date = header('last-modified')
  const validator = /^"[\x21\x23-\x7e]*"$/.test(tag) ? tag :
    date && Number.isFinite(Date.parse(date)) && new Date(date).toUTCString() === date ? date : undefined
  return {
    status: block.match(/^HTTP\/[\d.]+ (\d{3})\b/i)?.[1],
    range: header('content-range'),
    validator,
  }
}

function resumeRanges(offset, size, split) {
  if (!Number.isSafeInteger(offset) || !Number.isSafeInteger(size) || offset <= 0 || offset >= size) {
    throw Error('Invalid partial file size')
  }
  const length = Math.ceil((size - offset) / (split ? 4 : 1))
  const ranges = []
  for (let start = offset; start < size; start += length) {
    ranges.push({ start, end: Math.min(start + length, size) - 1 })
  }
  return ranges
}

function validateRange(status, range, start, end, length, size = sample.size) {
  if (!Number.isInteger(start) || start < 0 || !Number.isInteger(end) || end < start || end >= size ||
      status !== '206' || range !== `bytes ${start}-${end}/${size}` || length !== end - start + 1) {
    throw new Error('Unexpected partial response')
  }
}

// Rotate the entry order and alternate which workload starts each round.
function planTrials(scenario, paths, env) {
  localProxy(env.LAB_D)
  if (scenario === 'large' && !paths.length) {
    return [1, 2, 3].flatMap(round => loadOrder(round).flatMap((paired, index) =>
      (index === 0 ? ['google', 'aliyun'] : ['aliyun', 'google']).map(source =>
        ({ mode: paired ? 'paired' : 'solo', path: 'D', parallel: false, round, source }))))
  }
  if (scenario === 'direct' && !paths.length) {
    return planTrials('streams', [], env).flatMap(trial =>
      loadOrder(trial.round).map(direct => ({ ...trial, direct })))
  }
  if (['protocol', 'throttle'].includes(scenario) && !paths.length) {
    const pairs = [1, 2, 3].flatMap(round => loadOrder(round).flatMap(paired =>
      loadOrder(round).map(alternate => ({ mode: 'web', path: 'D', parallel: false, round, paired,
        ...(scenario === 'protocol' ? { disableHttp2: alternate } :
          { streams: true, throttle: alternate ? 'exempt' : 'shared' }) }))))
    return scenario === 'protocol' ? pairs : pairs.concat(planTrials('load', [], env))
  }
  if (['viewport', 'scroll'].includes(scenario) && !paths.length) {
    const scroll = scenario === 'scroll'
    const pairs = [false, true].flatMap(paired => [1, 2, 3].flatMap(round => {
      const order = loadOrder(round)
      if (scroll !== paired) order.reverse()
      return order.map(deferImages => ({ mode: 'web', path: 'D', parallel: false, round, paired,
        streams: true, deferImages, ...(scroll ? { scroll: true } : {}) }))
    }))
    return pairs.concat(planTrials('load', [], env))
  }
  if (scenario === 'streams' && !paths.length) {
    return planTrials('load', [], env).map(trial => ({ ...trial, streams: true }))
  }
  if (scenario === 'load' && !paths.length) {
    return [1, 2, 3].flatMap(round => loadOrder(round).map(paired =>
      ({ mode: 'web', path: 'D', parallel: false, round, paired })))
  }
  if (!paths.length || !['solo', 'paired', 'web', 'compare', 'routes'].includes(scenario)) {
    throw Error('Expected load, streams, direct, throttle, viewport, scroll, protocol or large alone, or solo, paired, web, compare or routes with entries')
  }
  const ports = new Set()
  for (const path of new Set(['D', ...paths])) {
    if (!['A', 'B', 'D'].includes(path) || (scenario === 'web' && path !== 'D')) {
      throw Error('Unexpected entry')
    }
    const { server } = localProxy(env[`LAB_${path}`])
    if (ports.has(server)) throw Error('Use distinct ports for distinct entries')
    ports.add(server)
  }
  if (scenario === 'routes') {
    if (paths.length !== 3 || new Set(paths).size !== 3) throw Error('Expected three distinct entries')
    const trials = []
    for (let round = 0; round < 3; round++) {
      const order = paths.slice(round).concat(paths.slice(0, round))
      const modes = round % 2 ? ['solo', 'paired'] : ['paired', 'solo']
      for (const mode of modes) {
        const entries = mode === 'paired' ? order : [...order].reverse()
        for (const path of entries) trials.push({ mode, path, parallel: false, round: round + 1 })
      }
    }
    return trials
  }
  if (scenario !== 'compare') return paths.map(path => ({ mode: scenario, path, parallel: false }))
  // Reverse the feature flag order within pairs to reduce time-of-day bias.
  return paths.flatMap(path => [
    [['paired', false], ['solo', true]],
    [['solo', false], ['paired', true]],
    [['paired', true], ['solo', false]],
  ].flatMap((pairs, i) => pairs.flatMap(([mode, first]) =>
    [first, !first].map(parallel => ({ mode, path, parallel, round: i + 1 })))))
}

// Reverse the middle pair; finish with the original workload.
function loadOrder(round) {
  return round === 2 ? [false, true] : [true, false]
}

function videoTrials(mode) {
  if (mode === 'smoke') return [{ round: 1, segments: 2, maxSeconds: 25, readAhead: 12 }]
  if (mode === 'long') return [{ round: 1, height: 1080, segments: 75, maxSeconds: 360, readAhead: 12 }]
  if (mode === 'load' || mode === 'quality') {
    return [1, 2, 3].flatMap(round => loadOrder(round).map(alternate => ({
      round, segments: 15, maxSeconds: 90, readAhead: 12,
      paired: mode === 'load' && alternate,
      height: mode === 'quality' && alternate ? 720 : 1080,
    })))
  }
  if (!['baseline', 'compare'].includes(mode)) throw Error('Expected baseline, smoke, compare, load, quality or long')
  return [1, 2, 3].flatMap(round => {
    const thresholds = mode === 'baseline' ? [12] : round === 2 ? [12, 24] : [24, 12]
    return thresholds.map(readAhead => ({ round, segments: 30, maxSeconds: 165, readAhead }))
  })
}

module.exports = { sample, fixture, localProxy, verifyFile, summarize, responseInfo, resumeRanges, validateRange, planTrials, loadOrder, videoTrials }
