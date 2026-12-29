# RouteMind

RouteMind 为 Windows PowerShell 5.1 和 PowerShell 7 提供会话代理命令和可撤销的 profile 自动接入。[v26.8 正式版](https://github.com/alaxeecc/alaxee-RouteMind/releases/tag/v26.8)新增可选网页助手。v26.9 开发版改进图片、视频和面板更新失败时的恢复。

## 使用

1. 打开 Clash Party，确认核心正在运行。
2. 打开 RouteMind，在「助手管理」中安装或启动助手。
3. 点击「复制当前代理命令」，在 PowerShell 中粘贴执行，作用于当前窗口。也可以点击「启用自动接入」，让新开的 PowerShell 读取当前端口。
4. 「撤销自动接入」只移除 RouteMind 写入的 profile 块，保留其他内容。卸载助手不会自动撤销 profile。已打开的窗口可关闭后重新打开。

助手从 Mihomo 的 `/configs` 读取 `mixed-port`，未配置或为零时回退到 HTTP `port`。`GET http://127.0.0.1:47891/shell-port` 成功时只返回数字端口，读取失败时返回 HTTP 503。PowerShell 确认本地端口可连接后才设置 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY` 和 `Invoke-WebRequest` / `Invoke-RestMethod` 的默认代理。端口不可用时保留原环境。

## 网页助手

v26.9 开发版增加以下两项恢复操作。已有 v26.8 扩展时，请先停用旧副本，导出并加载新文件夹。需要回退时可重新启用原副本。

- 点击「自动重试 1 分钟」，重试当前及随后出现的可见失败图片。每个图片元素只试一次，最多 12 张。关闭弹窗后继续，点击停止、离开当前文档或到期即结束。图片地址变化或已恢复时跳过。
- 点击「先缓冲再续播」，若连续约 2 秒未增加可播放数据，则提前尝试续播。10 秒总上限仍然有效。

在面板点击「网页助手」，选择「导出网页助手」，将文件夹保存在固定位置。也可从同次 GitHub 构建下载 `RouteMind-Web` 并解压。两种方式选一种即可，无需安装或升级 PowerShell 助手。

打开 `edge://extensions` 或 `chrome://extensions`，开启开发者模式，选择「加载解压缩的扩展」，选中含 `manifest.json` 的文件夹。使用期间保留该文件夹。要停用或移除，在扩展管理页操作。面板更新不会覆盖已导出的副本。

打开普通网页，点击工具栏的 RouteMind 图标。扩展只在当前页按需运行，无常驻脚本，不保存或上报网址。

- **网页**显示首字节和首次内容绘制耗时。正常刷新会重新加载当前页面，保留浏览器缓存。请先保存未提交的内容。
- **图片**区分已加载、等待和失败。每次最多重试 12 张可见的失败网络图片，沿用原地址，约一秒后复查。未完成的请求、背景图和视口外图片不重试。
- **视频**显示当前播放位置之后的连续缓冲。正在播放的点播视频缓冲不足时，可点击「先缓冲再续播」。暂停至缓冲达到 6 秒、覆盖余下片段或等待 10 秒后尝试播放，也可提前续播。关闭弹窗后计时继续。手动拖动进度、切换视频或离开页面会取消续播。部分播放器暂停时停止下载或拒绝自动播放，此时请手动播放。

只检查主文档中的可见元素，不进入嵌套播放器或浏览器内部页面。无法修复源站错误或提高可用带宽。扩展不切换代理、画质或系统设置。

## v26.7 正式版

- 面板区分「已停止」「会话已占用」和「运行中」。核心离线时清除旧端口，显示「端口暂不可用」。未确认当前安装的助手在运行时，不复制代理命令。
- 助手按需查找控制接口，每次请求都重新读取代理端口。旧接口失效后，助手优先尝试能返回有效端口的其他控制接口。若只指定了一个控制地址，助手只使用该地址。核心恢复后可点「立即刷新」。端口变化后需重新复制命令。
- 「检查面板更新」只识别 GitHub 正式版，需已登录且位于 PATH 的 GitHub CLI。更新面板不会自动替换助手。要使用新助手，在「助手管理」中点「安装/升级并启动」。有备份时可选「回退上一版本」。无需重写 v26.6 profile。

## 面板更新恢复（v26.9 开发版）

确认更新后，面板在后台下载。GitHub CLI 下载报错或超过 45 秒时，面板丢弃残缺文件，通过 Windows 自带的 curl 分段下载同一公开附件。每段 1 MiB，最多 3 段并行。逐段核对响应区间、总长和实际字节数。若 curl 在接收正确区间时超时、断连或提前结束，面板保留该段已收到的字节，只补下载剩余部分。错段数据直接丢弃。每段最多尝试 3 次，分段阶段最长约 135 秒。文件大小、SHA-256 任一不符都不会替换。下载完成且替换程序启动后，旧面板自动退出，释放程序文件。旧版自身的更新流程不受此改动影响。

## 下载、网页和视频体验

[公开样本复测](docs/EXPERIENCE_RESULTS.md#v267-发布后复测网页图片与视频)中，保留浏览器默认缓存的六组复访均更早显示内容。建议保留缓存。1080p 反复卡顿时，可在播放器中临时切到 720p。若没有改善，切回原画质。

[网页跳转复测](docs/EXPERIENCE_RESULTS.md#models-导航超时定位)中，超时发生在浏览器报告目标请求之后、收到响应头之前。复测时默认设置也能正常跳转，尚未确认根因，建议保留默认设置。[IDM 双来源测试](docs/EXPERIENCE_RESULTS.md#idm-双来源整包验收)中，两处公开文件均能暂停、继续并通过完整性校验，但镜像下载可能超过 90 秒。遇到等待，先看该任务的下载进度是否增长，避免重复提交。原始慢任务仍待复现。RouteMind 不修改系统代理、TUN、DNS、Clash 规则、Smart、IDM 或浏览器设置。IDM 代理由 IDM 管理。

[体验复测工具](tools/experience/README.md)只供开发者按需运行，不随桌面版打包，不会在后台测速。另见[验收方案](docs/EXPERIENCE_PLAN.md)和[路线图](docs/ROADMAP.md)。

## 构建与测试

GitHub Actions 的 [Windows 工作流](.github/workflows/windows.yml)运行回归测试，使用 Go 竞态检测器检查端口发现逻辑，构建 `dist/RouteMind.exe`，再用隔离的 Windows 环境检查打包助手与旧版的升级、回退和恢复。通过后上传 `RouteMind-Windows`。开发分支构建不会触发发布。

本地复核需要 Windows、Go 1.22+、Python 3.11+（含 Tk）、PowerShell 5.1 / 7 和 Node.js 22+。在项目根目录执行：

```powershell
go -C tools/helper test ./...
```

```powershell
go -C tools/helper vet ./...
```

```powershell
python -X utf8 -m unittest -v test_shell_integration.py test_updater.py test_desktop.py
```

```powershell
npm test --prefix tools/experience
```

本地测试使用临时 profile，不需要安装或启动 RouteMind。完整进程测试仅在 GitHub 托管的 Windows 环境运行。如需从源码构建，还需 PyInstaller：

```powershell
python -m pip install pyinstaller
```

```powershell
./build.ps1
```

## 旧版环境

自 v26.6 起不再提供 `RouteMind.js` 或 `DNS-off.js`。若旧卡片仍存在，请在 Clash Party 覆写页保持停用。
