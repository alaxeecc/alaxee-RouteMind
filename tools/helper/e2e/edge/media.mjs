// A disposable Edge profile and synthetic media only. Trust the fixture key in
// this process, not the machine's certificate store or a regular Edge profile.
import assert from 'node:assert/strict'
import { chromium } from 'playwright-core'

const [port, spki] = process.argv.slice(2)
const browser = await chromium.launch({
  channel: 'msedge', headless: true, chromiumSandbox: true,
  proxy: { server: `http://127.0.0.1:${port}` },
  args: [
    `--ignore-certificate-errors-spki-list=${spki}`,
    '--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1',
    '--disable-background-networking', '--disable-sync', '--disable-quic',
  ],
})
try {
  const page = await browser.newPage()
  const origin = 'https://media.example'
  const responses = []
  page.on('response', r => responses.push([r.url(), r.request().method(), r.status()]))
  page.on('requestfailed', r => console.error(r.url(), r.failure()))
  const response = await page.goto(`${origin}/`, { timeout: 15000 })
  assert.equal(response.status(), 200)
  assert.equal(await page.title(), 'RouteMind')
  const stats = await page.evaluate(async () => {
    const img = document.querySelector('img')
    await img.decode()
    const nav = performance.getEntriesByType('navigation')[0]
    const image = performance.getEntriesByName(img.src)[0]
    const canvas = document.createElement('canvas')
    canvas.width = 160
    canvas.height = 90
    const ctx = canvas.getContext('2d')
    const stream = canvas.captureStream(20)
    const chunks = []
    const recorder = new MediaRecorder(stream, { mimeType: 'video/webm;codecs=vp8' })
    recorder.ondataavailable = e => chunks.push(e.data)
    const stopped = new Promise((resolve, reject) => {
      recorder.onstop = resolve
      recorder.onerror = reject
    })
    recorder.start()
    for (let i = 0; i < 20; i++) {
      ctx.fillStyle = `rgb(${i * 12},128,32)`
      ctx.fillRect(0, 0, canvas.width, canvas.height)
      await new Promise(resolve => setTimeout(resolve, 55))
    }
    recorder.stop()
    await stopped
    stream.getTracks().forEach(track => track.stop())
    const body = new Blob(chunks, { type: 'video/webm' })
    const upload = await fetch('/clip.webm', { method: 'POST', body })
    if (upload.status !== 201) throw Error(`video upload: ${upload.status}`)
    const video = document.querySelector('video')
    const start = performance.now()
    const playback = new Promise((resolve, reject) => {
      video.onended = resolve
      video.onerror = () => reject(Error(video.error.message))
      setTimeout(() => reject(Error('video playback timed out')), 10000)
    })
    video.src = '/clip.webm'
    await video.play()
    const playMs = performance.now() - start
    await playback
    const quality = video.getVideoPlaybackQuality()
    return {
      pageLoadMs: nav.loadEventEnd, imageMs: image.duration,
      image: [img.naturalWidth, img.naturalHeight], video: [video.videoWidth, video.videoHeight],
      videoBytes: body.size, playMs, playedSeconds: video.currentTime,
      frames: quality.totalVideoFrames, dropped: quality.droppedVideoFrames,
    }
  })
  console.log('Edge loopback', browser.version(), JSON.stringify(stats))
  assert.deepEqual(stats.image, [96, 64])
  assert.deepEqual(stats.video, [160, 90])
  assert.ok(stats.playedSeconds > 0.5 && stats.frames - stats.dropped >= 2)
  assert.ok(responses.some(([url, method, status]) => url === origin + '/image.png' && method === 'GET' && status === 200))
  assert.ok(responses.some(([url, method, status]) => url === origin + '/clip.webm' && method === 'GET' && status === 206))
} finally {
  await browser.close()
}
