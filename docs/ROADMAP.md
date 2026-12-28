# RouteMind 路线图

## 当前版本：26.6 PowerShell 专用版

RouteMind 只负责 PowerShell 会话代理的便利管理。Clash Party 负责所有网络策略和配置；IDM 负责自己的代理设置。

## 已交付

- 读取当前 Mihomo 本地代理端口。
- 复制当前窗口 PowerShell 代理命令。
- PowerShell 5.1/7 profile 显式启用与撤销。
- profile 原子写入、备份、签名保护和失败回滚。
- 不写入 Clash 配置，不接管 DNS、TUN、Smart、规则、浏览器或 IDM。

## 不在范围内

网页加速、自动选路、节点测速、下载池、IDM 故障隔离、DNS 分流、sniffer 注入、Smart/数据采集、浏览器规则、网络诊断和任何未经用户确认的配置改写。
