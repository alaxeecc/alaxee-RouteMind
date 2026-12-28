# RouteMind — 项目状态

状态：v26.6 已发布；下一阶段目标为改善下载、网页、媒体和 PowerShell 的整体使用体验。

详细方案见 [`docs/EXPERIENCE_PLAN.md`](docs/EXPERIENCE_PLAN.md)。当前只完成方案制定，尚未恢复旧的测速、下载池、网页策略或自动选路实现。

## 当前 v26.6 能力

- 发现正在运行的 Clash Party Mihomo 核心。
- 只读读取 `/configs` 中的 `mixed-port`，无则读取 HTTP `port`。
- 在 `127.0.0.1:47891/shell-port` 提供数字端口。
- 复制当前 PowerShell 会话命令。
- 显式启用和撤销 PowerShell 5.1/7 用户 profile 托管块。
- 保留 profile 编码、签名检测、原子写入、备份和回滚保护。

## 下一阶段总目标

RouteMind 通过真实体验测量、场景化排名、影子对照和用户可控的专用策略组，改善网页、媒体、IDM/浏览器下载以及 PowerShell 会话的使用体验。实施顺序为：只读基线 → 分级测量 → 可解释推荐 → 影子模式 → 受控路由 → 真实环境对照发布。

Clash Party / Mihomo 继续负责连接和转发；RouteMind 不与 Smart Core 无协调地控制同一组。所有影响流量的能力都必须有预算、预览、备份、回滚、暂停和紧急停止。

## 当前明确不做

RouteMind 不修改或管理 Clash 的 DNS、TUN、规则、代理组、Smart、LightGBM、数据采集或 sniffer；不管理 IDM、浏览器、测速、下载池、节点选择、连接隔离或网络诊断。

在 Phase 0 完成环境基线和恢复清单之前，不恢复历史测速、下载池、网页覆写、DNS/TUN 管理、自动选路或模型功能。历史实现只能作为审查资料，不能直接合并。

IDM 代理由用户在 IDM 中自行设置；未来若提供下载场景优化，也必须通过明确的专用策略和用户授权完成。Clash Party 的原有配置控制权归用户所有。

## 验证

- Go helper tests：通过。
- `go vet`：通过。
- PowerShell profile 测试：通过，使用临时 profile，不修改真实用户配置。
- 体验提升方案：已制定，见 `docs/EXPERIENCE_PLAN.md`。
