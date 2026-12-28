# RouteMind 26.6 — PowerShell 专用版

RouteMind 只提供 PowerShell 会话代理管理：读取 Clash Party 当前的 `mixed-port`/HTTP `port`，复制当前窗口命令，或显式启用/撤销 PowerShell 5.1/7 profile。它不修改 Clash 配置，也不管理 DNS、TUN、Smart、规则、浏览器或 IDM。

## 使用

1. 打开 Clash Party，确认核心正在运行。
2. 打开 RouteMind，进入「助手管理」并安装/启动助手。
3. 点击「复制当前代理命令」，只为当前 PowerShell 窗口设置代理；或点击「启用自动接入」，让新开的 PowerShell 读取当前端口。
4. 需要恢复时点击「撤销自动接入」。该操作只移除 RouteMind 写入的 profile 块，保留其他内容。

助手在 `127.0.0.1:47891/shell-port` 提供数字端口接口，使用 Mihomo `/configs` 只读获取 `mixed-port`，没有时回退到 HTTP `port`。核心未运行或端口无效时不会覆盖原环境。

PowerShell profile 块设置 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY`，以及 `Invoke-WebRequest`/`Invoke-RestMethod` 默认代理。它不会修改系统代理、TUN、DNS、Clash 规则、Smart 设置或 IDM 设置。IDM 使用什么代理由 IDM 自己管理。

## 构建与测试

Windows 需要 Go 1.22+、Python 3.11+（含 Tk）和 PyInstaller。在项目根目录运行：

```powershell
python -m pip install pyinstaller
.uild.ps1
go -C tools/helper test ./...
go -C tools/helper vet ./...
python -X utf8 -m unittest -v test_shell_integration.py test_updater.py
```

构建产物为 `dist\RouteMind.exe`。PowerShell profile 的完整回归测试位于 `test_shell_integration.py`；它使用临时目录，不修改真实用户 profile。

## 旧版环境

Phase 1 已停用旧的 `RouteMind.js` 覆写。若旧卡片仍存在，请在 Clash Party 覆写页保持停用，不要重新启用。RouteMind 26.6 不再提供该脚本或 `DNS-off.js`。
