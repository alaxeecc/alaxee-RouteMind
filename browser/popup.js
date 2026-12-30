const byId = id => document.getElementById(id)
const time = ms => ms ? `${(ms / 1000).toFixed(2)} 秒` : '未测得'
let tabId, documentId, timer, pendingUrl, buffering = false, generation = 0

// Only offer the exact HTTPS link the browser is still trying to open in this tab.
function pendingLink(tab) {
  if (!tab?.active || tab.incognito !== false || tab.status !== 'loading' || !tab.pendingUrl) return
  try {
    const current = new URL(tab.url)
    const next = new URL(tab.pendingUrl)
    if (next.protocol !== 'https:' || next.origin !== current.origin || next.port ||
        current.username || current.password || next.username || next.password ||
        next.pathname === current.pathname || next.href !== next.origin + next.pathname ||
        next.href.length > 180) return
    return next.href
  } catch { return }
}

// Serialized into the inspected main document. No page content leaves the tab.
function focusedLink(url) {
  const a = document.activeElement
  if (!(a instanceof HTMLAnchorElement) || !a.hasAttribute('href') || a.href !== url ||
      a.hasAttribute('download') || (a.target && a.target !== '_self') ||
      (a.checkVisibility && !a.checkVisibility({ visibilityProperty: true, opacityProperty: true }))) return false
  const r = a.getBoundingClientRect()
  return r.width > 0 && r.height > 0 && r.bottom > 0 && r.right > 0 && r.top < innerHeight && r.left < innerWidth
}

async function stillPending(tabId, documentId, url) {
  if (!documentId || pendingLink(await chrome.tabs.get(tabId)) !== url) return false
  const [frame] = await chrome.scripting.executeScript({
    target: { tabId, documentIds: [documentId] }, injectImmediately: true, func: focusedLink, args: [url],
  })
  return frame?.documentId === documentId && frame.result === true && pendingLink(await chrome.tabs.get(tabId)) === url
}

function hidePending() {
  byId('pending').hidden = true
  byId('destination').textContent = ''
  byId('private').onclick = null
  byId('private').disabled = true
}

async function offerPrivate(tabId, documentId, url, request) {
  if (!url || !chrome.windows?.create || !await stillPending(tabId, documentId, url) || request !== generation) return
  byId('message').textContent = '正常刷新只会重载原页。请先核对要打开的链接。'
  byId('destination').textContent = url
  byId('pending').hidden = false
  byId('private').disabled = false
  byId('private').onclick = async () => {
    clearTimeout(timer)
    hidePending()
    for (const button of document.querySelectorAll('button')) button.disabled = true
    try {
      if (!await stillPending(tabId, documentId, url)) {
        byId('message').textContent = '跳转或链接已变化，未打开新窗口。请重新检查。'
        return
      }
      // Without InPrivate access Edge can open the window but return no Window object.
      await chrome.windows.create({ incognito: true, url })
      window.close()
    } catch {
      byId('message').textContent = '无法确认链接或打开隐私窗口。请检查原标签页。'
    } finally {
      byId('check').disabled = false
    }
  }
}

function render(data) {
  byId('timing').textContent = `首字节 ${time(data.response)} · 首次显示内容 ${time(data.paint)}`
  const { loaded, pending, broken, video } = data
  byId('images').textContent = loaded + pending + broken
    ? `已加载 ${loaded} · 等待 ${pending} · 失败 ${broken}` : '当前视口没有可检查的图片。'
  byId('retry').disabled = !data.retryable || data.watching || data.offline
  byId('watch').disabled = false
  byId('watch').textContent = data.watching ? `停止自动重试（已试 ${data.automatic} 张，排队 ${data.queued} 张）` : '自动重试 1 分钟'
  byId('watch').onclick = () => run(data.watching ? 'stop' : 'watch')
  byId('reload').disabled = false
  buffering = video?.state === 'buffering'
  byId('buffer').textContent = buffering ? '立即续播' : '先缓冲再续播'
  byId('buffer').disabled = !buffering && video?.state !== 'ready'
  const hints = {
    paused: '请先播放视频。', stream: '直播或未知时长，保留播放器控制。',
    error: '播放出错，请在播放器内重试。', enough: '缓冲充足，无需暂停。',
    ready: '目标为可播 6 秒，停止加载时提前续播。',
    buffering: '正在缓冲，最多等待 10 秒。',
  }
  const available = video?.playable == null ? '' : `当前倍速可播 ${video.playable.toFixed(1)} 秒。`
  byId('video').textContent = !video ? '当前视口没有可检查的视频。'
    : `${video.height ? video.height + 'p · ' : ''}${available}${hints[video.state]}`
  byId('message').textContent = data.retried ? `已重试 ${data.retried} 张，正在复查…`
    : data.offline ? (data.watching ? '当前离线。1 分钟内恢复联网后继续重试可见图片。' : '当前离线。可开启自动重试，等待网络恢复。')
    : data.watching ? '优先重试可见的大图，每批最多 2 张，共 12 张。关闭弹窗后继续。'
    : broken ? '只重试失败的网络图片，每次最多 12 张。'
    : video?.state === 'ready' && video.height > 720 ? '若仍反复卡顿，可在播放器中临时试用 720p。'
    : '正常刷新会重新加载当前页，请先保存编辑内容。'
}

async function run(action, loadingChecks = 0) {
  clearTimeout(timer)
  const request = ++generation
  hidePending()
  for (const button of document.querySelectorAll('button')) button.disabled = true
  try {
    if (action === 'check') {
      const [tab] = await chrome.tabs.query({ active: true, currentWindow: true })
      if (request !== generation) return
      tabId = tab.id
      pendingUrl = pendingLink(tab)
    }
    // Bind actions to the inspected document, even if the tab navigated since the popup opened.
    const target = documentId && action !== 'check' ? { tabId, documentIds: [documentId] } : { tabId }
    // Don't wait for document_idle behind slow resources. Recheck the same document as it fills in.
    const [frame] = await chrome.scripting.executeScript({ target, injectImmediately: true, func: inspectPage, args: [action] })
    if (request !== generation) return
    if (!frame?.result) throw Error('unsupported')
    documentId = frame.documentId
    if (action === 'reload') {
      window.close()
      return
    }
    render(frame.result)
    if (frame.result.retried || buffering || frame.result.watching) {
      timer = setTimeout(() => run('refresh'), buffering || frame.result.retried || action === 'watch' ? 1000 : 3000)
    } else if (frame.result.loading && loadingChecks < 3) {
      timer = setTimeout(() => run('refresh', loadingChecks + 1), 1000 * 2 ** loadingChecks)
    }
    // Let finally enable rechecks immediately while the optional link is still being verified.
    return offerPrivate(tabId, documentId, pendingUrl, request).catch(() => {
      if (request === generation) hidePending()
    })
  } catch {
    if (request !== generation) return
    byId('timing').textContent = '无法检查此页。'
    byId('images').textContent = byId('video').textContent = '—'
    byId('message').textContent = '请在普通 HTTP 或 HTTPS 网页重新打开助手。'
  } finally {
    if (request === generation) byId('check').disabled = false
  }
}
byId('check').onclick = () => run('check')
byId('reload').onclick = () => run('reload')
byId('retry').onclick = () => run('retry')
byId('buffer').onclick = () => run(buffering ? 'resume' : 'buffer')
run('check')
