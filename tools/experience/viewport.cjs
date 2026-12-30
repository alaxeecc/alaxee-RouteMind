// Isolated public home only. Both arms install a route, so neither uses HTTP cache.
const { setTimeout: wait } = require('node:timers/promises')
const home = 'https://huggingface.co/'

// Serialized into the main document. One visible use of a shared source wins.
function inView(url) {
  if (location.href !== 'https://huggingface.co/') return null
  const images = [...document.images].filter(im => (im.currentSrc || im.src) === url)
  if (!images.length) return null
  return images.some(im => {
    const r = im.getBoundingClientRect()
    // Allow an image at the viewport edge even before it has intrinsic dimensions.
    return im.checkVisibility() && r.top < innerHeight && r.left < innerWidth && r.bottom >= 0 && r.right >= 0
  })
}

async function observeImages(page, defer, release) {
  const counts = { held: 0, released: 0, unmatched: 0, errors: 0 }
  if (release) counts.releasedAtLimit = 0
  let active = true
  page.on('framenavigated', frame => {
    if (frame === page.mainFrame() && frame.url() !== home) active = false
  })
  page.on('close', () => { active = false })
  await page.route('**/*', async route => {
    const request = route.request()
    if (active && request.resourceType() === 'image' && request.url().startsWith(home) && !release?.()) {
      const visible = () => page.evaluate(inView, request.url())
      try {
        // Speculative requests can precede insertion of their elements.
        let seen = await visible()
        if (seen === null && active) {
          await wait(120)
          if (active) seen = await visible()
        }
        if (active && seen === null) counts.unmatched++
        if (active && defer && seen === false && !release?.()) {
          counts.held++
          while (active && seen === false) {
            await wait(120)
            if (!active) break
            if (release?.()) {
              counts.releasedAtLimit++
              break
            }
            seen = await visible()
          }
          if (active && seen === true) counts.released++
        }
      } catch {
        // Failed inspection must never block an otherwise usable image.
        if (active) counts.errors++
      }
    }
    await route.fallback()
  })
  return counts
}

async function imageCounts(page, counts) {
  const { images, loaded, pending, broken } = await page.evaluate(require('./web.cjs').snapshot)
  const totals = await page.evaluate(() => ({
    allImages: document.images.length,
    allLoaded: [...document.images].filter(im => im.complete && im.naturalWidth > 0).length,
    complete: document.readyState === 'complete',
    scrolled: scrollY > 0,
  }))
  return { ...counts, images, loaded, pending, broken, ...totals }
}

// Keep the original eight-second visit. Sample at fixed times even if the page
// cannot scroll yet, and record empty viewports separately from loaded images.
const releaseMs = 5600
async function scrollHome(page, counts, elapsed, shots) {
  const until = ms => wait(Math.max(0, ms - elapsed()))
  await until(3000)
  for (const [index, step] of [1, 2, 3, 4, 0].entries()) {
    await page.evaluate(n => scrollTo({
      top: n * (document.documentElement.scrollHeight - innerHeight) / 4, behavior: 'instant',
    }), step)
    await until(3800 + 900 * index)
    const view = await imageCounts(page, counts)
    shots.push({ step, atMs: Math.round(elapsed()), ...view })
  }
}

module.exports = { observeImages, imageCounts, scrollHome, releaseMs }
