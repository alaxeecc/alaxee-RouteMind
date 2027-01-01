# RouteMind 项目状态

当前面板复用「复制当前代理命令」「启用自动接入」「撤销自动接入」「立即刷新」和「助手管理」。[使用说明](README.md)列出了 PowerShell 5.1 / 7 与 Mihomo 的操作和恢复顺序。

- 助手在本地提供数字端口和策略接口。面板分别显示助手运行状态、核心端口和网页、IDM 策略组的当前节点或故障。
- 启用自动接入时先保存策略快照，应用国内直连和按进程分流，再写入 PowerShell profile。撤销时先恢复原策略。助手安装、升级、启动、回退和卸载由用户操作。
- [Windows 工作流](.github/workflows/windows.yml)构建 `RouteMind-Windows`，在 GitHub 托管环境检查助手生命周期。发布仅通过 `main` 上手动触发工作流并选择 `release=true`。

[路线图](docs/ROADMAP.md)列出验收范围。[早期实验记录](docs/EXPERIENCE_RESULTS.md)保留旧版本的测量条件与结果。
