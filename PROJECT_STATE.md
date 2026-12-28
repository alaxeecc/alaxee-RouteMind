# RouteMind 26.6 — 项目状态

状态：Phase 2 收缩为 PowerShell 专用版。

## 当前职责

- 发现正在运行的 Clash Party Mihomo 核心。
- 只读读取 `/configs` 中的 `mixed-port`，无则读取 HTTP `port`。
- 在 `127.0.0.1:47891/shell-port` 提供数字端口。
- 复制当前 PowerShell 会话命令。
- 显式启用和撤销 PowerShell 5.1/7 用户 profile 托管块。
- 保留 profile 编码、签名检测、原子写入、备份和回滚保护。

## 明确不再做

RouteMind 不修改或管理 Clash 的 DNS、TUN、规则、代理组、Smart、LightGBM、数据采集或 sniffer；不管理 IDM、浏览器、测速、下载池、节点选择、连接隔离或网络诊断。

IDM 代理由用户在 IDM 中自行设置。Clash Party 的配置控制权归用户所有。

## 验证

- Go helper tests：通过。
- `go vet`：通过。
- PowerShell profile 测试：通过，使用临时 profile，不修改真实用户配置。
