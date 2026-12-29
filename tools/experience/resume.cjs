// Only request the public fixture. Never execute the downloaded bytes.
const { execFile } = require('node:child_process')
const { promisify } = require('node:util')
const { mkdtemp, readFile, stat, rm } = require('node:fs/promises')
const { createWriteStream, createReadStream } = require('node:fs')
const { pipeline } = require('node:stream/promises')
const { join } = require('node:path')
const { tmpdir } = require('node:os')
const { fixture, localProxy, verifyFile, responseInfo, resumeRanges, validateRange } = require('./checks.cjs')

async function request(execute, root, server, sample, { start, end, interrupt, validator }) {
  const file = join(await mkdtemp(join(root, 'part-')), 'data')
  const headers = join(root, `headers-${start}`)
  const args = ['-q', '--silent', '--show-error', '--proxy', server, '--noproxy', '',
    '--output', file, '--dump-header', headers, '--max-filesize', String(end - start + 1)]
  if (interrupt) args.push('--max-time', '6', '--limit-rate', '1M')
  else args.push('--max-time', '55', '--range', `${start}-${end}`)
  if (validator) args.push('--header', `If-Range: ${validator}`)
  try {
    await execute('curl', [...args, sample.url], { timeout: 60000 })
    if (interrupt) throw Error('Transfer did not stop early')
  } catch (err) {
    // curl 28 is expected only for the deliberately interrupted first request.
    if (!interrupt || err.code !== 28) {
      const info = responseInfo(await readFile(headers, 'latin1').catch(() => ''))
      const received = await stat(file).then(s => s.size, () => 0)
      err.transfer = { start, end, http: info.status, received }
      throw err
    }
  }
  const info = responseInfo(await readFile(headers, 'latin1'))
  const size = (await stat(file)).size
  if (interrupt) {
    if (info.status !== '200' || !size || size >= sample.size) throw Error('No partial file to resume')
  } else {
    validateRange(info.status, info.range, start, end, size, sample.size)
  }
  return { file, size, validator: info.validator }
}

async function run([mode = 'range', source = 'python', strategy = 'single'], execute) {
  if (!['range', 'interrupt'].includes(mode)) throw Error('Expected range or interrupt')
  const sample = fixture(source)
  if (!['single', 'split'].includes(strategy)) throw Error('Expected single or split')
  const { server } = localProxy(process.env.LAB_D)
  const root = await mkdtemp(join(tmpdir(), 'range-'))
  const interrupt = mode === 'interrupt'
  try {
    const end = interrupt ? sample.size - 1 : 4 * 1024 * 1024 - 1
    const first = await request(execute, root, server, sample, { start: 0, end, interrupt })
    if (!first.validator) throw Error('Missing If-Range validator')
    const start = performance.now()
    const ranges = resumeRanges(first.size, sample.size, strategy === 'split')
    // Wait for every curl process before cleanup, including when an earlier part fails.
    const parts = await Promise.allSettled(ranges.map(range =>
      request(execute, root, server, sample, { ...range, validator: first.validator })))
    const failed = parts.filter(part => part.status === 'rejected')
    if (failed.length) {
      const error = failed[0].reason
      error.transfer = { ...error.transfer, offset: first.size, failedParts: failed.length, parts: parts.length }
      throw error
    }
    for (const { value } of parts) {
      await pipeline(createReadStream(value.file), createWriteStream(first.file, { flags: 'a' }))
    }
    if (!await verifyFile(first.file, sample)) throw Error('Checksum mismatch')
    const resumeMs = Math.round(performance.now() - start)
    return { status: 'ok', mode, source, strategy, parts: parts.length,
      offset: first.size, bytes: sample.size, ifRange: true, resumeMs }
  } finally {
    await rm(root, { recursive: true, force: true })
  }
}

module.exports = { run }
if (require.main === module) run(process.argv.slice(2), promisify(execFile)).then(result => {
  console.log(JSON.stringify(result))
}).catch(err => {
  console.error(JSON.stringify({ status: 'failed', code: err.code ?? err.message, ...err.transfer }))
  process.exitCode = 1
})
