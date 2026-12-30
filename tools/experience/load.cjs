// Disposable background transfer for web/video comparisons. Never save or execute the body.
const childProcess = require('node:child_process')
const { createHash } = require('node:crypto')
const { localProxy, sample } = require('./checks.cjs')

async function withDownload(task, { waitForData = false } = {}) {
  const { server } = localProxy(process.env.LAB_D)
  const firstData = waitForData ? Promise.withResolvers() : null
  const load = { bytes: 0, completed: 0, maxGapMs: 0 }
  let child, stopped = false, last = performance.now()
  function progress() {
    const now = performance.now()
    load.maxGapMs = Math.max(load.maxGapMs, Math.round(now - last))
    last = now
  }
  async function transfer() {
    // Three transfers cover the longest paired trial (90 s), even if Edge hangs.
    while (!stopped && load.completed < 3) {
      const hash = createHash('sha256')
      let size = 0
      const args = ['-q', '--silent', '--fail', '--proxy', server, '--noproxy', '',
        '--max-time', '65', '--limit-rate', '256K', '--max-filesize', String(sample.size), sample.url]
      child = childProcess.spawn('curl', args, { stdio: ['ignore', 'pipe', 'ignore'], windowsHide: true })
      child.stdout.on('data', chunk => {
        if (stopped) return
        progress()
        hash.update(chunk)
        size += chunk.length
        load.bytes += chunk.length
        if (load.bytes === chunk.length && chunk.length) firstData?.resolve()
      })
      const code = await new Promise((resolve, reject) => {
        child.once('error', reject)
        // Capture the order at close, even if the page finishes in the same tick.
        child.once('close', code => resolve(stopped ? 'interrupted' : code))
      })
      if (code === 'interrupted') break
      if (code !== 0 || size !== sample.size || hash.digest('hex') !== sample.digest) {
        load.failed = true
        break
      }
      load.completed++
    }
  }
  const running = transfer().catch(() => { load.failed = true })
  try {
    // A short cold visit can finish before curl connects. Keep failed starts in the results.
    if (firstData) {
      const timer = setTimeout(firstData.resolve, 8000)
      await Promise.race([firstData.promise, running])
      clearTimeout(timer)
      load.ready = load.bytes > 0
    }
    return { ...await task(firstData ? () => load.bytes : undefined), load }
  } finally {
    progress()
    stopped = true
    child?.kill()
    await running
  }
}

module.exports = { withDownload }
