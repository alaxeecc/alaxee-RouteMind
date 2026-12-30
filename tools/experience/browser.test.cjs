const { test } = require('node:test')
const assert = require('node:assert/strict')
const vm = require('node:vm')
const fs = require('node:fs')
const path = require('node:path')
const read = name => fs.readFileSync(path.join(__dirname, '../../browser', name), 'utf8')
const inspect = new vm.Script(read('page.js') + '\ninspectPage(action)')
const rect = () => ({ left: 0, top: 0, right: 100, bottom: 80, width: 100, height: 80 })

function fixture(images = [], videos = []) {
  const timers = new Map()
  let now = 0
  const timer = (fn, ms) => {
    assert.ok(!timers.has(ms), `unexpected duplicate timer at ${ms} ms`)
    timers.set(ms, () => { now += ms; fn() })
    return ms
  }
  const ctx = vm.createContext({
    location: { protocol: 'https:', reload() { this.refreshed = true } },
    window: new EventTarget(), navigator: { onLine: true }, innerWidth: 640, innerHeight: 480,
    document: Object.assign(new EventTarget(), { images, querySelectorAll: () => videos }),
    HTMLImageElement: class {},
    performance: { now: () => now, getEntriesByType: () => [{ responseStart: 135 }], getEntriesByName: () => [{ startTime: 780 }] },
    setTimeout: (fn, ms) => timer(() => { timers.delete(ms); fn() }, ms), setInterval: timer,
    clearTimeout: id => timers.delete(id), clearInterval: id => timers.delete(id),
  })
  return { timers, ctx, run(action) { ctx.action = action; return inspect.runInContext(ctx) } }
}

function media() {
  return Object.assign(new EventTarget(), {
    isConnected: true, paused: false, currentSrc: 'blob:private', videoHeight: 1080, currentTime: 20, duration: 60,
    playbackRate: 1,
    getBoundingClientRect: rect, buffered: { length: 2, start: i => [0, 24][i], end: i => [21, 48][i] },
    pause() { this.paused = true }, async play() { this.paused = false },
  })
}

test('manual activation only, no site permissions or persistent worker', () => {
  const manifest = JSON.parse(read('manifest.json'))
  assert.deepEqual(manifest.permissions.sort(), ['activeTab', 'scripting'])
  for (const key of ['host_permissions', 'background', 'content_scripts', 'optional_host_permissions']) assert.ok(!(key in manifest))
  assert.match(read(manifest.action.default_popup), /src="popup.js"/)
  const { run, ctx } = fixture()
  assert.equal(run('check').response, 135)
  assert.equal(run('check').paint, 780)
  assert.equal(ctx.location.refreshed, undefined)
  ctx.location.protocol = 'file:'
  assert.equal(run('reload'), null)
  assert.equal(ctx.location.refreshed, undefined)
  ctx.location.protocol = 'http:'
  run('reload')
  assert.equal(ctx.location.refreshed, true)
})

// Run the real popup against a disposable active tab. Simulate Chrome withholding the
// private Window object when the extension has no permission to inspect private tabs.
async function popupFixture(change = {}, report = {}) {
  const fields = Object.fromEntries([...read('popup.html').matchAll(/id="(\w+)"/g)]
    .map(([, id]) => [id, { textContent: '', disabled: true }]))
  const tab = { id: 7, active: true, incognito: false, status: 'loading', url: 'https://fixture.invalid/',
    pendingUrl: 'https://fixture.invalid/next', ...change }
  const opened = [], injections = []
  class HTMLAnchorElement {}
  const link = Object.assign(new HTMLAnchorElement(), {
    href: tab.pendingUrl, hasAttribute: name => name === 'href', getBoundingClientRect: rect,
  })
  const page = { HTMLAnchorElement, document: { activeElement: link }, innerHeight: 480, innerWidth: 640 }
  const chrome = {
    tabs: { query: async () => [tab], get: async id => id === tab.id ? tab : undefined },
    windows: { async create({ incognito, url }) { opened.push({ incognito, url }) } },
    scripting: { async executeScript({ target, func, args, injectImmediately }) {
      injections.push({ target, action: args[0], injectImmediately })
      if (func.name === 'inspectPage') return [{ documentId: 'doc', result: { loaded: 1, pending: 0, broken: 0, ...report } }]
      if (target.tabId !== tab.id || target.documentIds?.[0] !== 'doc') throw Error('wrong target')
      return [{ documentId: 'doc', result: vm.runInNewContext(`(${func})(url)`, { ...page, url: args[0] }) }]
    } },
  }
  const window = { close() { this.closed = true } }
  const tasks = new Map()
  await vm.runInNewContext(read('popup.js'), { chrome, URL, window, inspectPage() {},
    setTimeout(fn, delay) { tasks.set(delay, fn); return delay }, clearTimeout(id) { tasks.delete(id) },
    document: { getElementById: key => fields[key], querySelectorAll: () => Object.values(fields) } })
  return { fields, tab, opened, link, chrome, page, window, injections, tasks }
}

test('loading snapshots are bounded, stay in the same document and never reload', async () => {
  const { tasks, injections } = await popupFixture({ pendingUrl: undefined }, { loading: true })
  for (const delay of [1000, 2000, 4000]) {
    const callback = tasks.get(delay)
    tasks.delete(delay)
    await callback()
  }
  assert.equal(tasks.size, 0)
  assert.deepEqual(injections.map(x => x.action), ['check', 'refresh', 'refresh', 'refresh'])
  for (const { target } of injections.slice(1)) assert.deepEqual([...target.documentIds], ['doc'])
})

test('slow link checks neither block ordinary controls nor overwrite a newer inspection', async () => {
  for (const outcome of ['late', 'error']) {
    const { fields, chrome, tab, link, tasks, opened } = await popupFixture({}, { loading: true, retryable: 1, watching: false, offline: false })
    const get = chrome.tabs.get
    const gate = Promise.withResolvers()
    let calls = 0
    chrome.tabs.get = async id => ++calls === 2 ? gate.promise : get(id)
    const old = fields.check.onclick()
    await new Promise(resolve => setImmediate(resolve))
    assert.equal(calls, 2)
    assert.equal(fields.pending.hidden, true)
    for (const key of ['check', 'watch', 'retry', 'reload']) assert.equal(fields[key].disabled, false)
    assert.deepEqual([...tasks.keys()], [1000])
    const previous = { ...tab }
    link.href = tab.pendingUrl = 'https://fixture.invalid/other'
    await fields.check.onclick()
    assert.equal(fields.destination.textContent, tab.pendingUrl)
    if (outcome === 'late') gate.resolve(previous)
    else gate.reject(Error('stale'))
    await old
    assert.equal(fields.destination.textContent, tab.pendingUrl)
    assert.equal(fields.private.disabled, false)
    assert.deepEqual([...tasks.keys()], [1000])
    assert.deepEqual(opened, [])
  }
})

test('inspect loading documents immediately and bind actions to that document', async () => {
  const { fields, injections } = await popupFixture()
  assert.equal(injections.length, 2)
  await fields.watch.onclick()
  assert.ok(injections.every(item => item.injectImmediately === true))
  assert.equal(injections[2].action, 'watch')
  assert.deepEqual([...injections[2].target.documentIds], ['doc'])
})

test('pending navigation recovery opens one confirmed link only on a user click', async () => {
  const { fields, tab, opened, window } = await popupFixture()
  assert.equal(fields.pending.hidden, false)
  assert.equal(fields.private.disabled, false)
  assert.equal(fields.destination.textContent, tab.pendingUrl)
  assert.deepEqual(opened, [])
  const action = fields.private.onclick()
  assert.equal(fields.private.disabled, true)
  assert.equal(fields.private.onclick, null)
  await action
  assert.deepEqual(opened, [{ url: 'https://fixture.invalid/next', incognito: true }])
  assert.ok(window.closed)
  assert.equal(fields.destination.textContent, '')
})

test('never offer credentials, cross-origin, query, fragment, private or inactive navigations', async () => {
  const site = 'https://fixture.invalid/'
  for (const change of [
    { active: false }, { incognito: true }, { status: 'complete' }, { pendingUrl: undefined }, { url: undefined },
    { url: 'https://name@fixture.invalid/' }, { url: 'http://fixture.invalid/', pendingUrl: 'http://fixture.invalid/next' },
    ...['about:blank', 'javascript:void(0)', 'invalid', 'https://fixture.invalid.other/next',
      'https://name@fixture.invalid/next', 'https://fixture.invalid:8443/next', site, site + 'next?',
      site + 'next#', site + 'next?private', site + 'next#secret', site + 'a'.repeat(180)].map(pendingUrl => ({ pendingUrl })),
  ]) {
    const { fields, opened } = await popupFixture(change)
    assert.equal(fields.pending.hidden, true)
    assert.equal(fields.private.disabled, true)
    assert.equal(fields.destination.textContent, '')
    assert.equal(fields.reload.disabled, false)
    assert.deepEqual(opened, [])
  }
})

test('recheck document, tab and visible focused link before opening, with no normal-window fallback', async () => {
  for (const mutate of [
    ({ tab }) => { tab.pendingUrl += '-other' }, ({ tab }) => { tab.status = 'complete' },
    ({ tab }) => { tab.active = false }, ({ link }) => { link.href += '-other' },
    ({ link }) => { link.hasAttribute = () => true }, ({ link }) => { link.target = '_blank' },
    ({ link }) => { link.checkVisibility = () => false }, ({ link }) => { link.getBoundingClientRect = () => ({ ...rect(), top: 500 }) },
    ({ page }) => { page.document.activeElement = {} },
    ({ chrome }) => { chrome.scripting.executeScript = async () => [{ documentId: 'different', result: true }] },
    ({ chrome }) => { chrome.scripting.executeScript = async () => { throw Error('gone') } },
    ({ chrome, tab }) => { chrome.scripting.executeScript = async () => {
      tab.pendingUrl = undefined
      return [{ documentId: 'doc', result: true }]
    } },
    ({ chrome, opened }) => { chrome.windows.create = async opts => {
      if (opts.incognito) throw Error('unavailable')
      opened.push(opts)
    } },
  ]) {
    const state = await popupFixture()
    mutate(state)
    await state.fields.private.onclick()
    assert.deepEqual(state.opened, [])
    assert.equal(state.fields.pending.hidden, true)
    assert.equal(state.fields.check.disabled, false)
    assert.ok(!state.window.closed)
    assert.match(state.fields.message.textContent, /变化|无法/)
  }
})

test('only visible failed HTTP images are retried, preserving original attributes and limiting work', () => {
  const writes = []
  const image = {
    getBoundingClientRect: rect, currentSrc: 'https://fixture.invalid/x?private', complete: true, naturalWidth: 0,
    hasAttribute: k => k === 'src', getAttribute: () => '/x?private', setAttribute: (...args) => writes.push(args),
  }
  const { run } = fixture([{ ...image, naturalWidth: 10 }, { ...image, complete: false },
    { ...image, currentSrc: 'data:image/png,x' }, { ...image, checkVisibility: () => false },
    { ...image, getBoundingClientRect: () => ({ ...rect(), top: 490, bottom: 500 }) },
    ...Array.from({ length: 14 }, () => ({ ...image }))])
  const result = run('check')
  assert.deepEqual([result.loaded, result.pending, result.broken, result.retryable], [1, 1, 15, 14])
  assert.equal(writes.length, 0)
  assert.doesNotMatch(JSON.stringify(result), /private/)
  assert.equal(run('retry').retried, 12)
  assert.deepEqual(writes, Array.from({ length: 12 }, () => ['src', '/x?private']))
})

test('temporary image recovery retries once, cancels on navigation, stop, expiry or changed content', () => {
  for (const mode of ['recover', 'pagehide', 'stop', 'expire', 'changed', 'removed', 'loaded', 'hidden']) {
    let attempts = 0
    const image = {
      getBoundingClientRect: rect, currentSrc: 'https://fixture.invalid/one', isConnected: true,
      complete: true, naturalWidth: 0, hasAttribute: k => k === 'src', getAttribute: () => '/one',
      setAttribute() { attempts++ },
    }
    const { run, ctx, timers } = fixture([image])
    assert.equal(run('watch').watching, true)
    assert.equal(run('retry').retried, 0)
    if (mode === 'pagehide') ctx.window.dispatchEvent(new Event('pagehide'))
    if (mode === 'stop') run('stop')
    if (mode === 'expire') timers.get(60000)()
    if (mode === 'changed') image.currentSrc += '?new'
    if (mode === 'removed') image.isConnected = false
    if (mode === 'loaded') image.naturalWidth = 20
    if (mode === 'hidden') image.checkVisibility = () => false
    if (timers.has(100)) {
      timers.get(100)()
      run('watch')
      assert.equal(timers.has(100), false)
      run('stop')
    }
    assert.equal(attempts, mode === 'recover' ? 1 : 0)
    assert.equal(timers.size, 0)
    assert.equal(run('check').watching, false)
  }
})

function failedGallery(count) {
  const attempts = []
  const images = Array.from({ length: count }, (_, index) => ({
    getBoundingClientRect: () => ({ ...rect(), right: 100 + index }),
    currentSrc: `https://fixture.invalid/${index}`, isConnected: true, complete: true, naturalWidth: 0,
    hasAttribute: k => k === 'src', getAttribute: () => `/${index}`, setAttribute() { attempts.push(index) },
  }))
  return { ...fixture(images), attempts, images }
}

test('rank the entire viewport before spending the budget and read layout once before writes', () => {
  for (const action of ['retry', 'watch']) {
    const { images, attempts, run, timers } = failedGallery(15)
    let reads = 0
    for (const image of images) {
      const measure = image.getBoundingClientRect
      image.getBoundingClientRect = () => { reads++; assert.equal(attempts.length, 0); return measure() }
    }
    assert.equal(run(action).retryable, 15)
    assert.equal(reads, 15)
    if (action === 'watch') timers.get(100)()
    assert.deepEqual(attempts, Array.from({ length: action === 'watch' ? 2 : 12 }, (_, i) => 14 - i))
  }
  const { run, ctx, attempts } = failedGallery(3)
  ctx.document.hidden = true
  assert.equal(run('retry').retried, 0)
  assert.deepEqual(attempts, [])
})

test('offline and hidden documents keep the image budget until visible and online', () => {
  const { ctx, timers, run, attempts, images } = failedGallery(6)
  ctx.navigator.onLine = false
  assert.equal(run('watch').queued, 6)
  assert.deepEqual([...timers.keys()], [60000])
  ctx.navigator.onLine = true
  ctx.window.dispatchEvent(new Event('online'))
  ctx.document.hidden = true
  ctx.document.dispatchEvent(new Event('visibilitychange'))
  assert.deepEqual([...timers.keys()], [60000])
  ctx.document.hidden = false
  ctx.document.dispatchEvent(new Event('visibilitychange'))
  images[5].naturalWidth = 90
  images[3].currentSrc += '?replaced'
  timers.get(150)()
  assert.deepEqual(attempts, [4, 2])
  ctx.navigator.onLine = false
  ctx.window.dispatchEvent(new Event('offline'))
  assert.deepEqual([...timers.keys()], [60000])
  assert.equal(run('check').automatic, 2)
  ctx.navigator.onLine = true
  ctx.window.dispatchEvent(new Event('online'))
  timers.get(150)()
  assert.deepEqual(attempts, [4, 2, 1, 0])
  assert.equal(run('check').queued, 0)
  run('stop')
  ctx.window.dispatchEvent(new Event('online'))
  assert.equal(timers.size, 0)
})

test('refill a single free slot without expanding beside a slow image', () => {
  const { ctx, timers, run, images, attempts } = failedGallery(6)
  run('watch')
  timers.get(100)()
  images[5].complete = false
  for (const i of [4, 3]) {
    images[i].naturalWidth = 16
    ctx.document.dispatchEvent(Object.defineProperty(new Event('load'), 'target', { value: images[i] }))
    timers.get(50)()
    assert.equal(attempts.at(-1), i - 1)
    assert.equal(timers.has(50), false)
  }
  assert.deepEqual(attempts, [5, 4, 3, 2])
  run('stop')
})

test('a late error cancels a fast refill even if the user checks again or goes offline', () => {
  const { ctx, timers, run, images, attempts } = failedGallery(6)
  const emit = (type, image) => ctx.document.dispatchEvent(Object.defineProperty(new Event(type), 'target', { value: image }))
  run('watch')
  timers.get(100)()
  images[5].naturalWidth = 24
  emit('load', images[5])
  assert.ok(timers.has(50))
  emit('error', images[4])
  assert.equal(timers.has(50), false)
  ctx.navigator.onLine = false
  ctx.window.dispatchEvent(new Event('offline'))
  ctx.navigator.onLine = true
  ctx.window.dispatchEvent(new Event('online'))
  run('watch')
  assert.deepEqual([...timers.keys()], [60000, 750])
  timers.get(750)()
  assert.deepEqual(attempts, [5, 4, 3, 2])
  run('stop')
})

test('advance the next image batch without postponing an earlier refill', () => {
  const { ctx, timers, run, images, attempts } = failedGallery(5)
  const loaded = image => {
    image.naturalWidth = 16
    ctx.document.dispatchEvent(Object.defineProperty(new Event('load'), 'target', { value: image }))
  }
  run('watch')
  timers.get(100)()
  loaded(images[4])
  const wake = timers.get(50)
  loaded(images[4])
  loaded(images[3])
  assert.equal(timers.get(50), wake)
  assert.equal(timers.has(750), false)
  timers.get(50)()
  assert.deepEqual(attempts, [4, 3, 2, 1])
  run('stop')
  loaded(images[2])
  loaded(images[1])
  assert.equal(timers.size, 0)
})

test('expand only after success, then stop refilling on a new failure or outage', () => {
  for (const mode of ['error', 'offline', 'hidden']) {
    const { ctx, timers, run, images, attempts } = failedGallery(10)
    const emit = (type, image) => ctx.document.dispatchEvent(Object.defineProperty(new Event(type), 'target', { value: image }))
    run('watch')
    timers.get(100)()
    for (const i of [9, 8]) {
      images[i].naturalWidth = 24
      emit('load', images[i])
    }
    timers.get(50)()
    images[7].complete = images[6].complete = false
    timers.get(50)()
    images[5].complete = images[4].complete = false
    timers.get(750)()
    assert.deepEqual(attempts, [9, 8, 7, 6, 5, 4])
    if (mode === 'error') {
      images[7].complete = true
      emit('error', images[7])
    } else if (mode === 'offline') {
      ctx.navigator.onLine = false
      ctx.window.dispatchEvent(new Event('offline'))
      ctx.navigator.onLine = true
      ctx.window.dispatchEvent(new Event('online'))
    } else {
      ctx.document.hidden = true
      ctx.document.dispatchEvent(new Event('visibilitychange'))
      ctx.document.hidden = false
      ctx.document.dispatchEvent(new Event('visibilitychange'))
    }
    images[7].complete = images[6].complete = true
    for (const i of [7, 6]) {
      images[i].naturalWidth = 24
      emit('load', images[i])
    }
    timers.get(mode === 'error' ? 750 : 150)()
    assert.equal(attempts.length, 6)
    images[5].complete = images[4].complete = true
    timers.get(750)()
    assert.deepEqual(attempts, [9, 8, 7, 6, 5, 4, 3, 2])
    assert.equal(timers.has(50), false)
    run('stop')
    assert.equal(timers.size, 0)
  }
})

test('slow retries retain their slots, failures and missing events release them without a burst', () => {
  for (const mode of ['error', 'both-fail', 'removed', 'changed', 'silent']) {
    const { ctx, timers, run, images, attempts } = failedGallery(6)
    const emit = (type, image) => ctx.document.dispatchEvent(Object.defineProperty(new Event(type), 'target', { value: image }))
    run('watch')
    timers.get(100)()
    const [first, second] = [images[5], images[4]]
    first.complete = second.complete = false
    timers.get(750)()
    assert.deepEqual(attempts, [5, 4])
    if (mode === 'removed') first.isConnected = false
    if (mode === 'changed') first.currentSrc += '?different'
    if (mode === 'silent') first.complete = true
    if (mode === 'error' || mode === 'both-fail') {
      first.complete = second.complete = true
      emit('error', first)
      if (mode === 'error') second.naturalWidth = 90
      emit(mode === 'error' ? 'load' : 'error', second)
    }
    assert.equal(timers.has(50), false)
    timers.get(750)()
    assert.deepEqual(attempts, second.complete ? [5, 4, 3, 2] : [5, 4, 3])
    run('stop')
    assert.equal(timers.size, 0)
  }
})

test('pause scheduling mid-batch without losing active slots; cancel on stop, pagehide or expiry', () => {
  for (const exit of ['stop', 'pagehide', 'expire']) {
    const { ctx, timers, run, images, attempts } = failedGallery(5)
    run('watch')
    timers.get(100)()
    images[4].complete = images[3].complete = false
    ctx.document.hidden = true
    ctx.document.dispatchEvent(new Event('visibilitychange'))
    assert.deepEqual([...timers.keys()], [60000])
    ctx.document.hidden = false
    ctx.document.dispatchEvent(new Event('visibilitychange'))
    timers.get(150)()
    assert.deepEqual(attempts, [4, 3])
    const late = timers.get(750)
    if (exit === 'stop') run('stop')
    if (exit === 'pagehide') ctx.window.dispatchEvent(new Event('pagehide'))
    if (exit === 'expire') timers.get(60000)()
    assert.equal(timers.size, 0)
    images[4].complete = images[3].complete = true
    late()
    assert.deepEqual(attempts, [4, 3])
    assert.equal(timers.size, 0)
  }
})

test('image retries and video buffering coexist and release timers independently', () => {
  const { ctx, timers, run, images } = failedGallery(4)
  const v = media()
  ctx.document.querySelectorAll = () => [v]
  run('watch')
  run('buffer')
  timers.get(100)()
  images[2].complete = images[3].complete = false
  timers.get(250)()
  assert.equal(run('refresh').video.state, 'buffering')
  run('stop')
  assert.deepEqual([...timers.keys()], [10000, 250])
  run('resume')
  assert.equal(v.paused, false)
  assert.equal(timers.size, 0)
})

test('bound a burst of automatic retries and clean up at twelve or offline expiry', () => {
  const { ctx, timers, run, attempts } = failedGallery(15)
  assert.equal(run('watch').queued, 12)
  for (let batch = 1; batch <= 6; batch++) {
    timers.get(batch === 1 ? 100 : 750)()
    assert.equal(attempts.length, 2 * batch)
    assert.equal(new Set(attempts).size, attempts.length)
  }
  assert.equal(run('check').watching, false)
  assert.equal(timers.size, 0)
  ctx.navigator.onLine = false
  assert.equal(run('retry').retried, 0)
  run('watch')
  timers.get(60000)()
  ctx.navigator.onLine = true
  ctx.window.dispatchEvent(new Event('online'))
  assert.equal(timers.size, 0)
  assert.equal(attempts.length, 12)
})

test('use contiguous viewing time at the current speed, including changes and the last segment', () => {
  const v = media()
  let end = 26
  v.buffered = { length: 1, start: () => 0, end: () => end }
  const { run, timers } = fixture([], [v])
  v.playbackRate = 2
  assert.equal(run('check').video.playable, 3)
  assert.equal(run('buffer').video.state, 'buffering')
  end = 28
  timers.get(250)()
  assert.equal(v.paused, true)
  assert.equal(run('refresh').video.playable, 4)
  v.playbackRate = 1.25
  timers.get(250)()
  assert.equal(v.paused, false)
  v.playbackRate = 0.5
  end = 23
  assert.equal(run('buffer').video.state, 'enough')
  v.playbackRate = 2
  v.duration = 24
  run('buffer')
  end = 24
  timers.get(250)()
  assert.equal(v.paused, false)
  assert.equal(timers.size, 0)
  for (const rate of [0, -1, NaN, Infinity]) {
    v.playbackRate = rate
    end = 20.5
    assert.equal(run('buffer').video.state, 'paused')
    assert.equal(v.paused, false)
  }
})

test('popup shows effective viewing time and permits immediate resume', async () => {
  const video = { state: 'buffering', height: 1080, seconds: 7, playable: 3.5 }
  const { fields, injections } = await popupFixture({ pendingUrl: undefined }, { video })
  assert.match(fields.video.textContent, /可播 3.5 秒/)
  assert.equal(fields.buffer.disabled, false)
  await fields.buffer.onclick()
  assert.equal(injections.at(-1).action, 'resume')
})

test('allow a slow segment only for a growing, nearly exhausted buffer, with a bounded exit', () => {
  for (const mode of ['arrives', 'stalled', 'no-growth', 'user-play']) {
    const v = media()
    const { run, timers } = fixture([], [v])
    run('buffer')
    const tick = timers.get(250)
    if (mode !== 'no-growth') {
      v.buffered.end = () => 21.5
      tick()
    }
    for (let i = 0; i < 8; i++) tick()
    if (mode === 'no-growth') {
      assert.equal(v.paused, false)
      continue
    }
    assert.equal(v.paused, true)
    if (mode === 'arrives') v.buffered.end = () => 26
    if (mode === 'user-play') v.dispatchEvent(new Event('play'))
    for (let i = 0; i < 8 && timers.has(250); i++) tick()
    assert.equal(v.paused, mode === 'user-play')
    assert.equal(timers.size, 0)
  }
})

test('credit playable time toward the slow-segment allowance at the current rate', () => {
  // Idle ticks after the first poll. A tenth of a second alone no longer resets the clock.
  for (const [rate, growth, idleTicks] of [[1, 0.1, 7], [1, 0.5, 10], [2, 0.5, 13], [0.5, 0.5, 5]]) {
    const v = media()
    const { run, timers } = fixture([], [v])
    run('buffer')
    v.buffered.end = () => 21 + growth
    v.playbackRate = rate
    const tick = timers.get(250)
    tick()
    for (let i = 1; i < idleTicks; i++) tick()
    assert.equal(v.paused, true)
    tick()
    assert.equal(v.paused, false)
    assert.equal(timers.size, 0)
  }
})

test('resume sooner with a steady reserve, without treating a transient rate change as growth', () => {
  for (const [seconds, rate, ticks] of [[3, 1, 5], [4, 1, 3], [8, 2, 3], [4, 2, 8]]) {
    const v = media()
    v.playbackRate = rate
    v.buffered = { length: 1, start: () => 0, end: () => v.currentTime + seconds }
    const { run, timers } = fixture([], [v])
    run('buffer')
    for (let i = 1; i <= ticks; i++) {
      if (ticks === 8) v.playbackRate = i === 5 ? 1 : rate
      timers.get(250)()
      assert.equal(v.paused, i < ticks)
    }
    assert.equal(timers.size, 0)
  }
})

test('tiny appends add up to progress but cannot indefinitely postpone playback', () => {
  for (const increment of [0.01, 0.05]) {
    const v = media()
    const { run, timers } = fixture([], [v])
    run('buffer')
    for (let i = 1; i <= 8; i++) {
      v.buffered.end = () => 21 + i * increment
      timers.get(250)()
    }
    assert.equal(v.paused, increment === 0.05)
    for (let i = 0; i < 16 && timers.has(250); i++) timers.get(250)()
    assert.equal(v.paused, false)
    assert.equal(timers.size, 0)
  }
})

test('resume on stalled buffering, reset the wait on progress and reject changed streams', () => {
  for (const mode of ['idle', 'progress', 'live', 'object']) {
    const v = media()
    const { run, timers } = fixture([], [v])
    run('buffer')
    const tick = timers.get(250)
    for (let i = 0; i < 7; i++) tick()
    assert.equal(v.paused, true)
    if (mode === 'progress') v.buffered.end = () => 23
    if (mode === 'live') v.duration = Infinity
    if (mode === 'object') v.srcObject = {}
    tick()
    if (mode === 'progress') {
      assert.equal(v.paused, true)
      for (let i = 0; i < 8; i++) tick()
    }
    assert.equal(v.paused, ['live', 'object'].includes(mode))
    assert.equal(timers.size, 0)
  }
})

test('video measures contiguous data, resumes on threshold, timeout or request, and releases timers', () => {
  for (const mode of ['threshold', 'timeout', 'resume']) {
    const v = media()
    const { run, timers } = fixture([], [v])
    assert.equal(run('check').video.seconds, 1)
    assert.equal(run('buffer').video.state, 'buffering')
    assert.equal(v.paused, true)
    assert.equal(run('buffer').video.state, 'buffering')
    assert.equal(timers.size, 2)
    if (mode === 'threshold') {
      timers.get(250)()
      assert.equal(v.paused, true)
      v.buffered.end = () => 27
      timers.get(250)()
    } else if (mode === 'timeout') timers.get(10000)()
    else run('resume')
    assert.equal(v.paused, false)
    assert.equal(timers.size, 0)
  }
})

test('never start paused or live media, replay after a seek, or control a replacement source', () => {
  for (const change of [{ paused: true }, { duration: Infinity }, { duration: NaN }, { error: {} },
    { srcObject: {} }, { ended: true }, { seeking: true }, { duration: 21 }, { currentTime: 5 }]) {
    const v = Object.assign(media(), change)
    const { run, timers } = fixture([], [v])
    assert.notEqual(run('buffer').video.state, 'buffering')
    assert.equal(timers.size, 0)
  }
  for (const event of ['play', 'seeking', 'emptied', 'ended', 'error', 'loadstart', 'pagehide', 'replace']) {
    const v = media()
    const { run, timers, ctx } = fixture([], [v])
    run('buffer')
    const late = timers.get(10000)
    if (event === 'replace') { v.currentSrc = 'blob:other'; timers.get(250)() }
    else (event === 'pagehide' ? ctx.window : v).dispatchEvent(new Event(event))
    late()
    assert.equal(v.paused, true)
    assert.equal(timers.size, 0)
  }
})
