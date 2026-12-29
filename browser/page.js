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
    const session = { count: 0, schedule, stop }
    function schedule(image) {
      if (seen.has(image) || session.count + pending.size >= 12 || !retryAttribute(image) || !area(image)) return
      const src = image.currentSrc
      seen.add(image)
      pending.set(image, setTimeout(() => {
        pending.delete(image)
        const attr = retryAttribute(image)
        if (!attr || !image.isConnected || image.currentSrc !== src || !area(image)) return
        session.count++
        retry(image, attr)
        if (session.count === 12) stop()
      }, 750))
    }
    function onError(event) {
      if (event.target instanceof HTMLImageElement) schedule(event.target)
    }
    function stop() {
      if (globalThis.routeMindImages !== session) return
      delete globalThis.routeMindImages
      clearTimeout(expiry)
      for (const timer of pending.values()) clearTimeout(timer)
      pending.clear()
      document.removeEventListener('error', onError, true)
      window.removeEventListener('pagehide', stop)
    }
    globalThis.routeMindImages = session
    const expiry = setTimeout(stop, 60000)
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
    if (action === 'watch') watch.schedule(image)
    if (action === 'retry' && !watch && result.retried < 12) {
      retry(image, attr)
      result.retried++
    }
  }

  const active = globalThis.routeMindBuffer
  if (active) {
    if (action === 'resume') active.finish(true)
    else {
      result.video = { state: 'buffering' }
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
  const seconds = ahead()
  let state = 'ready'
  if (video.error) state = 'error'
  else if (video.ended || video.paused || video.seeking) state = 'paused'
  else if (!Number.isFinite(video.duration) || !video.currentSrc || video.srcObject) state = 'stream'
  else if (seconds >= 6 || video.duration - video.currentTime <= seconds + 0.25) state = 'enough'
  result.video = { state, seconds, height: video.videoHeight }
  if (action !== 'buffer' || state !== 'ready') return result

  // Keep the bounded wait in the tab so closing the popup cannot strand a paused video.
  const source = video.currentSrc
  const cancel = () => finish(false)
  let best = seconds, idleTicks = 0
  const sameMedia = () => video.isConnected && video.currentSrc === source &&
    !video.srcObject && Number.isFinite(video.duration)
  const check = () => {
    if (!sameMedia()) return cancel()
    const available = ahead()
    if (available > best) {
      best = available
      idleTicks = 0
    } else idleTicks++
    // Some players only fetch while playing. Don't hold them paused for the full timeout.
    if (idleTicks >= 8 || available >= Math.min(6, video.duration - video.currentTime - 0.1)) finish(true)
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
  globalThis.routeMindBuffer = { finish }
  const timer = setTimeout(() => finish(true), 10000)
  for (const name of events) video.addEventListener(name, cancel)
  // MSE players may append data without a native progress event.
  const poll = setInterval(check, 250)
  window.addEventListener('pagehide', cancel)
  video.pause()
  result.video.state = 'buffering'
  return result
}
