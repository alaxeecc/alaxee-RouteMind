const { test } = require('node:test')
const assert = require('node:assert/strict')
const { mkdtemp, writeFile, rm } = require('node:fs/promises')
const { tmpdir } = require('node:os')
const { join } = require('node:path')
const { localProxy, verifyFile, summarize, validateRange, planTrials, responseInfo, videoTrials } = require('./checks.cjs')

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
