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

async function observeImages(page, defer) {
  const counts = { held: 0, released: 0, unmatched: 0, errors: 0 }
  let active = true
  page.on('framenavigated', frame => {
    if (frame === page.mainFrame() && frame.url() !== home) active = false
  })
  page.on('close', () => { active = false })
  await page.route('**/*', async route => {
    const request = route.request()
    if (active && request.resourceType() === 'image' && request.url().startsWith(home)) {
      const visible = () => page.evaluate(inView, request.url())
      try {
        // Speculative requests can precede insertion of their elements.
        let seen = await visible()
        if (seen === null && active) {
          await wait(120)
          if (active) seen = await visible()
        }
        if (active && seen === null) counts.unmatched++
        if (active && defer && seen === false) {
          counts.held++
          while (active && seen === false) {
            await wait(120)
            if (active) seen = await visible()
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
  }))
  return { ...counts, images, loaded, pending, broken, ...totals }
}

module.exports = { observeImages, imageCounts }
