# ALAXEE RouteMind

**Personal Adaptive Network Intelligence**  
面向个人网络环境的自适应代理测量、节点评价与智能选路系统。

RouteMind 的目标不是单纯寻找 ping 值最低的代理节点，而是持续测量真实网络表现，理解不同节点在不同时间、目标服务和使用场景下的差异，并在可验证、可回退的前提下，为 Mihomo 代理环境推荐或执行更合适的路由。

> **项目状态：Phase 1 手动测量预览，尚非正式产品。**  
> 已实现本地桌面和命令行的手动延迟测量、有限对照及可选本地汇总；不自动调度或切换代理组。早期命令行在用户实际环境测过，后续新功能仍需集中实测。影子评价、场景排名和自动选路尚未实现。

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
- Clash Party **2.0.5** 作为当前用户环境的验证客户端。
- Mihomo Smart 兼容核心；当前使用 Clash Party 的动态 Windows 命名管道访问 API，不假设 TCP 控制器可用。
- 本地 SQLite 数据库；离线分析与训练优先。
- 实现语言与形态：Python 3.12–3.13 的 Windows 本地应用（见 ADR-002）；无对外提供的本地 API 服务。

客户端和核心版本、API 能力及 Smart Core 配置均须在实现前重新核对，不将某一版本的行为视为永久稳定契约。

## 文档

- [项目提案与总体方案](docs/PROJECT_PROPOSAL.md)
- [技术架构与数据设计](docs/ARCHITECTURE.md)
- [分阶段路线图](docs/ROADMAP.md)
- [ADR-001 受控探测通道设计](docs/ADR-001-PROBE-CHANNEL.md)
- [ADR-002 技术栈与仓库布局](docs/ADR-002-STACK-AND-LAYOUT.md)
- [ADR-003 统一选路和分阶段迁移](docs/ADR-003-UNIFIED-ROUTING-STRATEGY.md)
- [ADR-004 手动对照的逐轮证据](docs/ADR-004-MANUAL-ROUND-EVIDENCE.md)
- [Phase 1 当前实现与验证边界](docs/PHASE1-PLAN.md)
- [只读环境诊断清单（Phase 0）](docs/ENV_DIAGNOSIS_CHECKLIST.md)
- [项目检查点](PROJECT_STATE.md)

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

### Phase 1 开发预览

Windows 命名管道适配器只发送 GET 请求；手动延迟测试仍会产生少量网络流量，并可能影响内核内部统计。早期版本已在用户 Windows 的真实内核上验证版本、节点读取、单次与重复测量及一条汇总的保存读取；**当前版本的新保护、桌面界面和其他目标仍需用户实测**。

Windows 自动化已在模拟内核下验证管道、互斥、部分桌面流程，并构建、打开和关闭过预览程序；这不等于真实环境联调或界面视觉验收。当前没有可下载的正式 EXE；测试源码包见 [`artifacts/RouteMind-phase1-preview.zip`](artifacts/RouteMind-phase1-preview.zip)。使用方法、隐私边界和待办见 [Phase 1 计划](docs/PHASE1-PLAN.md)。不自动修改 Clash Party 配置或切换代理组。
