# RouteMind 26.4

v26 移除 AI 专线/Magpie、网站分档、网页竞速、自动直连、Cloudflare 分档探测和 provider 冲突刷新。助手只负责空闲测速并选择 IDM 下载池；网页、视频、图片由用户规则和现有系统兜底决定。26.4 覆写标记形状 `PASS,REJECT,DIRECT`，可识别 26.0–26.3 旧标记，面板/助手版本为 26.4。

## 26.4（开发中）

- 纯 IP 入站的 HTTP Host/TLS SNI 实际 SOCKS 回环集成测试已通过：隔离 Mihomo Meta（固定 revision）+ 临时端口，以 IP SOCKS 连接成功恢复到测试域名与用户域名策略；配置规则与内嵌覆写源一致性纳入测试。
- PowerShell 自动接入为显式 opt-in：面板可安装/撤销 Windows PowerShell 5.1 / PowerShell 7 AllHosts profile；只请求 loopback 数字端口，保留环境与用户 profile，备份并事务回滚。会话脚本和 profile 使用直接 loopback，不使用系统代理，不改 TUN。profile 自动加载受本机 PowerShell 执行策略影响。
- Web/PowerShell 进程路由放在用户策略之后、通用 geosite fallback 之前；只在 terminal fallback 是可用代理组时生成。fallback 组变化时重建完整 RouteMind 进程规则块；DIRECT/REJECT 等终端目标不被 Smart 组替代。内网 IP/domain 直连优先。
- 自动测试覆盖规则幂等、源/内嵌一致、配置版本识别、PowerShell profile 和本地代理真实请求。最新完整 Python 回归、Go 回归和规则回归均已通过；`test_shell_integration.py` 目前为 37 项。
- `go test` 隔离 Mihomo 内核还验证了 Windows PowerShell 5.1/PowerShell 7 的真实请求、Edge 隔离 profile 以及 HTTP Host/TLS SNI 恢复；最近一次 Edge 合成媒体结果为页面约 29 ms、图片 `[96,64]`、视频 `[160,90]`、播放约 1.16 秒且 0 丢帧。它们只证明隔离集成链路，不代表生产站点体验。
- 已修复 26.3 IDM 失败归因的生产缺口：Smart Mihomo `/proxies` 的普通出站不返回 `server`/`port`，助手现在读取当前 Clash Party 生成配置及本地 proxy-provider 文件来做节点端点映射；重复名称或缺失/损坏配置均 fail closed，不把 TLS/HTTP 状态码当作隔离证据。新增真实 Smart `/proxies` 形状回归和端点解析回归。
- 已在当前运行的可移植 Clash Party 上只读验证：命名管道可解析到实际 `work/config.yaml`，解析该配置与 3 个本地订阅源共 127 个节点端点并与 PyYAML 结果逐项一致；未修改实际配置或代理设置。
- 仍未在用户当前环境验收实际 IDM 大文件/206 续传及生产网页、视频、图片体验；也未把隔离合成指标当作生产结论。旧签名 URL 的 HTTP 403 与 TLS/connect 失败仍需真实环境分别观察。

## 26.3（已发布）
- 基于 Mihomo warning 日志识别 IDM 下载池明确 dial/connect 失败；同一节点 2 分钟内累计 3 次不同 IDM 源连接失败后，暂时退出下载池 30 分钟。
- 失败节点优先复测；测速成功后解除暂停。TLS 握手失败和远端 HTTP 状态码不属于此日志隔离证据。
- 增加 `/logs` 长连接订阅；HTTP 控制端点使用无总时限流式客户端。
- PR #10 已合并至 main（commit `fbe7c713`），26.3 正式 Release 已发布。

## 26.1（已发布）

- 下载池评分：超过 24 小时的成绩不参与排名；最近一次测速低于平滑值四分之一（严重掉速）的节点退出正分排序并优先复测；一次失败即不计分；旧数据不参与混合。
- 面板「下载评分」与后台选路同一标准；诊断窗口返回 6 项时快照读取修正。

## 26.2（已发布）

- `RouteMind.js` 在 `dns.enable: true` 时补充 `nameserver-policy`：`geosite:private` → 系统解析，`geosite:cn` → 腾讯/阿里 DoH 直连，`geosite:geolocation-!cn` → Google DoH（8.8.8.8、8.8.4.4）经 `SMART-NEXUS`；`direct-nameserver` 默认补国内 DoH。用户已有条目优先，只补缺失；DNS 关闭、格式异常、无 Smart 分组时降级处理；重复加载幂等。
- 覆写标记改为 `PASS,DIRECT,REJECT`，面板/助手/覆写版本升至 26.2，旧 26.0/26.1 卡片会提示刷新。
- 标记组只能使用内核内置代理名（DIRECT/REJECT/PASS 等）；曾误用 `DNS` 作为成员，被 Smart 内核以 `'DNS' not found` 拒绝加载，已修正。
- 已用隔离 Smart 内核（alpha-smart-1348c4d，临时目录与端口）加载 26.2 覆写生成的配置：启动成功；`huggingface.co`、`cloudflare.com` 经 `SMART-NEXUS` 的 Google DoH 解析成功；`www.baidu.com` 走国内 DoH 直连；`router.lan` 走系统解析返回 NXDOMAIN。
- 背景：2026-12-25 本机对照发现 Windows 与 Mihomo 当前直连 DNS 对 `huggingface.co` 返回的地址 TLS 证书不匹配，而同服务商 DoH 经代理返回的地址通过验证；下载 CDN `us.aws.cdn.hf.co` 各路径一致。

26.4 开发分支基于 `v26.3` 发布后的 `main`（`76dcfc1`）。发布流程仍需 main 上手动 `workflow_dispatch` 并选择 `release=true`；当前分支构建不是正式 Release，未改动安装中的本机应用。
