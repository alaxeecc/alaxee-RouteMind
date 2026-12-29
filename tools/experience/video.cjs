// Play only the 640x360 video representation. No audio, account or user profile.
const { chromium } = require('playwright-core')
const { localProxy, videoTrials } = require('./checks.cjs')

async function playback({ segments, maxSeconds, readAhead }) {
  const id = 'bbb_30fps_640x360_800k'
  const media = document.createElement('video')
  document.body.appendChild(media)
  media.muted = true
  const source = new MediaSource()
  const url = URL.createObjectURL(source)
  media.src = url
  const started = performance.now()
  const result = { firstFrameMs: null, stalls: 0, stallMs: 0, segments: 0, throttledSegments: 0 }
  let stalledAt = null
  function resume() {
    if (stalledAt !== null) result.stallMs += performance.now() - stalledAt
    stalledAt = null
  }
  media.addEventListener('waiting', () => {
    if (result.firstFrameMs !== null && stalledAt === null && !media.ended) {
      result.stalls++
      stalledAt = performance.now()
    }
  })
  media.addEventListener('playing', resume)
  media.requestVideoFrameCallback(() => { result.firstFrameMs = Math.round(performance.now() - started) })
  const controller = new AbortController()
  const { signal } = controller
  function once(target, name) {
    return new Promise((resolve, reject) => {
      const clean = () => {
        target.removeEventListener(name, done)
        target.removeEventListener('error', fail)
        signal.removeEventListener('abort', fail)
      }
      function done() { clean(); resolve() }
      function fail() { clean(); reject(new Error('playback')) }
      target.addEventListener(name, done)
      target.addEventListener('error', fail)
      signal.addEventListener('abort', fail)
      if (signal.aborted) fail()
    })
  }
  const timer = setTimeout(() => controller.abort('timeout'), maxSeconds * 1000)
  media.addEventListener('error', () => controller.abort('media error'))
  try {
    await once(source, 'sourceopen')
    const buffer = source.addSourceBuffer('video/mp4; codecs="avc1.64001e"')
    for (let i = 0; i <= segments; i++) {
      // Four seconds per segment. Bound read-ahead to avoid a bulk download.
      if (i > 1 && (i - 1) * 4 - media.currentTime > readAhead) {
        result.throttledSegments++
        while ((i - 1) * 4 - media.currentTime > readAhead) await once(media, 'timeupdate')
      }
      const response = await fetch(`https://dash.akamaized.net/akamai/bbb_30fps/${id}/${id}_${i}.m4v`, { signal })
      if (!response.ok) {
        result.http = response.status
        throw Error('segment')
      }
      const bytes = await response.arrayBuffer()
      buffer.appendBuffer(bytes)
      await once(buffer, 'updateend')
      result.segments = i
      if (i === 1) media.play().catch(() => controller.abort('playback error'))
    }
    source.endOfStream()
    if (!media.ended) await once(media, 'ended')
    result.status = media.currentTime >= segments * 4 - 0.1 && result.firstFrameMs !== null ? 'ok' : 'incomplete'
  } catch (err) {
    result.status = signal.aborted ? signal.reason : result.http ? 'http error' : err.name
  } finally {
    clearTimeout(timer)
    resume()
    result.stallMs = Math.round(result.stallMs)
    result.playedSeconds = Math.round(media.currentTime * 1000) / 1000
    result.droppedFrames = media.getVideoPlaybackQuality().droppedVideoFrames
    media.pause()
    URL.revokeObjectURL(url)
  }
  return result
}

async function run() {
  const trials = videoTrials(process.argv[2] ?? 'baseline')
  const browser = await chromium.launch({ channel: 'msedge', headless: true, proxy: localProxy(process.env.LAB_D) })
  try {
    for (const trial of trials) {
      const page = await browser.newPage()
      try {
        const result = await page.evaluate(playback, trial)
        console.log(JSON.stringify({ round: trial.round, readAhead: trial.readAhead, ...result }))
      } finally { await page.close() }
    }
  } finally { await browser.close() }
}
run().catch(err => { console.error(err.name); process.exitCode = 1 })
