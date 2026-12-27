# RouteMind 26.5

从 [GitHub Releases](https://github.com/alaxeecc/alaxee-RouteMind/releases/latest) 下载正式版 RouteMind.exe，双击打开中文面板。每次推送由 [GitHub Actions](https://github.com/alaxeecc/alaxee-RouteMind/actions) 自动测试和构建 Windows 程序。软件内更新只识别正式 Release；CI 构建成功不会自动发布。

v26 移除了 AI 专线、网站分档、网页竞速、自动直连和 Cloudflare 分档探测。职责只剩三件事：助手空闲测速并选出 IDM 下载池；网页、视频、图片遵循原有用户规则与系统兜底；覆写在内置 DNS 开启时补充按域名分流的解析策略（26.2 新增）。

26.1 调整下载池评分：超过 24 小时的成绩不再参与排名，最近一次测速严重掉速（低于平滑值四分之一）的节点暂时退出下载池并优先复测；面板「下载评分」列与后台选路使用同一标准。

26.2 新增 DNS 分流：内置 DNS 开启时自动补充解析策略，详见下文「DNS 分流」。26.3 新增下载连接健康隔离：IDM 经下载池的连接出现明确 dial/connect 失败时，暂时移出该节点并优先复测；26.5 将隔离阈值调整为一次明确拨号失败，避免 IDM 并发分片反复选中失效节点。测速成功后恢复。TLS 握手失败和 HTTP 状态码不作为此机制的隔离证据。26.4 为缺少 sniffer 的配置启用 HTTP/TLS/QUIC 目标恢复，并增加 PowerShell 会话代理脚本和终端进程规则。

## 面板更新

24.3 及以前的面板需要手动下载新版一次。自 24.4 起，打包版启动后自动检查最新正式 Release，也可点右下角 **检查更新**。私有仓库需要当前用户已安装新版 GitHub CLI（`gh.exe` 在 PATH 内）并登录有读取权限的账号。程序不内置令牌。

点击 **更新至** 并确认，面板会下载指定版本的 RouteMind.exe，核对 GitHub 提供的大小、SHA-256 后替换并重启。请放在有写权限的文件夹中，先关闭其他面板。原面板保留在同目录的 `.routemind-…/previous.exe`。后台助手不会被自动替换，需在 **助手管理** 单独升级。

## 首次启用

1. 打开 Clash Party，确认使用 Smart 内核，配置中有 Smart 策略组。RouteMind 面板应能列出组内节点。
2. 在面板右上角打开 **助手管理 → 安装并启动**。助手会以当前用户身份登录自启，并在本机 `127.0.0.1:47891` 提供覆写脚本。点击 **复制地址**，得到 `http://127.0.0.1:47891/RouteMind.js`。
3. 在 Clash Party「覆写」页导入这个地址，全局启用 RouteMind.js。已有卡片请刷新原卡片，不要重复导入。关闭「使用自动 Smart 规则覆写」以避免重复改写，关闭「使用 1-RTT 延迟测试」以测量新连接延迟。确保订阅或基础配置自身提供 Smart 组。
4. 在面板点 **立即刷新**，重新打开助手管理，确认面板与助手均为 26.5、覆写显示 v26.4。

**从旧版升级**：正式发布后，在助手管理点击 **升级至 26.5**。分支 CI 生成的构建产物不是正式 Release，所以不会触发软件内更新。只升级助手不会更新已导入的脚本，请点 RouteMind.js 卡片右上角的刷新按钮（圆形箭头）。如果面板仍显示「覆写 v26」（26.0/26.1/26.2/26.3 的旧修订）或更旧，请刷新原卡片；仍有重复的旧卡片就关闭后从原始配置重载，再按第 4 步确认。旧版 AI 专线、网页竞速与分档卡片请一并停用并重载。

新版提供的脚本保留用户原有节点偏好，节点信息取自基础配置和订阅。v26 不再自动改写普通网页规则，也不再接管 AI 客户端代理；第三方 API 是否受地区限制取决于中转服务本身，RouteMind 不对此作假设。

## 分流与测速

- **IDM 下载**：`测速第1名 / RM-第2名 … RM-第6名 → RM-下载池 → 下载优选`。IDM 国内目标直连，国外目标走 `下载优选`。下载池按近 24 小时测速评分选节点：过期、离线、失败或最近严重掉速的节点不参与排名，第一名有 20% 换挡门槛；评分是测速结果，不代表实际文件下载速度。IDM 经下载池发生一条可明确归因的节点拨号失败，助手就隔离对应节点 30 分钟并安排复测，测速成功后恢复；无法唯一归因时不隔离。TLS 握手失败和 HTTP 状态码不作为此机制的隔离证据。
- **网页、视频、图片**：由原有域名/地域规则优先选路；浏览器进程仅作用户显式代理或 TUN 流量的末级兜底，遵循系统 terminal fallback（常见为 `PROXY`，而非强制绕开用户策略选择 `SMART-NEXUS`）。不按流量类型建立独立网站组。
- **纯 IP 连接域名恢复（26.4）**：当配置完全没有 `sniffer` 时启用 `parse-pure-ip` 和 HTTP/TLS/QUIC 嗅探；即使应用先把域名解析成 IP 再交给 SOCKS，也会从 TLS SNI/HTTP Host 还原域名后重新匹配规则。已有 `sniffer` 配置（包括关闭、限端口或只嗅探不覆盖）原样保留，不强制改写。ECH 或没有可见 SNI/Host 的连接无法恢复域名。
- **PowerShell（26.4）**：打开 **助手管理**，可复制当前窗口会话命令，或一次安装/撤销 PowerShell 配置。启用后 Windows PowerShell 5.1 和 PowerShell 7 新开的窗口会从 `http://127.0.0.1:47891/shell-port` 读取当前 `mixed-port`（无则 HTTP `port`），设置进程环境变量和 `Invoke-WebRequest`/`Invoke-RestMethod` 默认代理；核心未运行/端口不可用时保持原环境不变。profile 是否自动加载仍受 PowerShell 执行策略约束。仅显式启用或撤销时修改用户 PowerShell profile；不改系统代理或 TUN。`curl.exe` 等外部程序需支持代理环境变量或使用 `--proxy`。
- **测速**：空闲时分批进行，每批最多 6 个，每节点目标 3 MiB。检测到下载活动时助手让路，短连接可能漏采。按「暂停测速」可跨重启暂停助手主动探测，核心健康检查和自动选路继续运行。
- **健康检查**：每组按目标地址统计近一小时的去重样本。最近一次在 20 分钟内成功、目标与节点可用、至少成功 3 次且成功率达到 80% 即达标。下载列显示近 24 小时内成功且最近无失败的平滑测速值，单位 Mbps。

## DNS 分流（26.2）

RouteMind.js 只在 Clash Party 内置 DNS 已开启（`dns.enable: true`）时补充解析策略，不改写原有 `nameserver`、Fake-IP 或 TUN 设置：

| 域名 | 解析方式 |
|---|---|
| `geosite:private` | 系统解析 |
| `geosite:cn` | 腾讯 DoH、阿里 DoH（直连） |
| `geosite:geolocation-!cn` | Google DoH（`8.8.8.8`、`8.8.4.4`）经 `SMART-NEXUS` 发出 |
| 直连出口（`direct-nameserver`） | 腾讯 DoH、阿里 DoH |

你已有的 `nameserver-policy`、`direct-nameserver` 条目优先保留，只补齐缺失项；没有 Smart 分组时不写代理侧解析；DNS 关闭或格式异常时原样保留。重复加载覆写不会重复添加。

**注意**：DNS 分流依赖内置 DNS。启用 DNS-off 覆写会关闭内置 DNS，DNS 分流随之停用；使用 26.5 时建议停用 DNS-off 卡片并重载，让 RouteMind.js 管理解析策略。

## DNS 自动开启

Clash Party 2.0.5 开启 TUN 时会一起写入 `dns.enable: true`，包括托盘、快捷键和提权重启路径。本地配置的侧栏显示已发布 DNS 模块，订阅配置的「DNS 覆写」显示 `controlDns`。RouteMind.js 默认保留 DNS 开关和 TUN 设置，只在 DNS 已开启时补充解析策略。

如果确实需要关闭内置解析，启动 26.5 助手，在 **助手管理 → 复制 DNS 关闭地址** 后到 Clash Party「覆写」导入 `http://127.0.0.1:47891/DNS-off.js`，只给当前本地配置启用并重载。这个独立脚本关闭内置 DNS 并清空 TUN 的 `dns-hijack`，侧栏仍可能显示开启。系统解析可能影响域名分流和 DNS 隐私，也会让 26.5 的 DNS 分流失效。停用该脚本并重载即可恢复。订阅配置开启客户端 DNS 覆写时，客户端设置可能覆盖脚本结果。

## 网络诊断

卡顿时在主面板选择 Smart 组，打开 **网络诊断**。面板只在窗口开启时读取当前连接，按出口统计并排除测速连接，不保存连接详情。诊断显示节点摘要、测速活动、本地和生成配置中的 DNS 设置，以及最近 20 分钟内在用节点的最新记录与同一目标、相差不超过两分钟的同组记录比较。

## 恢复与排查

如果面板连接失败，确认本机有一个运行中的 Clash Party 核心并可访问命名管道。若覆写导入失败，确认助手已连接核心，且本机 47890–47891 端口可供使用。若分组缺失，检查订阅是否提供 Smart 组并重新加载配置。可在助手管理中打开报告查看具体原因。

升级时程序备份上一版，可从 **助手管理 → 回退旧版** 恢复。退出自动选路时，先在 Clash Party 停用 RouteMind.js 和 DNS-off 卡片并重新加载，再点 **卸载助手**。助手会移除登录自启并保留本地历史。若需要清空数据，关闭面板并卸载助手后可删除 `%LOCALAPPDATA%\RouteMind`。该目录内的 SQLite 仅记录匿名标识、时间与延迟，助手的状态、日志及报告可能包含真实节点名和站点信息。

## 从源码构建

项目状态和当前范围见 [`PROJECT_STATE.md`](PROJECT_STATE.md)；路线图见 [`docs/ROADMAP.md`](docs/ROADMAP.md)。早期提案与架构草案保存在 [`docs/archive/`](docs/archive/)，仅供历史参考。

在 Windows 安装 Go 1.22+、Python 3.11+（含 Tk）和 PyInstaller。Node.js 用于覆写规则测试。在项目根目录运行以下命令。

```powershell
python -m pip install pyinstaller pyyaml
.\build.ps1
python -X utf8 -m unittest -v
go -C tools/helper test ./...
go -C tools/helper vet ./...
node tools/helper/e2e/rules.test.js
```

构建产物在 `dist\RouteMind.exe`。终端只读入口为 `python -X utf8 routemind.py`，可加 `--watch`、`--show-names` 或 `--network home`。核心历史缺少实际接入网络标签，切换网络后一小时内可能混入旧网络记录。
