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

module.exports = { fixture, localProxy, verifyFile, responseInfo, resumeRanges, validateRange }
