# RouteMind 26.3

v26 移除 AI 专线/Magpie、网站分档、网页竞速、自动直连、Cloudflare 分档探测和 provider 冲突刷新。助手只负责空闲测速并选择 IDM 下载池；网页、视频、图片由 Smart 决定。覆写标记形状 `PASS,DIRECT,REJECT`，面板/助手版本为 26.3，覆写修订为 v26.3。

## 26.3（已合并，未发布）
- 基于 Mihomo warning 日志识别 IDM 下载池明确 dial/connect 失败；同一节点 2 分钟内累计 3 次不同 IDM 源连接失败后，暂时退出下载池 30 分钟。
- 失败节点优先复测；测速成功后解除暂停。TLS 握手失败和远端 HTTP 状态码不属于此日志隔离证据。
- 增加 `/logs` 长连接订阅；HTTP 控制端点使用无总时限流式客户端。
- PR #10 已合并至 main（commit `fbe7c713`），合并后 Windows CI 测试与构建通过。正式 Release 尚未发布。

## 26.1（已发布）

- 下载池评分：超过 24 小时的成绩不参与排名；最近一次测速低于平滑值四分之一（严重掉速）的节点退出正分排序并优先复测；一次失败即不计分；旧数据不参与混合。
- 面板「下载评分」与后台选路同一标准；诊断窗口返回 6 项时快照读取修正。

## 26.2（已发布）

- `RouteMind.js` 在 `dns.enable: true` 时补充 `nameserver-policy`：`geosite:private` → 系统解析，`geosite:cn` → 腾讯/阿里 DoH 直连，`geosite:geolocation-!cn` → Google DoH（8.8.8.8、8.8.4.4）经 `SMART-NEXUS`；`direct-nameserver` 默认补国内 DoH。用户已有条目优先，只补缺失；DNS 关闭、格式异常、无 Smart 分组时降级处理；重复加载幂等。
- 覆写标记改为 `PASS,DIRECT,REJECT`，面板/助手/覆写版本升至 26.2，旧 26.0/26.1 卡片会提示刷新。
- 标记组只能使用内核内置代理名（DIRECT/REJECT/PASS 等）；曾误用 `DNS` 作为成员，被 Smart 内核以 `'DNS' not found` 拒绝加载，已修正。
- 已用隔离 Smart 内核（alpha-smart-1348c4d，临时目录与端口）加载 26.2 覆写生成的配置：启动成功；`huggingface.co`、`cloudflare.com` 经 `SMART-NEXUS` 的 Google DoH 解析成功；`www.baidu.com` 走国内 DoH 直连；`router.lan` 走系统解析返回 NXDOMAIN。
- 背景：2026-12-25 本机对照发现 Windows 与 Mihomo 当前直连 DNS 对 `huggingface.co` 返回的地址 TLS 证书不匹配，而同服务商 DoH 经代理返回的地址通过验证；下载 CDN `us.aws.cdn.hf.co` 各路径一致。

26.3 版本号更新分支基于合并后的 `main`。发布流程仍需 main 上手动 `workflow_dispatch` 并选择 `release=true`；本次版本号更新尚未触发发布，未改动安装中的本机应用。
