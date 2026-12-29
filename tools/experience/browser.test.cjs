const { test } = require('node:test')
const assert = require('node:assert/strict')
const vm = require('node:vm')
const fs = require('node:fs')
const path = require('node:path')
const read = name => fs.readFileSync(path.join(__dirname, '../../browser', name), 'utf8')
const inspect = new vm.Script(read('page.js') + '\ninspectPage(action)')
const rect = () => ({ left: 0, top: 0, right: 100, bottom: 80 })

function fixture(images = [], videos = []) {
  const timers = new Map()
  const timer = (fn, ms) => { timers.set(ms, fn); return ms }
  const ctx = vm.createContext({
    location: { protocol: 'https:', reload() { this.refreshed = true } },
    window: new EventTarget(), innerWidth: 640, innerHeight: 480,
    document: Object.assign(new EventTarget(), { images, querySelectorAll: () => videos }),
    HTMLImageElement: class {},
    performance: { getEntriesByType: () => [{ responseStart: 135 }], getEntriesByName: () => [{ startTime: 780 }] },
    setTimeout: timer, setInterval: timer, clearTimeout: id => timers.delete(id), clearInterval: id => timers.delete(id),
  })
  return { timers, ctx, run(action) { ctx.action = action; return inspect.runInContext(ctx) } }
}

function media() {
  return Object.assign(new EventTarget(), {
    isConnected: true, paused: false, currentSrc: 'blob:private', videoHeight: 1080, currentTime: 20, duration: 60,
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
    if (timers.has(750)) {
      const fire = timers.get(750)
      timers.delete(750)
      fire()
      run('watch')
      assert.equal(timers.has(750), false)
      run('stop')
    }
    assert.equal(attempts, mode === 'recover' ? 1 : 0)
    assert.equal(timers.size, 0)
    assert.equal(run('check').watching, false)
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
