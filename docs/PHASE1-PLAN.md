# Phase 1 — 只读最小实现计划

## 已实现的第一批

- Windows Clash Party 动态命名管道发现：只在恰有一个匹配时连接；每次请求重新发现。多个候选时拒绝猜测。命名规则属于 Clash Party 实现细节，并非稳定公开 API；管道名称不能认证对端，存在本机伪造风险。
- HTTP over pipe 仅发 GET，有限大小与超时；不输出原始响应。版本、代理条目数、可选本机节点名称和单次指定节点 delay。
- 单次 delay 请求会通过节点访问 `http://www.gstatic.com/generate_204`，可能产生费用/流量；用户手动执行。不修改组选择，但不承诺内核内部统计不变。
- SQLite 迁移入口为空骨架，不自动创建数据库、不保存节点或流量。后续应先设计脱敏、留存、版本化迁移及 WAL 恢复策略。

## 边界和待办

- 尚未在 Windows 真实内核上测试 Python 实现；此前只有 PowerShell 探测成功。先进行本机集成验证，再扩大使用。
- 多实例支持、断线重试、TCP 控制器鉴权、安全身份验证与权限模型待设计；不因动态管道不可用自动降级到未验证的 TCP。
- 不切换任何代理组，不复用现有 `RM-测速`；不读写 Clash Party 配置。专用测试通道、流量路径与 Smart 覆写持久性留待后续验证。
- 连接隐私模型、采集、存储、定时任务、排名与 UI 均尚未实现。
- 当前沙箱缺少 Python 3.12/3.13，获取解释器受网络限制，`uv.lock` 尚未生成。请在有目标解释器的环境运行 `uv lock` 并提交后再使用锁定安装；不得视为依赖已锁定。

## Windows 开发验证

需要 Python 3.12 或 3.13 和 uv。于仓库目录执行：

```powershell
uv lock
uv sync --group dev
uv run pytest -q
uv run routemind version
uv run routemind nodes
# 仅本机显示名称，分享输出前检查敏感内容：
uv run routemind nodes --show-names
# 手动指定一个节点；会访问测试地址并产生少量流量：
uv run routemind delay '节点名称'
```

以上命令只适用于获取了当前项目文件的 Windows 开发环境，尚非已打包安装程序。不要分享节点名称、凭据或完整代理列表。
