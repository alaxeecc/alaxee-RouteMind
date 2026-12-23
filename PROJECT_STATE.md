# RouteMind 25.2

2026-12-23：基于 main 提升至 25.2，RouteMind.js 对 Smart 组启用 LightGBM 和 collectdata。采集数据由 Mihomo 写入配置目录，留在本机供后续分析；尚未训练或验证新的模型效果。

v25.2 用隐藏标记形状 `REJECT,DIRECT,PASS` 区别 v25.1，面板和助手据此提示正式更新及 RouteMind.js 刷新。普通分支 CI 只测试/构建，不创建 Release，因此软件内更新不会看到它；发布仍需 main 上手动 workflow_dispatch 并选择 release=true。

AI 专线地区筛选已在提交 3023ce5 合并 main，main CI 通过。本次数据采集和更新修复在分支 `fix/enable-smart-collection` 上；待推送并通过 GitHub CI。没有改动安装中的本机应用；未执行 Release 发布。
