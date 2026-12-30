# 体验复测工具

仅在开发机手动执行。工具独立于面板和后台助手。离线检查使用 Node.js 22 以上版本，不启动 Edge，不访问外网。

```powershell
npm test --prefix tools/experience
```

## 更新首段延迟对照

三项离线对照均从 Git 读取 v26.10（`0588912`）对应的仓库源码。请在受信任的完整仓库中执行。每种条件各三对，第二对反序。

```powershell
python -I -B tools/experience/ranges.py
```

脚本在临时目录生成 7 MiB 测试数据，模拟 GitHub CLI 已超时，使用实际分段下载调度器和带延迟的模拟 curl 响应。分别设置每段 80 毫秒、每段 1 秒、首段 8 秒其余每段 1 秒。`elapsedMs` 从进入下载函数计至整包通过校验，跳过 CLI 的实际等待。逐轮核对区间、请求数、并发峰值、完整内容和目录清理。无需访问下载站点。

## 图片断网恢复对照

安装下方锁定的驱动库后运行。脚本使用临时沙箱 Edge，拦截页面全部请求，对比 v26.10 与当前 `browser/page.js`。每轮先让可见图片全部失败，再启动自动重试。前五组各六张，分别模拟断网 1.2 秒后恢复（响应 80 毫秒）、在线 80 毫秒、在线 1 秒、一张 1.8 秒其余 400 毫秒、首两张 1 秒其余 80 毫秒。第六组放 15 张面积递增的图，只重试 12 张，延迟 80 毫秒。

`offline` 统计断网时消耗的重试，`peak` 统计处于模拟延迟中的并发峰值，`largest` 统计目标中面积最大的图片恢复数。`firstMs` 和 `lastMs` 从启用算到首张和目标数量完成，超时缺项记为 `null`。实验不需要日常代理或个人配置，也不覆盖扩展弹窗的真实注入时机。

```powershell
node tools/experience/gallery.cjs
```

## 视频慢分段对照

使用和图片对照相同的环境。脚本在隔离 Edge 中逐帧采集画布，录制无声 VP8 WebM 并保存在内存中。每份样本先追加到真实媒体缓冲区并检查时长，最多试录三次，输出被拒的样本。两种条件各三对，每轮使用相同字节和新的真实媒体元素。慢分段组先播放一段，触发缓冲，约 350 毫秒后再追加一段，至启动缓冲后约 4.1 秒再连续追加。预缓冲组先累积至少 3.6 秒内容再播放，主动暂停后停止追加，观察续播和播放两秒所需时间。没有访问视频网站，不测网络带宽。

```powershell
node tools/experience/buffer.cjs
```

`earlySeconds` 是慢分段组追加第二段后或预缓冲组触发暂停时的连续缓冲秒数。`pauseMs` 计主动等待到再次触发 `play` 的时长，`stalls` 和 `waitMs` 统计续播后 `waiting` 到 `playing` 的次数和累计时长。`twoSecondsMs` 从启动缓冲计至实际播放进度增加两秒，包含主动等待和中途卡顿。每轮媒体操作上限 15 秒。需同时看等待与卡顿，不能仅凭卡顿次数判断提速。

## 公开样本实验

在线测试需要本机 Edge、Node.js 和支持 HTTPS 的本地 HTTP 代理。续传检查还需 curl。先安装锁定的浏览器驱动库。

```powershell
npm ci --prefix tools/experience --ignore-scripts --no-audit --no-fund
```

为当前测试窗口指定日常代理端口。若要对照固定路径，另备两个仅回环可用、已验证出口的隔离 HTTP 入口，分别设为 A、B。端口号不同并不能证明传输路径不同。A、B 标签只对本次实验有效。脚本不读取节点配置，不更改路由。

```powershell
$env:LAB_D = Read-Host '日常代理端口'
```

```powershell
$env:LAB_A = Read-Host '隔离入口 A 端口'
```

```powershell
$env:LAB_B = Read-Host '隔离入口 B 端口'
```

以下实验会向公开站点发起请求，消耗流量。逐项执行，避免不同实验互相争用带宽。单独测试日常入口时只传 D。每次下载约 11 MB，18 次完整传输约 200 MB，另计浏览、重试与协议开销。

- `solo` 只下载。`paired` 开始下载约 1.2 秒后从日常入口打开 Hugging Face，观察首页约 8 秒再点击 Models。`web` 只浏览。首页提交限 8 秒，等链接可见限 3 秒。点击含自动等待限 10 秒，随后核对目标网址提交限 10 秒，等 Models 标题可见限 12 秒。仅标题可见后记录 `navigation`，计时从开始点击算起。
- 文件固定为 Python 3.12.10 x64 嵌入包。下载后不执行，只核对 11,133,606 字节和官网 [Sigstore 摘要](https://www.python.org/ftp/python/3.12.10/python-3.12.10-embed-amd64.zip.sigstore)。30 秒计时从发起下载到校验完成。下载状态与网页状态分别记录。
- Edge 下载每次使用新进程和上下文，关闭时清理临时文件。没有个人扩展或登录状态。`path` 只标识请求的入口。须另行核对传输路径和活跃连接，无法核实的轮次不能用于路径归因。
- `routes` 依次轮换三个入口，每轮均测单独下载和同时浏览。三轮共 18 次。`compare D` 在同一入口交替使用默认参数和 `--enable-features=ParallelDownloading`，两种场景各三对，共 12 次。`parallel` 仅表示传入了参数，实际并发须另测。测试参数随临时进程退出而失效。
- 每行输出一条 JSON，含分组统计。`ok` 需要限时内完成校验。`timeout`、`invalid`、`failed` 均计入总数。`medianSuccessSeconds` 仅统计成功耗时，全失败时为 `null`。脚本不重试，无法统计浏览器内部重试。若脚本非零退出，须检查缺失轮次并单列原因。

```powershell
node tools/experience/edge.cjs routes A B D
```

```powershell
node tools/experience/edge.cjs compare D
```

独立复核时可手动指定顺序，例如仅浏览、同时浏览和单独下载。

```powershell
node tools/experience/edge.cjs web D D D
```

```powershell
node tools/experience/edge.cjs paired A B D B D A D A B
```

```powershell
node tools/experience/edge.cjs solo D B A B A D A D B
```

续传实验默认先取 4 MiB，再从偏移处取剩余数据。检查两次 HTTP 206 的区间、长度及拼接摘要。`interrupt` 以每秒 1 MiB 为上限发起整文件请求，6 秒时中断，读取实际文件长度后续传。两种模式都要求强 ETag 或有效的 Last-Modified 作为 If-Range。若首次请求没有收到有效数据，实验失败。实验只验证 curl 和公开源，无法覆盖 IDM 队列或崩溃恢复。

```powershell
node tools/experience/resume.cjs
```

```powershell
node tools/experience/resume.cjs interrupt
```

### 同一大文件的两个来源

`large` 用日常入口及 Edge 默认参数，分别从 Google 和阿里云镜像下载 `go1.22.5.windows-amd64.zip`。每个来源单独下载和同时浏览各三次，第二轮对调顺序。共 12 次，完整传输约 915 MB，另计网页流量。每次仍限 30 秒，核对 [Go 官方元数据](https://go.dev/dl/?mode=json&include=all)中的 76,262,299 字节和 SHA-256。来源名称不能证明实际节点位置。

```powershell
node tools/experience/edge.cjs large
```

续传实验的第二个参数可选 `google`、`aliyun`，省略时仍用 Python 样本。`resumeMs` 从发起续传计至拼接校验完成，包含磁盘读写。每次成功约 76 MB。

```powershell
node tools/experience/resume.cjs interrupt google
```

```powershell
node tools/experience/resume.cjs interrupt aliyun
```

`range` 模式固定从 4 MiB 处续传，适合比较请求数。第三个参数默认 `single`，只请求剩余区间一次。显式选择 `split` 才将剩余数据分成最多四段并行请求。每个请求限时 55 秒，不重试，沿用首段的 `If-Range`。所有区间都通过校验后按偏移拼接，再校验整包。任一请求失败都计为本次失败。失败时 `received` 和 `http` 对应按偏移排序的首个 curl 错误。测试结束删除临时文件，不修改 IDM、浏览器或面板设置。

```powershell
node tools/experience/resume.cjs range aliyun single
```

```powershell
node tools/experience/resume.cjs range aliyun split
```

### IDM 单任务复核

仅在 Windows 上获准新增下载记录时操作。使用 `fixture('google')` 和 `fixture('aliyun')` 对应的两个固定公开地址，一次一个任务。每次新建独立空目录，使用随机文件名。不要读取原队列、改代理或连接数，也不要用全局队列开关模拟断线。

1. [命令行](https://www.internetdownloadmanager.com/support/command_line.html)启动成功不代表开始下载。需要明确提交反馈时，用 [IDM COM 接口](https://www.internetdownloadmanager.com/support/idm_api.html)的 `IDMan.CIDMLinkTransmitter`，调用 `SendLinkToIDM(URL, null, null, null, null, null, 目录, 文件名, 1)`。`S_OK` 仅记录为提交成功，不作为下载完成证据。
2. 从启动提交程序开始计时。只定位文件名完全匹配或带进度百分比前缀的本次独立窗口，核对所属程序。90 秒时分别记录文件是否可校验、是否有进度、进度是否增长。若未完成，继续观察同一任务至 180 秒，**不要重复提交**。保留 90 秒超时记录，另列迟到结果。未见窗口和文件时标记为原因未明，不能直接判断网络超时。
3. 只有在同一测试窗口确认文件、大小、下载中状态和支持续传后，才可对该测试任务单独暂停。待界面明确显示已暂停且开始按钮可用，再恢复，记录前后进度。无法唯一定位时跳过。暂停试验与整包用时分开统计。
4. 仅当指定文件可读、大小和官方 SHA-256 均匹配时计为成功。不要运行或解压。只清理本次已完成且通过校验的文件和空目录。并行浏览复用 `edge.cjs` 的 `browse` 场景，下载仍由 IDM 完成，不使用 Edge 的下载结果代替。

### 网页和视频

页面实验在 GitHub、维基共享资源和百度各做三次，轮换顺序。记录毫秒级首字节、绘制、长任务和资源时序，首屏图片计数只覆盖视口内的 `img` 元素。空值代表观察窗口内未测得。脚本不记录访问内容。

```powershell
node tools/experience/web.cjs
```

`cache` 每轮在独立上下文先打开 GitHub 首页，再交替测试正常缓存和仅本页绕过 HTTP 缓存，三轮共九次。记录 `cacheHits`（资源时序中明确标记为缓存的条数）和 `lastBlocking`（已完成的阻塞渲染资源中最晚的结束时间）。空值可能来自资源尚未完成。复访共享该轮连接和网站状态，不可直接用来预测首次访问速度。

```powershell
node tools/experience/web.cjs cache
```

视频实验使用 Akamai DASH 测试流的 360p 纯视频轨道。`smoke` 播放约 8 秒。完整测试每次观察前 120 秒，共三次，限时每次 165 秒。统计首帧、首帧后等待与丢帧。结果仅适用于该码率和观察窗口。

```powershell
node tools/experience/video.cjs smoke
```

```powershell
node tools/experience/video.cjs
```

`compare` 只改变实验播放器发起下一段请求前的预读阈值（12 秒与 24 秒），每段约 4 秒。三对共六次，约 12–17 分钟、72 MB 视频数据。主要看首帧后的等待时长，同时核对播放完成率、首帧和丢帧。`throttledSegments` 统计因达到阈值而推迟请求的片段数，若两组都为零则未实际改变请求节奏。最后一次使用原阈值。不修改 Edge 或网站播放器设置。

```powershell
node tools/experience/video.cjs compare
```

## 网页、图片和 1080p 复测

沿用 `LAB_D`。`load` 各做三对（并行/单独、单独/并行、并行/单独）。并行时 curl 以 256 KiB/s 上限接收同一公开文件，完成后校验再继续，每次实验最多三份，页面或播放结束即中止，不保存文件。`load.bytes` 是实际读入量，`completed` 只计完整校验通过的文件，`maxGapMs` 包括开始和结束时的空档。若 `failed`、无数据或空档过长，单列该轮，不能当作持续下载。该负载不代表带宽跑满或 IDM。

逐条按需执行，不同时运行。`web` 轮换三站；前 8 秒未测得 LCP、未发现视口图片或图片未全部加载时，约 15 秒再取一次 `late` 快照，不替换原结果。`loaded`、`pending`、`broken` 分列；不含 CSS 背景图。`edge` 从开始点击计秒，记录目标主文档请求 `modelsRequest`、响应 `modelsResponse`、提交 `modelsCommit`、点击调用返回 `clickReturned` 和异常 `failedAfter`。`modelsHttp` 是目标文档状态码。未观察到的事件留空，站内跳转可能不请求新文档。

`stage` 记录失败时观察到的阶段。`click` 表示点击调用尚未返回且未见目标导航，`response` 表示已见请求但还没收到响应，`request` 表示浏览器报告该请求失败，`commit` 表示已见响应但未见提交。`navigation` 表示仍在完成导航或确认目标网址，`http` 表示目标返回错误状态，`heading` 表示未等到标题。浏览器报告请求不证明服务器已收到。

Models 首跳只认首次顶层文档请求：必须恰为 `https://huggingface.co/models`（无查询、片段）、返回 HTTP 200、观察到该主框架提交，且在原时限内出现 Models 标题。`documentRequests` 计首次点击后的顶层文档请求；重定向、第二次主文档请求或最终地址变更均判失败。后续响应和 DOM 事件不得覆盖首个失败。`exact` 只表示结束时地址完全匹配，不能单独算成功。

```powershell
node tools/experience/web.cjs load
```

```powershell
node tools/experience/edge.cjs load
```

### 导航连接诊断

```powershell
node tools/experience/edge.cjs streams
```

只在新建的隔离 Edge 进程中运行，使用 `load` 的三对顺序、入口和点击时限。通过 CDP 在内存中处理浏览器网络事件，不输出原始事件、请求头、地址、连接或流标识。不要接入个人浏览器。跟踪有开销，和普通验收分开统计。

`web.stream.state` 为 `matched` 时，固定目标请求唯一关联到 HTTP/2 发送事件。`sendMs` 和 `replyMs` 从浏览器网络栈开始处理该请求起算，分别对应发送和收到响应头的事件。`sameHomeSession` 仅在首页也能唯一关联时出现。`lastInboundBeforeSendMs` 可为负数。`otherFramesWhileWaiting` 统计等待期间同一连接上其他流返回的响应头和数据帧。`unmatched` 表示关联不唯一或缺少事件，`incomplete` 表示跟踪不完整。缺少返回事件不能证明服务器没收到请求。

`web.modelsFinished`、`web.modelsDom` 分别记录从点击到目标主文档的 `requestfinished`、提交后的 `DOMContentLoaded` 事件，单位为秒。导航判定结束后不再更新。`web.stream.firstDataMs`、`lastDataMs` 记录从网络栈开始处理目标请求到同一流首个和最后一个已观测入站 DATA 帧的毫秒数。`endMs` 仅在响应头或数据帧明确带接收结束标记时出现。跟踪可能包含判定后的事件。未观测到结束不能证明传输失败，页面标题是否出现仍独立验收。

`firstStream` 表示目标流编号是否为 1。`priorWithoutHeaders` 统计发送前在同一会话上已见请求头、尚未见响应头或重置的流数，不等于所有未完成请求数。`pingMs`、`pingAckMs` 分别记录目标发送至首次响应头、重置或连接关闭前出现的首个非 ACK、ACK 的 PING 事件，不能确定两者配对。协议字段在导航流程结束时截取，流事件覆盖至停止跟踪，迟到的事件不改变验收结果。

`earlierData` 仅统计目标发送前已在同一会话观察到发送请求头的其他流。从目标发送到目标首个响应头、目标重置、会话关闭或跟踪结束，`streams` 是仍收到 DATA 的旧流数，`frames` 是这些 DATA 事件数，`bytes` 累加帧中记录的长度（有缺失时不报总量），`afterReset` 是其中在该流本地发送重置后仍观测到的 DATA 事件数。这不表示对端在收到取消后才发送。计数不含其他响应头、目标流和未匹配的流，不能当作解码正文或套接字总流量。

`socketBytes` 仅在同一段跟踪中能从会话初始化、连接池的套接字和连接任务绑定、套接字创建事件唯一关联，且观察到初始化前的字节事件时出现。`sent` 和 `received` 是从目标发送到首个响应头、重置、会话关闭或跟踪结束的套接字收发字节总数，包含其他流和控制帧。缺失代表无法确认关联。零只表示该时段没有观测到相应字节，无法证明对端收到了哪些请求。不同段的跟踪标识不能直接比较。

`socketBytes.receivedBefore` 统计从套接字创建到目标发送前的接收字节。仅在同一套接字上已见目标发送前的 TLS 读取事件时，另列 `tlsReceivedBefore` 和 `tlsReceived`，分别对应发送前和上述等待区间。两个层次的计数有重叠，不能相加或用差值推断丢包。

`priorOpenResponses` 统计目标发送前已有响应头或数据、尚未观察到接收结束或重置的流。此前的接收帧缺少结束标记时留空。`receiveWindowBefore` 为目标发送前最近一次 HTTP/2 会话接收窗口更新后的字节数，`minReceiveWindow` 为跟踪开始至等待结束前的最小观测值。仅统计同一会话的更新事件，未观察到则留空。它们不代表单条流的窗口，也不能证明对端已收到窗口更新。

### 分开核对站点限速和目标文档限速

```powershell
node tools/experience/edge.cjs throttle
```

通过 `LAB_D` 在隔离 Edge 中依次运行 18 次。前 12 次按 `protocol` 的顺序交替，每种负载各三对，保持默认协议和缓存，不拦截请求。`throttle=shared` 用 CDP 将 `https://huggingface.co/*` 的下载速率限制为 192 KiB/s。`throttle=exempt` 在相同规则前加一条精确匹配 `https://huggingface.co/models` 的不限速规则。目标页其他资源仍受原规则约束。两侧均不增加延迟，不限制上传。浏览器模拟不能代表真实链路，后台下载的 256 KiB/s 上限独立计算。

`web.rulesVerified` 仅在 CDP 观察到首页、Models 两个主框架文档按序请求，且逐个核实命中预期规则时为真。它不证明实际吞吐量或每个子资源命中的规则。未核实的轮次保留首跳结果，单列为对照条件未确认。`web.viewport` 和 `web.clickAtMs` 记录点击前图片与点击时间。分别核对 `web.stream.replyMs`、`web.modelsResponse`、`web.navigation`，三者的起点和观测层次见[导航连接诊断](#导航连接诊断)。最后六次退出限速和额外跟踪，使用原 `load` 流程单列复核。

### 按视口暂缓图片对照

```powershell
node tools/experience/edge.cjs viewport
```

只用 `LAB_D` 和同一公开首页。先单独浏览三对，再限速并行三对，各自第二对反转顺序。两组都开启 `streams` 跟踪和 Playwright 请求拦截，HTTP 缓存随之关闭。最后另用六个新进程按原 `load` 流程复核，不拦截、不跟踪。共 18 次，退出即撤销，不加载网页助手。

`deferImages` 为 `true` 时，只有同源图片的所有匹配 `img` 都隐藏或在视口外才暂缓，每 120 毫秒复查。进入视口、没有匹配元素、检查失败或离开首页时放行。`false` 组也检查图片，但不暂缓。`web.viewport` 是点击前快照，`held`、`released` 分别记录暂缓过的请求和因进入视口放行的请求数，`unmatched`、`errors` 分别记录未找到元素和检查失败数。`images`、`loaded` 只看视口，`allImages`、`allLoaded` 包括视口外和隐藏元素。请求数与元素数不可直接相减。`web.documentRequests` 是首次点击后的顶层文档请求数。`web.exact` 核对操作结束时是否为精确固定地址；失败的重定向、第二次文档请求或最终地址变化不会用后续成功覆盖首次结果。只有一次精确目标请求、HTTP 200、准确提交和原时限内标题可见才算首跳通过。

对照按首次点击、目标 HTTP 200、地址一致、已提交且标题可见验收，超时和取消单列。暂缓可能延迟首页加载完成事件，不能把首屏全部显示当作整页全部加载。该实验不适用于日常浏览器。

### 滚动与限时放行

```powershell
node tools/experience/edge.cjs scroll
```

仍用 `LAB_D`、隔离 Edge 和原点击时限。先单独浏览三对，再限速并行三对，最后恢复 `load` 六次。单独从全放行开始，并行从暂缓开始，各自第二对交换顺序。前 12 次两侧都拦截并跟踪，使用相同的滚动步骤。暂缓组沿用 `viewport` 的判断，从发起首页导航起 5.6 秒后停止暂缓，在下一次复查放行剩余请求。`releasedAtLimit` 只计到时放行的请求，不保证图片下载完成。

从第 3 秒起依次滚到可滚动距离的四分之一、二分之一、四分之三、底部，再回到顶部。目标取样时间为 3.8、4.7、5.6、6.5、7.4 秒。`web.shots` 保留每次取样的实际毫秒数 `atMs`、计划位置 `step`（四分之几）和图片计数。`scrolled` 表示取样时已离开顶部，`complete` 表示文档就绪状态为 `complete`。页面高度会变化，取样时没有图片、未滚动和图片加载中要分开记录。约第 8 秒按原流程点击，`web.clickAtMs` 记录发起点击的时间。结果只与同批全放行组对照。

### 手动恢复复测

仅在空白临时普通浏览器中加载本仓库的 `browser/`，不接入个人配置，不授予隐私窗口内访问权限。沿用 `streams` 的入口、站点、视口和时限；浏览器进程本身须显式指定同一入口，覆盖新窗口。单独浏览和限速下载分开做三对，第二轮交换顺序。每对结束后退出整个测试进程，避免沿用上一轮的隐私会话。

1. 从首页实际点击 Models，照常记录首次结果。仅在等待响应头超时且原标签仍在等待时做恢复对照。成功、迟到或按钮不可用都单列，不替换失败样本。
2. 打开工具栏弹窗，核对所示地址恰为公开的 `https://huggingface.co/models`。一侧点击「在隐私窗口打开此链接」，另一侧在同一浏览器另开普通窗口访问同一地址。原标签保留，两次都从开窗操作开始各限 10 秒。对照前重新确认原导航还在等待。
3. 分别核实窗口归属、目标地址、HTTP 200 和 Models 标题可见。开发机只记相对时间和是否同一上下文，不输出标识。目标出现在地址栏不代表已提交。对照用的直达不计入首次点击。完成对照后关闭临时进程，执行 `edge.cjs load` 复核原流程。

### 直接打开与首页点击

```powershell
node tools/experience/edge.cjs direct
```

用 `LAB_D` 在全新沙箱 Edge 中交替比较直接打开固定公开 Models 地址和从首页尽早点击。默认协议，启用内存连接观测，单独与限速下载各三对，第二对反序。首页提交限 8 秒，随后等链接可见限 3 秒，出现即点击，省去常规流程的 8 秒观察。直达以一次 `goto` 等待提交，限 10 秒。两侧沿用相同的目标地址、单次主文档请求、HTTP 200、主框架提交和标题可见检查。

并行组在访问前最多等 8 秒，收到首批下载数据后即开始。`load.ready` 表示等待结束时已有数据。`web.downloadBytes` 只统计开始访问至标题可见或失败之间收到的数据。未就绪、期间无数据或负载失败时单列，不计入有效并行对照。

`totalMs` 从发起首个页面请求前计至标题可见，包含首页耗时，不含启动浏览器和等待下载开始。`navigation` 从打开目标或点击算起。失败保留阶段，禁止与常规首跳混算。两种访问方式的首页资源、站点状态、请求来源和连接复用均可能不同，结果只能衡量路径整体表现。直接打开成功不能证明首页点击故障已修复。

复核桌面直达入口时，按下方兼容窗口的隔离步骤启动。调用 `arguments(profile, port, direct=True)`，先核实末尾为固定 Models 地址、保留 `--inprivate` 且没有 `--disable-http2`，再把地址换成 `about:blank` 接入观测。使用 `direct` 每对相反的顺序，两个窗口都保持默认协议，只改变起始地址和是否点击。使用 CDP 检查协议，不采集连接跟踪。每次关闭独立进程，最后用 `edge.cjs load` 复核原流程。

### 导航协议对照

```powershell
node tools/experience/edge.cjs protocol
```

仅用 `LAB_D`，每次启动全新隔离 Edge。单独浏览和限速下载时各做三对，共 12 次。每对仅切换临时启动参数 `--disable-http2`，第二轮反转顺序，最后一次恢复默认且不加下载。沿用 `web` 的点击流程与时限，逐行核对 `web.navigation`、失败阶段和 `load`，两种负载分别统计。

`disableHttp2` 只表示传入参数。`web.homeProtocol` 和 `web.modelsProtocol` 分别取自首页和目标主文档的实际响应。`web.sameConnection` 仅表示两次响应的连接标识是否相同。未收到目标响应时，不能从首页协议推断目标协议或连接是否复用。退出临时进程即撤销参数，不改日常浏览器设置。

`modelsDecodedBytes` 累加目标主文档响应后 CDP `dataReceived.dataLength` 的解码字节数。已见响应但未见正长度数据时为 0。`modelsLastDataMs` 是从 CDP 记录该请求到最后一次正长度数据的毫秒数。`modelsTransfer` 仅在观测到 `loadingFinished` 或 `loadingFailed` 时分别记录 `finished` 或 `failed`。以上字段在启用协议观测时采集，按请求区分，导航判定结束后不再更新。不采集正文内容。未见结束事件不能推断传输失败，已传完也不代表标题已显示。

### 兼容窗口复核

使用系统 Edge 和手动指定的 `LAB_D`，不启动安装版或查询实际助手。分别用全新临时目录调用 [models_window.py](../../models_window.py) 的 `arguments` 生成参数。兼容入口打开固定首页。为先接好观测，在自动化复核中只把末尾首页换成 `about:blank`，添加 `--headless`、`--remote-debugging-pipe`、`--enable-automation`、`--disable-background-networking`。用 `launchPersistentContext` 打开该目录，保留沙箱，关闭默认启动参数和下载，视口设为 1440 × 900。核对启动参数后再访问首页。

- 沿用 `planTrials('protocol', [], process.env)` 的 12 次顺序。两侧保留 `--inprivate`，仅对照侧去掉 `--disable-http2`。反序批逐对交换两侧。随后按 `load` 的六次顺序同时去掉这两个开关，保留观测。最后用原版 `edge.cjs load` 独立复核。
- 使用 `observeProtocol`、`imageCounts` 和 `navigate`，不拦截请求。并行组在进程就绪后用 `withDownload` 包裹页面操作。约第 8 秒实际点击首页可见的 Models 链接。首跳通过须有目标 HTTP 200、提交到准确的 `https://huggingface.co/models` 且标题按时可见。缺失、超时与重试分列。
- 点击前只在内存中对同源图片响应的非零连接标识去重。记录数量及目标是否共用其中任一连接。不要保存标识、请求头或原始事件。每轮关闭临时进程，清理该轮目录。无头测试不能覆盖桌面策略和可见窗口行为。

### 视频负载与长播放

`video` 的 `load` 和 `long` 使用同一 Akamai 1080p 纯视频轨，预读阈值 12 秒。`load` 每次 60 秒、限时 90 秒；`long` 只单独连续播放一次 300 秒、限时 360 秒。两项合计按标称码率估计约 660 MB 视频流量，另计并行下载和传输开销。`slowSegments` 是下载超过 4 秒的媒体段数，不等同于实际卡顿，实际等待看 `stallMs`。首帧、分辨率、播完、丢帧分别检查。

```powershell
node tools/experience/video.cjs load
```

```powershell
node tools/experience/video.cjs long
```

仅在需要验证降低清晰度能否缓解卡顿时，执行 `quality`。不做并行下载，取同一视频前 60 秒，交替比较 720p 和 1080p 各三次，约 270 MB。`targetHeight` 是计划高度，`height` 是实际视频高度，不符不算成功。不改变日常播放器设置。

```powershell
node tools/experience/video.cjs quality
```

结束时关闭测试窗口即可清除其环境变量。验收规则见[体验优化方案](../../docs/EXPERIENCE_PLAN.md)。
