const { test } = require('node:test')
const assert = require('node:assert/strict')
const { mkdtemp, writeFile, rm } = require('node:fs/promises')
const { tmpdir } = require('node:os')
const { join } = require('node:path')
const { fixture, localProxy, verifyFile, validateRange, responseInfo } = require('./checks.cjs')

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

test('large downloads use the same archive at both sources', () => {
  assert.throws(() => fixture('https://example.org'))
  const google = fixture('google')
  const aliyun = fixture('aliyun')
  assert.notEqual(google.url, aliyun.url)
  assert.deepEqual({ ...aliyun, url: google.url }, google)
  validateRange('206', 'bytes 76262296-76262298/76262299', 76262296, 76262298, 3, google.size)
  assert.throws(() => validateRange('206', 'bytes 4-9/11133606', 4, 9, 6, google.size))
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
