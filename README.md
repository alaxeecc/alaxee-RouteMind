# ALAXEE RouteMind

**Personal Adaptive Network Intelligence**  
面向个人网络环境的自适应代理测量、节点评价与智能选路系统。

RouteMind 的目标不是单纯寻找 ping 值最低的代理节点，而是持续测量真实网络表现，理解不同节点在不同时间、目标服务和使用场景下的差异，并在可验证、可回退的前提下，为 Mihomo 代理环境推荐或执行更合适的路由。

> **Project status: Phase 0 / Foundation Ready**  
> 已完成架构关键问题源码级探索（见 `docs/ADR.md`）并落地零外部依赖的只读诊断适配器、双层节点匿名标识与 SQLite WAL 存储基座；尚未启用生产流量自动调度。

## 为什么做这个项目

节点延迟低，不代表持续下载带宽高；某个节点在非高峰时段表现良好，也不代表晚高峰仍然可用。通用 Smart 模型和固定测速排名可能无法完全反映单个用户的运营商、地理位置、目标网站、时段和实际工作负载。

RouteMind 将从用户自己的网络测量数据出发，建立可解释的节点评价体系，并逐步引入个性化学习。

## 核心目标

- 对大量代理节点进行低开销、分层、可控的健康检查与性能测量。
- 分别评估连接成功率、握手耗时、TTFB、持续吞吐量、抖动、丢包和稳定性。
- 学习节点在不同时间段、目的服务和使用场景下的表现变化。
- 为网页浏览、视频播放、大文件下载等场景生成不同的候选线路排名。
- 与 Clash Party / Mihomo 集成；先只读、后影子评估，最终才在用户明确启用后执行选路。
- 以本地数据为默认，避免将订阅链接、节点凭据或访问历史上传到外部服务。

## 基本原则

1. **体验优先于单一延迟指标**：持续吞吐量、稳定性和连接质量必须按场景共同评价。
2. **先测量，再学习**：先建立可靠基线和可解释规则，再评估 LightGBM 或排序模型。
3. **影子模式优先**：新算法先给出建议，与现有 Smart Core 对照，不立即控制真实流量。
4. **最小权限与可回退**：只通过明确配置的本地 Mihomo Controller 接口工作；默认不修改订阅源、规则或系统代理。
5. **避免频繁切换**：通过会话粘性、切换阈值、冷却时间和故障回退降低路由抖动。
6. **不夸大可控范围**：项目只能在当前节点、服务器出口和本地网络能力范围内优化，不能创造额外带宽。

## 首期目标环境

- Windows 11（优先支持）。
- Clash Party 2.0.4 作为首个验证客户端。
- Mihomo 兼容代理核心及其本地 External Controller API。
- 本地 SQLite 数据库；离线分析与训练优先。

客户端和核心版本、API 能力及 Smart Core 配置均须在实现前重新核对，不将某一版本的行为视为永久稳定契约。

## 文档

- [项目提案与总体方案](docs/PROJECT_PROPOSAL.md)
- [技术架构与数据设计](docs/ARCHITECTURE.md)
- [架构决策记录（ADR：最优解推导与源码依据）](docs/ADR.md)
- [分阶段路线图](docs/ROADMAP.md)
- [项目检查点](PROJECT_STATE.md)

## 快速运行（Windows 11 / 跨平台开箱即用）

无需配置 `PYTHONPATH`，也无需安装任何第三方依赖，在仓库根目录直接用 `python routemind.py` 运行（兼容 Python 3.11 – 3.14+）：

```powershell
# 1. 先同步切换到工作分支（若首次克隆在 main 分支）
git fetch origin
git checkout arena/bbd4fde8-alaxee-routemind

# 2. Phase 0：纯只读环境诊断（自动发现 Clash Party Windows Named Pipe，输出自动脱敏）
python routemind.py diagnose --output reports/phase0_baseline.json

# 3. Phase 1（Tier A）：执行受控并发延迟测量 + 被动 /connections 流量速率遥测并写入本地 SQLite WAL
python routemind.py sample --cycles 1

# 4. Phase 2 预备（Tier B）：生成可选、幂等、一键可回退的 Clash Party 本地回环探测旁路脚本
python routemind.py render-bypass --output reports/routemind-probe-bypass.js

# 5. 运行全部单元测试
python -m unittest discover -s tests -p "test_*.py" -v
```

> 若你也喜欢标准包安装方式，可执行一次 `python -m pip install -e .`，之后即可在任意目录直接运行 `routemind diagnose` 或 `python -m routemind diagnose`。

## 当前不做什么

- 不 Fork 或直接修改 Clash Party / Mihomo 内核。
- 不在初始阶段自动切换生产流量。
- 不进行持续的大流量全节点测速。
- 不使用大语言模型承担毫秒级实时选路。
- 不将节点订阅、UUID、密码、控制器密钥或原始访问历史提交到 Git。

## 参考资料

- [Clash Party — Smart Core 使用说明](https://clashparty.org/docs/guide/smart-core)
- [Clash Party — Smart Core 工作原理](https://clashparty.org/docs/guide/smart-core-principles)
- [Mihomo 项目](https://github.com/MetaCubeX/mihomo)

具体实现以届时核实的官方版本和接口定义为准。

## License

尚未选择许可证。许可证确定前，不应假设本项目允许第三方按特定开源条款使用、分发或修改。
