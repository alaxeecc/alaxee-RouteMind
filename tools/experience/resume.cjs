// Only request the public fixture. Never execute the downloaded bytes.
const { execFile } = require('node:child_process')
const { promisify } = require('node:util')
const { mkdtemp, readFile, stat, rm } = require('node:fs/promises')
const { createWriteStream, createReadStream } = require('node:fs')
const { pipeline } = require('node:stream/promises')
const { join } = require('node:path')
const { tmpdir } = require('node:os')
const { sample, localProxy, verifyFile, responseInfo, validateRange } = require('./checks.cjs')

async function request(root, server, { start, end, interrupt, validator }) {
  const file = join(root, `part-${start}`)
  const headers = join(root, `headers-${start}`)
  const args = ['-q', '--silent', '--show-error', '--proxy', server, '--noproxy', '',
    '--output', file, '--dump-header', headers, '--max-filesize', String(end - start + 1)]
  if (interrupt) args.push('--max-time', '6', '--limit-rate', '1M')
  else args.push('--max-time', '55', '--range', `${start}-${end}`)
  if (validator) args.push('--header', `If-Range: ${validator}`)
  try {
    await promisify(execFile)('curl', [...args, sample.url], { timeout: 60000 })
    if (interrupt) throw Error('Transfer did not stop early')
  } catch (err) {
    // curl 28 is expected only for the deliberately interrupted first request.
    if (!interrupt || err.code !== 28) throw err
  }
  const info = responseInfo(await readFile(headers, 'latin1'))
  const size = (await stat(file)).size
  if (interrupt) {
    if (info.status !== '200' || !size || size >= sample.size) throw Error('No partial file to resume')
  } else {
    validateRange(info.status, info.range, start, end, size)
  }
  return { file, size, validator: info.validator }
}

async function run() {
  const mode = process.argv[2] ?? 'range'
  if (!['range', 'interrupt'].includes(mode)) throw Error('Expected range or interrupt')
  const { server } = localProxy(process.env.LAB_D)
  const root = await mkdtemp(join(tmpdir(), 'range-'))
  const interrupt = mode === 'interrupt'
  try {
    const end = interrupt ? sample.size - 1 : 4 * 1024 * 1024 - 1
    const first = await request(root, server, { start: 0, end, interrupt })
    if (!first.validator) throw Error('Missing If-Range validator')
    const rest = await request(root, server, { start: first.size, end: sample.size - 1, validator: first.validator })
    await pipeline(createReadStream(rest.file), createWriteStream(first.file, { flags: 'a' }))
    if (!await verifyFile(first.file)) throw Error('Checksum mismatch')
    console.log(JSON.stringify({ status: 'ok', mode, offset: first.size, bytes: sample.size, ifRange: true }))
  } finally {
    await rm(root, { recursive: true, force: true })
  }
}

run().catch(err => {
  console.error(JSON.stringify({ status: 'failed', code: err.code ?? err.message }))
  process.exitCode = 1
})
