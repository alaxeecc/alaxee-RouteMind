# ALAXEE RouteMind

RouteMind 是配合 Windows 上的 Clash Party / Mihomo 使用的本地测速和选路工具。目标是让网页、视频和下载尽可能稳定、顺畅，不要求用户自己挑节点。

**已发布程序：测速助手 v22 + 覆写 v22；当前工作区源码和内置覆写为未发布的 v24 开发版。** v24 是通过离线回归后的版本迭代，并已生成 Windows amd64 测试候选包 `tools/helper/test-build/routemind-helper-v24-test.zip`；它不是正式发布，真实 Mihomo、Windows / Clash Party 和 IDM 效果仍未验证。仓库中的版本不代表用户电脑已安装或启用。

## 从哪里开始

- **用户安装、查看状态、更新和卸载**：[使用说明](docs/USER_GUIDE.md)
- **整个仓库的现状、模块、风险和待验证问题**：[仓库梳理](docs/REPOSITORY_REVIEW.md)
- **核心规则和选路逻辑审查及改进设计**：[核心选路审查](docs/CORE_ROUTING_REVIEW.md)
- **项目当前检查点**：[PROJECT_STATE.md](PROJECT_STATE.md)
- **关键环境观察与历史教训**：[ENV_FINDINGS.md](docs/ENV_FINDINGS.md)
- **开发与工具说明**：[tools/README.md](tools/README.md)

过时的提案和完整旧版记录已从当前文件中移除；需要追溯时可查看 Git 历史。

## 仓库里有什么

- `overrides/smart-priority.js`：Clash 覆写脚本模板；不含用户连接凭据。
- `tools/helper/`：测速助手的 Go 源码、测试、联调工具及 Windows 程序。
- `tools/diag_readonly.py`：早期只读诊断工具。
- `tools/vps/cf-tunnel-setup.sh`：历史 VPS 隧道部署脚本，不属于日常安装流程。
- `docs/`：用户说明、当前梳理和历史文档。

## 边界

覆写和助手会影响实际流量，不是纯只读工具；它们不直接改写 Clash Party 用户配置文件，但会调用内核接口切换专用组和刷新规则。直连时网站可以看到用户真实 IP。程序数据保存在本机，可能包含节点名、访问过的主机名和连接信息；不要把原始文件、订阅地址或凭据提交到 Git。更多注意事项见[仓库梳理](docs/REPOSITORY_REVIEW.md)。

效果受网站、网络、节点及运行状态影响，不能保证网页一定能打开或所有场景都会加速。项目尚未选择许可证。
