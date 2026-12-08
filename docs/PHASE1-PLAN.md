# Phase 1 — 只读最小实现计划

## 已实现的第一批

- Windows Clash Party 动态命名管道发现：只在恰有一个匹配时连接；每次请求重新发现。多个候选时拒绝猜测。命名规则属于 Clash Party 实现细节，并非稳定公开 API；管道名称不能认证对端，存在本机伪造风险。
- HTTP over pipe 仅发 GET，有限大小与超时；不输出原始响应。版本、代理条目数、可选本机节点名称和单次指定节点 delay。
- 单次 delay 请求会通过节点访问 `http://www.gstatic.com/generate_204`，可能产生费用/流量；用户手动执行。不修改组选择，但不承诺内核内部统计不变。
- `sample` 命令按用户指定顺序测同一节点 1–10 次（默认 3 次、间隔 5 秒），仅在本次进程中计算中位数，不自动启动或保存结果。HTTP 408/504 作为超时响应计数，不归因于节点；其他 API/管道错误直接终止。限制仅作用于单次命令，不构成跨进程全局预算。
- SQLite 迁移入口为空骨架，不自动创建数据库、不保存节点或流量。后续应先设计脱敏、留存、版本化迁移及 WAL 恢复策略。

## 边界和待办

- Windows 真实内核上 CLI `version`、`nodes` 和单次 Vless 节点延迟均成功（Clash Party 2.0.5，Smart alpha-smart-6a80483，37 个条目，延迟 1506 ms），Windows pytest 8 项通过；`sample` 命令实机完成 3 次、成功 3 次、HTTP 408/504 计数 0、中位数 1478 ms。超时取消及其他故障场景尚需实机验证。
- 多实例支持、断线重试、TCP 控制器鉴权、安全身份验证与权限模型待设计；不因动态管道不可用自动降级到未验证的 TCP。
- 不切换任何代理组，不复用现有 `RM-测速`；不读写 Clash Party 配置。专用测试通道、流量路径与 Smart 覆写持久性留待后续验证。
- 连接隐私模型、采集、存储、定时任务、排名与 UI 均尚未实现。
- 仓库已生成 `uv.lock`，使用 `uv sync --locked` 校验锁文件；Windows 下锁定依赖的安装仍需实机验证。模拟测试覆盖管道缺失、多实例、超时取消与句柄关闭，但不能取代 Windows 实际故障验证。

## Windows 开发验证

需要 Python 3.12 或 3.13 和 uv。于仓库目录执行：

```powershell
uv sync --locked --group dev
uv run pytest -q
uv run routemind version
uv run routemind nodes
# 仅本机显示名称，分享输出前检查敏感内容：
uv run routemind nodes --show-names
# 手动指定一个节点；会访问测试地址并产生少量流量：
uv run routemind delay '节点名称'
# 同一节点手动测 3 次，间隔 5 秒；不持久化结果：
uv run routemind sample '节点名称'
```

以上命令只适用于获取了当前项目文件的 Windows 开发环境，尚非已打包安装程序。不要分享节点名称、凭据或完整代理列表。
