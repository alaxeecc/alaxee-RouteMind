# RouteMind 26.0

v26 移除 AI 专线/Magpie、网站分档、网页竞速、自动直连、Cloudflare 分档探测和 provider 冲突刷新。助手只负责空闲测速并选择 IDM 下载池；网页、视频、图片由 Smart 决定。覆写标记形状 `REJECT,DIRECT,PASS`，面板/助手/覆写版本均为 26.0 / v26。

当前分支 `fix/simplify-core`：Go、Python、JS 规则测试和 `go vet` 全量通过。分支 CI 只测试/构建，不创建 Release；发布仍需 main 上手动 workflow_dispatch 且 `release=true`。未改动安装中的本机应用，未执行 Release 发布。
