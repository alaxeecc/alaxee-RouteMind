const byId = id => document.getElementById(id)
const time = ms => ms ? `${(ms / 1000).toFixed(2)} 秒` : '未测得'
let tabId, documentId, timer, buffering = false

function render(data) {
  byId('timing').textContent = `首字节 ${time(data.response)} · 首次显示内容 ${time(data.paint)}`
  const { loaded, pending, broken, video } = data
  byId('images').textContent = loaded + pending + broken
    ? `已加载 ${loaded} · 等待 ${pending} · 失败 ${broken}` : '当前视口没有可检查的图片。'
  byId('retry').disabled = !data.retryable
  byId('reload').disabled = false
  buffering = video?.state === 'buffering'
  byId('buffer').textContent = buffering ? '立即续播' : '先缓冲再续播'
  byId('buffer').disabled = !buffering && video?.state !== 'ready'
  const hints = {
    paused: '请先播放视频。', stream: '直播或未知时长，保留播放器控制。',
    error: '播放出错，请在播放器内重试。', enough: '缓冲充足，无需暂停。',
    ready: '点击后暂停，缓冲至 6 秒或等满 10 秒后尝试续播。',
  }
  byId('video').textContent = !video ? '当前视口没有可检查的视频。'
    : buffering ? '正在缓冲，最多等待 10 秒。'
    : `${video.height ? video.height + 'p · ' : ''}已缓冲 ${video.seconds.toFixed(1)} 秒。${hints[video.state]}`
  byId('message').textContent = data.retried ? `已重试 ${data.retried} 张，正在复查…`
    : broken ? '只重试失败的网络图片，每次最多 12 张。'
    : video?.state === 'ready' && video.height > 720 ? '若仍反复卡顿，可在播放器中临时试用 720p。'
    : '正常刷新会重新加载当前页，请先保存编辑内容。'
}

async function run(action) {
  clearTimeout(timer)
  for (const button of document.querySelectorAll('button')) button.disabled = true
  try {
    if (action === 'check') tabId = (await chrome.tabs.query({ active: true, currentWindow: true }))[0].id
    // Bind actions to the inspected document, even if the tab navigated since the popup opened.
    const target = documentId && action !== 'check' ? { tabId, documentIds: [documentId] } : { tabId }
    const [frame] = await chrome.scripting.executeScript({ target, func: inspectPage, args: [action] })
    if (!frame?.result) throw Error('unsupported')
    documentId = frame.documentId
    if (action === 'reload') {
      window.close()
      return
    }
    render(frame.result)
    if (frame.result.retried || buffering) timer = setTimeout(() => run('check'), 1000)
  } catch {
    byId('timing').textContent = '无法检查此页。'
    byId('images').textContent = byId('video').textContent = '—'
    byId('message').textContent = '请在普通 HTTP 或 HTTPS 网页重新打开助手。'
  } finally {
    byId('check').disabled = false
  }
}
byId('check').onclick = () => run('check')
byId('reload').onclick = () => run('reload')
byId('retry').onclick = () => run('retry')
byId('buffer').onclick = () => run(buffering ? 'resume' : 'buffer')
run('check')
