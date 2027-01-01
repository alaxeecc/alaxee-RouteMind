# RouteMind

RouteMind 26.13 提供 PowerShell 会话代理，以及由 Mihomo 按进程分流的网页和 IDM 策略。

## 使用

1. 打开 Clash Party，确认 Mihomo 核心正在运行。打开 RouteMind，在「助手管理」中安装或启动助手。首次安装和升级会为当前用户注册助手登录自启。
2. **当前窗口**。点击「复制当前代理命令」，粘贴到 PowerShell 执行。代理端口变化后重新复制命令。
3. **自动接入**。点击「启用自动接入」，助手先保存策略快照并应用 Mihomo 运行时策略，随后面板向当前用户的 Windows PowerShell 5.1 和 PowerShell 7 profile 写入托管块。新开的 PowerShell 会读取当前代理端口。
4. **恢复**。保持助手和核心运行，点击「撤销自动接入」。助手先恢复原策略，成功后面板移除托管块，保留 profile 中的其他命令。已打开的 PowerShell 窗口可关闭后重新打开。

助手从 Mihomo 的 `/configs` 读取 `mixed-port`，未配置或为零时回退到 HTTP `port`。`GET http://127.0.0.1:47891/shell-port` 成功时只返回数字端口，读取失败时返回 HTTP 503。PowerShell 确认本地端口可连接后才设置 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY` 和 `Invoke-WebRequest` / `Invoke-RestMethod` 的默认代理。端口不可用时保留原环境。

## 分流与状态

- Mihomo 按规则顺序优先执行 `GEOSITE,CN,DIRECT` 和 `GEOIP,CN,DIRECT`，然后将 Chrome、Edge、Firefox 交给 `RouteMind-Web`，将 IDMan.exe 和 IDMan64.exe 交给 `RouteMind-IDM`。其他流量沿用原有规则。应用需已通过 Mihomo 且核心能识别进程。
- 网页组优先选择多站探测成功次数多、延迟低的节点，IDM 组独立按健康探测延迟排序。两个组由 Mihomo 执行故障回退。分流只涉及运行时配置，系统代理、DNS、TUN、浏览器和 IDM 的代理设置由各自管理。
- 「立即刷新」显示助手进程、核心端口和策略状态。策略已启用时，面板显示两组的当前节点或故障原因。端口暂不可用时，检查核心和助手后刷新。旧助手缺少策略接口时，可在「助手管理」中点「安装/升级并启动」。
- 助手重启、Mihomo 重启或外部重载后，状态检查会同时核对运行中的 `RouteMind-Web`、`RouteMind-IDM` 组和实际规则。Mihomo 暂时离线时保留原启用状态并等待恢复，组或规则丢失时面板提示点击「启用自动接入」重新应用。原始恢复快照不会因重新应用而替换。
- 运行中自动重选每 20 秒读取已有健康状态。连续 3 次确认当前节点明显变慢或失效后，网页按多站成功数和延迟对候选节点做最多 4 路并行的有界复测，IDM 使用独立健康延迟和失败状态。只有明确更好且不在 5 分钟冷却期内才通过 Mihomo `PUT /proxies/{group}` 切换，全部候选变差时保持当前选择。IDM 没有可靠的吞吐量字段，RouteMind 不把延迟当作吞吐量，真实下载吞吐仍需在 IDM 环境中复验。
- 重复启用沿用首次快照。策略应用失败时助手尝试回滚，profile 写入失败时面板尝试撤销本次新应用的策略。恢复策略失败时保留快照和 profile，可在核心恢复后重试。以本地配置文件为快照来源时，助手会核对原文件摘要，文件变动后会拒绝覆盖恢复。
- 卸载助手会停止进程并移除登录自启。如需恢复策略和 profile，请在卸载或回退旧版助手前先撤销自动接入。「回退上一版本」在存在助手备份时可用。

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
python -X utf8 -m unittest -v test_shell_integration.py test_desktop.py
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
