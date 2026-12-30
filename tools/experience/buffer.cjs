// Exercise the opt-in buffer action on a real media element without contacting a video host.
const { chromium } = require('playwright-core')
const { execFileSync } = require('node:child_process')
const { readFileSync } = require('node:fs')
const { join } = require('node:path')

// Record once so every trial receives the same silent frames and timestamps.
async function record() {
  const canvas = document.createElement('canvas')
  canvas.width = 160
  canvas.height = 120
  document.body.appendChild(canvas)
  const ctx = canvas.getContext('2d')
  ctx.fillRect(0, 0, canvas.width, canvas.height)
  const stream = canvas.captureStream(0)
  const [track] = stream.getVideoTracks()
  try {
    const recorder = new MediaRecorder(stream, { mimeType: 'video/webm;codecs=vp8' })
    const chunks = []
    recorder.ondataavailable = event => chunks.push(event.data)
    recorder.start()
    for (let frame = 0; frame < 15; frame++) {
      ctx.fillStyle = frame % 2 ? '#126' : '#37b'
      ctx.fillRect(0, 0, canvas.width, canvas.height)
      ctx.fillStyle = 'white'
      ctx.fillRect(frame * 2, 10, 15, 15)
      track.requestFrame()
      await new Promise(resolve => setTimeout(resolve, 40))
    }
    const stopped = new Promise(resolve => { recorder.onstop = resolve })
    recorder.stop()
    await stopped
    return Array.from(new Uint8Array(await new Blob(chunks).arrayBuffer()))
  } finally {
    stream.getTracks().forEach(track => track.stop())
    canvas.remove()
  }
}

async function trial({ bytes, prebuffered, validate }) {
  const delay = ms => new Promise(resolve => setTimeout(resolve, ms))
  const once = (object, event) => new Promise(resolve => object.addEventListener(event, resolve, { once: true }))
  const segment = Uint8Array.from(bytes)
  const mimeType = 'video/webm;codecs=vp8'
  const video = document.createElement('video')
  video.muted = true
  document.body.appendChild(video)
  const source = new MediaSource()
  const url = URL.createObjectURL(source)
  try {
    video.src = url
    await once(source, 'sourceopen')
    const buffer = source.addSourceBuffer(mimeType)
    buffer.mode = 'sequence'
    source.duration = 60
    async function append() {
      const done = once(buffer, 'updateend')
      buffer.appendBuffer(segment)
      await done
      if (source.readyState !== 'open' || !buffer.buffered.length) throw Error('Invalid WebM segment')
    }
    await append()
    if (validate) return buffer.buffered.end(0)
    if (prebuffered) {
      for (let i = 0; i < 10 && buffer.buffered.end(0) < 3.6; i++) await append()
    }
    await video.play()
    const start = performance.now(), position = video.currentTime
    let resumed, waiting, stalls = 0, waitMs = 0
    video.addEventListener('play', () => { resumed = performance.now() })
    video.addEventListener('waiting', () => {
      if (resumed && !waiting && !video.paused) { stalls++; waiting = performance.now() }
    })
    video.addEventListener('playing', () => {
      if (waiting) waitMs += performance.now() - waiting
      waiting = undefined
    })
    if (inspectPage('buffer').video.state !== 'buffering') throw Error('Buffer action unavailable')
    if (!prebuffered) {
      await delay(350)
      await append()
    }
    const earlySeconds = video.buffered.end(0) - video.currentTime
    if (prebuffered) {
      if (earlySeconds < 3.5 || earlySeconds >= 5) throw Error('Unexpected initial buffer')
    } else {
      if (earlySeconds >= 2 || earlySeconds < 0.8) throw Error('Unexpected sample duration')
      await delay(start + 4100 - performance.now())
      for (let i = 0; i < 12; i++) await append()
    }
    while (!video.error && video.currentTime - position < 2) await delay(20)
    if (!resumed || video.paused || waiting || video.error || video.readyState < 3) throw Error('Playback did not recover')
    return { earlySeconds, pauseMs: Math.round(resumed - start), stalls, waitMs: Math.round(waitMs),
      twoSecondsMs: Math.round(performance.now() - start) }
  } finally {
    video.pause()
    URL.revokeObjectURL(url)
  }
}

async function run() {
  const scripts = {
    '26.10': execFileSync('git', ['show', '0588912fa45de263efbb9c6e04d10a6167f19989:browser/page.js'],
      { cwd: __dirname, encoding: 'utf8' }),
    current: readFileSync(join(__dirname, '../../browser/page.js'), 'utf8'),
  }
  const browser = await chromium.launch({ channel: 'msedge', headless: true, chromiumSandbox: true,
    proxy: { server: 'http://127.0.0.1:1' }, args: ['--disable-background-networking'] })
  try {
    let bytes
    for (let round = 1; round <= 3; round++) {
      const versions = Object.keys(scripts)
      if (round === 2) versions.reverse()
      const trials = [false, true].flatMap(prebuffered => versions.map(version => ({ version, prebuffered })))
      for (const { version, prebuffered } of trials) {
        const page = await browser.newPage({ serviceWorkers: 'block', acceptDownloads: false })
        let timer
        try {
          await page.route('**/*', route => route.request().resourceType() === 'document'
            ? route.fulfill({ contentType: 'text/html', body: '<!doctype html><body>' }) : route.abort())
          await page.goto('https://fixture.invalid/')
          await page.addScriptTag({ content: scripts[version] })
          const deadline = new Promise((_, reject) => { timer = setTimeout(() => reject(Error('Playback timeout')), 15000) })
          if (!bytes) {
            // Validate the recording before comparing versions. A cold encoder may emit only a header.
            for (let attempt = 1; attempt <= 3; attempt++) {
              const sample = await Promise.race([page.evaluate(record), deadline])
              try {
                const duration = await Promise.race([page.evaluate(trial, { bytes: sample, validate: true }), deadline])
                if (duration < 0.45 || duration >= 0.95) throw Error('Unexpected segment duration')
                bytes = sample
                break
              } catch (error) {
                console.log(JSON.stringify({ rejectedSample: attempt, size: sample.length, error: error.message.split('\n')[0] }))
                if (attempt === 3 || error.message === 'Playback timeout') throw error
              }
            }
          }
          const result = await Promise.race([page.evaluate(trial, { bytes, prebuffered }), deadline])
          console.log(JSON.stringify({ round, version, prebuffered, ...result }))
        } catch (error) {
          console.log(JSON.stringify({ round, version, prebuffered, error: error.message.split('\n')[0] }))
          process.exitCode = 1
        } finally { clearTimeout(timer); await page.close() }
      }
    }
  } finally { await browser.close() }
}
run().catch(error => { console.error(error.name, error.message.split('\n')[0]); process.exitCode = 1 })
