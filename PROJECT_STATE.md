# RouteMind 26.5 — 项目状态

**状态：26.5 版本已完成开发、验证、合并和正式发布。** 当前 `main` 与 `origin/main` 对齐，发布标签为 `v26.5`，Release：<https://github.com/alaxeecc/alaxee-RouteMind/releases/tag/v26.5>。

## 26.5 已交付

- IDM 下载池：从明确归因的节点 dial/connect 失败中立即隔离对应节点 30 分钟；节点测速成功后可恢复。只把明确的拨号失败作为隔离证据，不把 TLS 握手或 HTTP 状态码误判为节点拨号失败。
- 节点归因：兼容 Smart `/proxies` 不暴露 server/port 的情况，从当前生成配置和 provider 数据解析端点；严格节点名后缀解析作为旧 provider 快照回退，歧义时不猜测归属。
- 版本与交付：面板/helper 版本 26.5；正式 Windows Release 已由 main 上的发布工作流构建并上传。
- 修复了 Windows 隔离内核集成测试的 TCP/UDP 端口挑选问题，避免 Windows 排除端口导致的间歇性 CI 失败。

## 验收证据

- 关 TUN、经 `127.0.0.1:7890`，IDM 完整下载 988,097,824 字节；期间节点拨号超时被新 helper 隔离，下载随后完成。实测临时文件已删除。
- Windows PowerShell 5.1、PowerShell 7 和 CMD 中的 `curl.exe` 均验证可走代理；PowerShell 自动配置仍为用户显式启用功能，CMD/外部程序需继承代理环境变量或自行指定代理。
- Go tests、`go vet`、Python 71 tests/113 subtests、规则 E2E 通过；main 发布 CI 还通过隔离 Mihomo + PowerShell + Edge 集成、安装/升级恢复和构建。
- 浏览器生产站点没有做单独的实时会话验收；Edge 集成结果仅证明隔离测试链路，不代表特定生产网站、账号或网络下的体验。

## 版本与仓库

- `v26.5` 发布目标：`f408e9fab1e13058635c9a5c08e31c72e7a675dd`。
- 相关提交：`ec2f795`（IDM 失败隔离）、`e589d8d`（26.5 版本号与文档）、`88fad75`（Windows 集成测试端口修正）。
- 当前未发现与 26.5 已交付范围相关的开放 Issue。GitHub 上仍有开放 PR #1（旧 Phase 0–1 / Tier A/B 方案）；它不属于 26.5 的当前产品范围，且其旧功能设想与现行 v26 范围不一致，需维护者决定关闭或重新定义，不能算作本版本未完成代码。
- 工作区有未跟踪的 `fix-ci-switch/`，本次未检查、未修改、未纳入发布；不据其内容判断项目是否完成。
- 早期架构与提案文档已移入 `docs/archive/` 并加注归档状态，当前范围以本文件、README 和 `docs/ROADMAP.md` 为准。

## 结论与边界

26.5 版本交付项已完成；本文件不宣称整个产品从此没有任何可新增功能。`docs/ROADMAP.md` 将区分已交付范围与尚未承诺的可选后续方向。当前没有已确认、阻塞 26.5 发布的开发项。
