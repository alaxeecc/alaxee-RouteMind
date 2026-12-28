# RouteMind — 整体使用体验优化

RouteMind 的总体目标是改善网页、媒体、IDM/浏览器下载和 PowerShell 的整体使用体验。当前 `v26.6` 已发布，保留 PowerShell 会话代理管理；下一阶段将按 [`docs/EXPERIENCE_PLAN.md`](docs/EXPERIENCE_PLAN.md) 先建立只读环境基线，再逐步恢复真实体验测量、场景化排名、影子对照和用户可控的专用策略。

当前不是“已完成自动选路”的版本。旧的测速、下载池、网页覆写和诊断实现已移除，历史分支只作为恢复资料；在 Phase 0 验收前不会直接恢复或修改用户的 Clash 配置。

## 当前 v26.6 使用

1. 打开 Clash Party，确认核心正在运行。
2. 打开 RouteMind，进入「助手管理」并安装/启动助手。
3. 点击「复制当前代理命令」，只为当前 PowerShell 窗口设置代理；或点击「启用自动接入」，让新开的 PowerShell 读取当前端口。
4. 需要恢复时点击「撤销自动接入」。该操作只移除 RouteMind 写入的 profile 块，保留其他内容。

助手在 `127.0.0.1:47891/shell-port` 提供数字端口接口，使用 Mihomo `/configs` 只读获取 `mixed-port`，没有时回退到 HTTP `port`。核心未运行或端口无效时不会覆盖原环境。

PowerShell profile 块设置 `HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY`，以及 `Invoke-WebRequest`/`Invoke-RestMethod` 默认代理。当前版本不会修改系统代理、TUN、DNS、Clash 规则、Smart 设置或 IDM 设置。IDM 使用什么代理由 IDM 自己管理。

## 下一阶段

目标不是把所有流量压成一个“最佳节点”，而是分别改善网页、媒体和下载场景。每项建议都应说明测量目标、时间、样本量、失败分类和置信度；任何自动路由都必须只作用于专用组，并有预算、会话粘性、冷却、回退和紧急停止。

开发顺序：环境基线 → 只读观测 → 分级测量 → 场景化排名 → 影子模式 → 受控路由 → 真实环境对照发布。完整计划、验收标准和风险控制见 `docs/EXPERIENCE_PLAN.md`。

## 构建与测试

Windows 需要 Go 1.22+、Python 3.11+（含 Tk）和 PyInstaller。在项目根目录运行：

```powershell
python -m pip install pyinstaller
./build.ps1
go -C tools/helper test ./...
go -C tools/helper vet ./...
python -X utf8 -m unittest -v test_shell_integration.py test_updater.py
```

构建产物为 `dist\RouteMind.exe`。PowerShell profile 的完整回归测试位于 `test_shell_integration.py`；它使用临时目录，不修改真实用户 profile。

## 旧版环境

Phase 1 已停用旧的 `RouteMind.js` 覆写。若旧卡片仍存在，请在 Clash Party 覆写页保持停用，不要重新启用。RouteMind 26.6 不再提供该脚本或 `DNS-off.js`。
