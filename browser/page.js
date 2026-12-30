// Chrome serializes this function into the extension's isolated world in the top frame.
// Return only measurements, never document content, resource URLs or media sources.
function inspectPage(action) {
  if (!['https:', 'http:'].includes(location.protocol)) return null
  if (action === 'reload') {
    location.reload()
    return { reloading: true }
  }
  function area(element) {
    const r = element.getBoundingClientRect()
    if (r.bottom <= 0 || r.right <= 0 || r.top >= innerHeight || r.left >= innerWidth) return 0
    if (element.checkVisibility && !element.checkVisibility({ visibilityProperty: true, opacityProperty: true })) return 0
    return (Math.min(innerWidth, r.right) - Math.max(0, r.left)) *
      (Math.min(innerHeight, r.bottom) - Math.max(0, r.top))
  }
  const nav = performance.getEntriesByType('navigation')[0]
  const paint = performance.getEntriesByName('first-contentful-paint', 'paint')[0]
  const result = {
    response: nav?.responseStart || null, paint: paint?.startTime || null,
    offline: !navigator.onLine, loading: document.readyState !== 'complete',
    loaded: 0, broken: 0, pending: 0, retryable: 0, retried: 0, video: null,
  }
  function retryAttribute(image) {
    if (!image.complete || image.naturalWidth || !/^https?:\/\//i.test(image.currentSrc)) return null
    return image.hasAttribute('src') ? 'src' : image.hasAttribute('srcset') ? 'srcset' : null
  }
  function retry(image, attr) {
    // Re-evaluate the original selection without changing URLs, sizes or signed query strings.
    image.setAttribute(attr, image.getAttribute(attr))
  }

  // One opt-in session per document. Listen for failures instead of repeatedly scanning the page.
  if (action === 'stop') globalThis.routeMindImages?.stop()
  if (action === 'watch' && !globalThis.routeMindImages) {
    const pending = new Map()
    const seen = new WeakSet()
    const batch = new Map()
    const expires = performance.now() + 60000
    const session = { count: 0, get queued() { return pending.size }, schedule, stop }
    let timer, allLoaded = true, limit = 2
    function schedule(image, delay = 750) {
      if (seen.has(image) || session.count + pending.size >= 12 || !retryAttribute(image) || !area(image)) return
      seen.add(image)
      pending.set(image, { src: image.currentSrc, due: performance.now() + delay })
      arm(delay)
    }
    function backOff() {
      allLoaded = false
      limit = 2
    }
    const onAvailability = () => arm()
    function arm(delay = 750) {
      if (globalThis.routeMindImages !== session) return
      const now = performance.now()
      if (now >= expires) return stop()
      if (!navigator.onLine || document.hidden) {
        backOff()
        clearTimeout(timer)
        timer = undefined
      } else if (pending.size && timer === undefined) {
        const next = Math.min(...Array.from(pending.values(), item => item.due))
        timer = setTimeout(drain, Math.max(delay, Math.ceil(next - now)))
      }
    }
    function drain() {
      timer = undefined
      if (globalThis.routeMindImages !== session || !navigator.onLine || document.hidden) return
      const now = performance.now()
      if (now >= expires) return stop()
      // A replaced or detached image may never emit a terminal event. Keep slots for slow requests.
      for (const [image, src] of batch) {
        if (!image.isConnected || image.complete || (image.currentSrc && image.currentSrc !== src)) {
          batch.delete(image)
          backOff()
        }
      }
      if (batch.size >= limit) return arm()
      // Read layout before any writes. Give the largest visible failures the first slots.
      const ready = []
      for (const [image, { src, due }] of pending) {
        if (now < due) continue
        const attr = retryAttribute(image)
        const size = attr && image.isConnected && image.currentSrc === src && area(image)
        if (size) ready.push({ image, attr, size })
        else pending.delete(image)
      }
      if (!ready.length) return arm(1)
      if (!batch.size) allLoaded = true
      const slots = Math.min(2, limit - batch.size)
      for (const { image, attr } of ready.sort((a, b) => b.size - a.size).slice(0, slots)) {
        pending.delete(image)
        batch.set(image, image.currentSrc)
        session.count++
        retry(image, attr)
      }
      if (session.count === 12) stop()
      else arm(limit === 4 && batch.size < limit ? 150 : 750)
    }
    function onLoad({ target }) {
      if (!batch.has(target)) return
      if (!target.naturalWidth || target.currentSrc !== batch.get(target)) backOff()
      batch.delete(target)
      // Fast connections needn't wait out the pacing delay after a successful batch.
      if (allLoaded && !batch.size && pending.size && timer !== undefined) {
        limit = 4
        clearTimeout(timer)
        timer = undefined
        arm(50)
      }
    }
    function onError({ target }) {
      if (!batch.delete(target)) {
        if (target instanceof HTMLImageElement) schedule(target)
        return
      }
      backOff()
      clearTimeout(timer)
      timer = undefined
      arm()
    }
    function stop() {
      if (globalThis.routeMindImages !== session) return
      delete globalThis.routeMindImages
      clearTimeout(expiry)
      clearTimeout(timer)
      pending.clear()
      batch.clear()
      document.removeEventListener('load', onLoad, true)
      window.removeEventListener('online', onAvailability)
      window.removeEventListener('offline', onAvailability)
      document.removeEventListener('visibilitychange', onAvailability)
      document.removeEventListener('error', onError, true)
      window.removeEventListener('pagehide', stop)
    }
    globalThis.routeMindImages = session
    const expiry = setTimeout(stop, 60000)
    document.addEventListener('load', onLoad, true)
    window.addEventListener('online', onAvailability)
    window.addEventListener('offline', onAvailability)
    document.addEventListener('visibilitychange', onAvailability)
    document.addEventListener('error', onError, true)
    window.addEventListener('pagehide', stop)
  }
  const watch = globalThis.routeMindImages
  result.watching = !!watch
  result.automatic = watch?.count || 0
  for (const image of document.images) {
    if (!(image.currentSrc || image.getAttribute('src') || image.srcset) || !area(image)) continue
    if (!image.complete || !image.currentSrc) { result.pending++; continue }
    if (image.naturalWidth) { result.loaded++; continue }
    result.broken++
    const attr = retryAttribute(image)
    if (!attr) continue
    result.retryable++
    // Already broken when the user opted in. Newly arriving errors get more time.
    if (action === 'watch') watch.schedule(image, 200)
    if (action === 'retry' && !result.offline && !watch && result.retried < 12) {
      retry(image, attr)
      result.retried++
    }
  }
  result.queued = watch?.queued || 0

  const active = globalThis.routeMindBuffer
  if (active) {
    if (action === 'resume') active.finish(true)
    else {
      result.video = active.snapshot()
      return result
    }
  }
  let video, largest = 0
  for (const candidate of document.querySelectorAll('video')) {
    const size = area(candidate)
    if (!size) continue
    const score = size + (candidate.paused || candidate.ended ? 0 : innerWidth * innerHeight)
    if (score > largest) { video = candidate; largest = score }
  }
  if (!video) return result
  function ahead() {
    const ranges = video.buffered
    for (let i = 0; i < ranges.length; i++) {
      if (ranges.start(i) <= video.currentTime && ranges.end(i) >= video.currentTime) {
        return ranges.end(i) - video.currentTime
      }
    }
    return 0
  }
  function snapshot() {
    const seconds = ahead()
    const rate = video.playbackRate
    const playable = Number.isFinite(rate) && rate > 0 ? seconds / rate : null
    return { state: 'buffering', seconds, playable, height: video.videoHeight }
  }
  const info = result.video = snapshot()
  if (video.error) info.state = 'error'
  else if (video.ended || video.paused || video.seeking || info.playable === null) info.state = 'paused'
  else if (!Number.isFinite(video.duration) || !video.currentSrc || video.srcObject) info.state = 'stream'
  else if (info.playable >= 6 || video.duration - video.currentTime <= info.seconds + 0.25) info.state = 'enough'
  else info.state = 'ready'
  if (action !== 'buffer' || info.state !== 'ready') return result

  // Keep the bounded wait in the tab so closing the popup cannot strand a paused video.
  const source = video.currentSrc
  const cancel = () => finish(false)
  let best = info.seconds, lastGrowth = performance.now()
  const sameMedia = () => video.isConnected && video.currentSrc === source &&
    !video.srcObject && Number.isFinite(video.duration) && Number.isFinite(video.playbackRate) && video.playbackRate > 0
  const check = () => {
    if (!sameMedia()) return cancel()
    const { seconds, playable } = snapshot()
    const now = performance.now()
    if (seconds > best) {
      best = seconds
      lastGrowth = now
    }
    // Only wait longer for a slow segment if the player demonstrably fetches while paused.
    // Already-buffered playback covers part of the gap; don't spend all four seconds paused.
    const idleLimit = best - info.seconds >= 0.25 ? Math.max(2000, 4000 - playable * 1000) : 2000
    if (now - lastGrowth >= idleLimit || playable >= 6 ||
        seconds >= video.duration - video.currentTime - 0.1) finish(true)
  }
  const events = ['play', 'seeking', 'emptied', 'ended', 'error', 'loadstart']
  function finish(resume) {
    if (globalThis.routeMindBuffer?.finish !== finish) return
    delete globalThis.routeMindBuffer
    clearTimeout(timer)
    clearInterval(poll)
    window.removeEventListener('pagehide', cancel)
    for (const name of events) video.removeEventListener(name, cancel)
    if (resume && sameMedia() && video.paused && !video.ended && !video.error &&
        !video.seeking) video.play().catch(() => {})
  }
  globalThis.routeMindBuffer = { finish, snapshot }
  const timer = setTimeout(() => finish(true), 10000)
  for (const name of events) video.addEventListener(name, cancel)
  // MSE players may append data without a native progress event.
  const poll = setInterval(check, 250)
  window.addEventListener('pagehide', cancel)
  video.pause()
  result.video.state = 'buffering'
  return result
}
