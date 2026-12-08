# 技术架构与数据设计

- 状态：Proposed
- 目标平台：Windows 11
- 首期集成对象：Clash Party 2.0.4 / Mihomo-compatible core

## 1. 总体结构

> 关键技术决策与源码核查依据详见 [架构决策记录 (ADR)](ADR.md)。

```text
┌───────────────────────────────────────────────────────────────────┐
│                         ALAXEE RouteMind                          │
│                  (Python 3.11+ Modular Package)                   │
├───────────────────────────────────────────────────────────────────┤
│  CLI / Read-Only Diagnose / Future UI                             │
│       │                                                           │
│  Application Service                                              │
│       ├── Mihomo Transport & Read-Only Adapter                    │
│       │     ├── Windows Named Pipe (\\.\pipe\MihomoParty\*)       │
│       │     └── Loopback HTTP (127.0.0.1 / ::1) + Unix Socket     │
│       ├── Dual-Layer Node Identity (Exact HMAC + Lineage HMAC)    │
│       ├── Network Context Detector & DIRECT Baseline              │
│       ├── Probe Scheduler & Budget Guard                          │
│       │     ├── Tier A: Passive /connections + /proxies/delay     │
│       │     └── Tier B: Dedicated Loopback Probe Listener (opt-in)│
│       ├── Observation Store (SQLite WAL)                          │
│       ├── Feature & Statistics Engine                             │
│       ├── Scenario Ranker                                         │
│       ├── Model Evaluation / Training (later, LightGBM)           │
│       └── Route Policy & Safety Controller (later)                │
└───────────────────────┬───────────────────────────┬───────────────┘
                        │ Control Plane (IPC/Local) │ Data Plane (Tier B, 127.0.0.1 only)
                        ▼                           ▼
              Clash Party / Mihomo API     Hidden Probe Listener (__routemind_probe)
                        │                           │
                        └─────────────┬─────────────┘
                                      ▼
                            Proxy Nodes / Groups
```

## 2. 模块职责

### 2.1 Mihomo Adapter

负责发现并读取代理核心能力、代理节点、代理组、当前选择、连接状态以及 Smart Core 权重缓存（如 `GET /group/weights` 与 `GET /group/{name}/weights`）。API 路径、字段及可写行为必须以运行时版本能力探测为准，不能仅凭静态假设。

实现要求：

- **双模本地传输（ADR-001）**：在 Windows 11 上优先发现并连接 Clash Party 默认启用的 Named Pipe（`\\.\pipe\MihomoParty\mihomo-{admin|user}-*`），无须用户修改配置开启 TCP 端口；当配置了 `external-controller` 时支持回退至本地 Loopback HTTP（`127.0.0.1` / `::1`）或 Unix Domain Socket。
- 默认只读；写操作在独立接口中隔离。
- Secret 由系统凭据存储、环境变量或受保护本地配置提供，禁止硬编码和日志输出；Named Pipe 路径中的系统用户名在诊断报告中自动脱敏。
- 代理名称可能含空格、特殊字符或动态倍率后缀，内部采用**双层匿名标识（ADR-003）**：`node_key_exact` 用于精确映射，`node_lineage_id` 用于跨订阅微调的折减历史先验继承。
- 当核心不可用、API 不兼容或鉴权失败时，停止调度，不影响代理核心本身。

### 2.2 Probe Scheduler

统一管理探测队列、优先级、并发度、冷却、带宽预算和取消操作。全量节点不能同时做重型测速。

探测任务要记录：开始/结束时间、目标、协议、字节数、超时、状态、重试次数和测量方法版本。

### 2.3 Probe Adapters 与三层通道策略（ADR-002）

为保证**对生产流量零干扰**且**绝不接触节点凭据**，探测通道分为两个递进层级：

- **Tier A（零配置纯只读层，Phase 0–1 默认）**：
  - **Passive Telemetry**：读取 `/connections` 快照或流，提取真实连接实际落地的节点链（`chains`）、目标 ASN/Geo、累计流量及内核维护的滑动窗口速率峰值（`maxDownloadRate` / `maxUploadRate`），并结合 `/group/weights` 读取 Smart Core 权重缓存。
  - **Active Delay Baseline**：通过 Controller `GET /proxies/{name}/delay`（及 Provider healthcheck）执行多目标轻量可达性与 RTT 探测，同时采集 `DIRECT` 基线。
- **Tier B（专用旁路探测层，Phase 2+ 可选启用）**：
  - 通过幂等、可一键撤销的旁路配置挂载仅监听 `127.0.0.1` 的专用 Mihomo `listener`（利用 Mihomo 原生 `SpecialProxy` 绑定隐藏组 `__routemind_probe`，短路业务规则，完全不影响用户日常流量）。
  - **Handshake & HTTPS Probe**：经旁路入口测量单候选节点的 TCP 建立、TLS 握手、TTFB、HTTP 状态和响应体校验。
  - **Throughput Probe**：经旁路入口对少量候选节点执行受控字节/时长上限的下载测速，按有效接收字节数除以测量时间计算吞吐量；丢弃不完整、缓存异常或响应长度不符的样本；始终与同一周期下的 `DIRECT` 基线对照。

不同目标端点不能混为同一种基准。目标端点清单必须有标签、区域/ASN 信息（若可可靠获取）、最大负载和健康状态。

### 2.4 Observation Store

首期采用本地 SQLite，强制启用 **`WAL`（Write-Ahead Logging）并发模式、`NORMAL` 同步级别、`FOREIGN_KEYS = ON` 与 `busy_timeout`**，确保后台采样写入与 CLI/分析查询互不阻塞。数据库文件、本地盐值、模型、导出文件和运行日志默认不进入 Git（由根目录 `.gitignore` 严格拦截）。

### 2.5 Feature & Statistics Engine

为节点和节点-目标组合计算滚动窗口统计：中位数、分位数、成功率、抖动、吞吐波动、最近样本年龄、样本量和置信区间/置信等级。

不得把不同目标、不同测试大小、不同网络接口或不同测试方法的样本直接混成一个排名。

### 2.6 Scenario Ranker

首期用确定性规则计算可解释的场景排名。输入为当前可行候选、相关窗口统计、用户场景权重和约束；输出候选列表、分项指标、置信度、淘汰原因及推荐理由。

输出不应只有一个无解释的分数。对冲突指标应保留分项和 Pareto 信息，避免某一维度的极端值掩盖其他严重缺陷。

### 2.7 Model Pipeline（后续）

候选模型：LightGBM 回归、二分类或 Learning-to-Rank。训练数据来自本地观测与明确的场景标签。模型必须版本化，并保存训练窗口、特征 schema、代码版本、验证结果和回滚目标。

模型验证采用按时间切分的数据，避免将同一短期网络状态随机分配进训练集和测试集。离线结果未优于规则基线前，不部署到实时选路。

### 2.8 Route Policy Controller（后续）

将推荐结果转为受保护的 Selector 选择请求。必须有 dry-run、手动锁定、冷却、滞回、最大切换次数、故障回退和紧急禁用能力。

同一代理组只允许一个决策主体控制。RouteMind 不应与 Clash Party Smart Core 同时争抢同一个组。

## 3. 建议的数据实体

### `network_contexts`

| 字段 | 含义 |
|---|---|
| `network_context_id` | 本机网络环境匿名指纹（HMAC：接口类型 + 网关特征 + Mihomo 模式/TUN 状态） |
| `mihomo_mode` | `rule` / `global` / `direct` |
| `tun_enabled` | TUN 模式是否开启 |
| `first_seen_at` / `last_seen_at` | 首次和最近活跃时间 |

### `nodes`

| 字段 | 含义 |
|---|---|
| `node_id` | 精确匿名稳定 ID（`node_key_exact`，HMAC-SHA256 加本机随机盐） |
| `lineage_id` | 归一化谱系匿名 ID（`node_lineage_id`，剥离动态倍率/流量后缀后加盐 HMAC） |
| `display_name_local` | 可选，仅本机展示，导出报告时强制擦除 |
| `proxy_type` | 代理协议类型（如 `vless`、`trojan`、`hysteria2`、`direct`），不存凭据 |
| `provider_tag` | 用户自定义分组或 Provider 匿名标签，可为空 |
| `first_seen_at` / `last_seen_at` | 首次和最近发现时间 |
| `is_enabled` | 是否参与候选 |

### `probe_targets`

| 字段 | 含义 |
|---|---|
| `target_id` | 目标 ID |
| `label` | 目标用途标签 |
| `url_template` | 仅限安全配置的测试端点模板；不得带用户凭据 |
| `target_group` | 服务 / 区域 / ASN 等分类 |
| `max_payload_bytes` | 单次最大测试字节数 |
| `enabled` | 是否启用 |

### `probe_samples`

| 字段 | 含义 |
|---|---|
| `sample_id` | 样本主键 |
| `observed_at` | UTC 时间戳 |
| `network_context_id` | 采样时所属的本机网络环境画像 ID（防跨网污染） |
| `node_id` | 匿名节点 ID（含 `DIRECT` 基线节点） |
| `target_id` | 测试目标 ID |
| `scenario` | web / video / download / general 等 |
| `probe_kind` | delay_urltest / passive_conn / handshake / https / throughput |
| `success` | 是否成功 |
| `failure_code` | 规范化失败原因，可为空 |
| `connect_ms` | 连接建立耗时（可空） |
| `tls_ms` | TLS 建立耗时（适用时，可空） |
| `ttfb_ms` | 首字节时间（适用时，可空） |
| `rtt_ms` | 往返时延 / URLTest 耗时（适用时，可空） |
| `jitter_ms` | 抖动估计（适用时，可空） |
| `loss_ratio` | 预留可空（Nullable）：仅在具备真实丢包/重传率观测来源时填写，严禁填 0 冒充 |
| `bytes_received` | 有效接收字节数 |
| `duration_ms` | 测量持续时间 |
| `throughput_mbps` | 测量吞吐量 |
| `method_version` | 探测算法版本 |

### `route_decisions`

记录影子推荐或真实切换：决策时间、场景、当前节点、推荐节点、触发原因、置信度、策略版本、是否执行、执行结果和回滚状态。

### `model_runs`

记录模型版本、训练窗口、训练数据快照标识、特征版本、模型文件哈希、验证指标和部署状态。模型文件本身不一定提交到 Git；需另行决定管理方式。

## 4. 指标定义与质量控制

- 吞吐量：`有效接收字节数 × 8 / 有效测量秒数`，统一输出 Mbps；必须记录字节数和持续时间。
- 成功率：成功样本数 / 有效尝试数；展示样本量与时间窗口。
- TTFB：从请求发出到首个响应字节的时间；DNS/TCP/TLS 耗时应尽可能拆分，避免归因混乱。
- 抖动：按明确方法从连续延迟样本计算，方法版本必须记录。
- 丢包：只能在探测方法确实能测得丢包时报告，不能用连接失败率冒充 IP 丢包率。
- 稳定性：结合吞吐波动、失败率、断连和高分位延迟，不仅看均值。

任何无法可靠测量的指标必须标记为 unavailable，而不是估算成零。

## 5. 场景评分与置信度

首期评分流程：

1. 硬约束过滤：节点不可用、近期失败过多、样本不足、场景不适配。
2. 对同类目标和相同方法的样本做滚动聚合。
3. 分别计算场景相关指标，不跨场景复用固定权重。
4. 对新鲜度和样本量计算置信度；低置信度结果只作为候选，不直接触发切换。
5. 输出 Top-N、分项原因、时间范围、样本量和不确定性。

权重和阈值通过基线实验校准，避免项目开始前凭直觉设定固定比例。

## 6. 探测预算

预算至少包括：

- 全局和单节点最大并发数；
- 每种探测的时间间隔与失败退避；
- 单节点/单时段最大下载测试字节数；
- 全局每日主动测速流量上限；
- 用户手动暂停和省流量模式；
- 前台实际下载期间自动降低或暂停背景测速的策略。

所有重型测试必须能被取消，探测故障不能影响现有代理流量。

## 7. 安全边界

- Controller 仅连接 `127.0.0.1` / `::1` 等 loopback 地址。
- 不接受任意远程 Controller URL；除非用户显式配置并通过额外安全评估。
- Secret 不进入源码、文档、日志、崩溃转储或 Git 历史。
- 日志默认不记录完整 URL query、访问路径或用户请求内容。
- 导出前对节点名、目标和网络标识脱敏。
- 自动切换保持关闭，直到影子验证和用户确认完成。

## 8. 主要接口边界

内部定义抽象接口，而不是让所有业务模块直接依赖 Mihomo：

```text
ProxyProvider
  list_proxies()
  list_groups()
  get_group_state(group_id)
  get_connections()
  get_smart_weights(group_id)       # optional capability
  select_proxy(group_id, proxy_id)  # write capability, disabled by default

ProbeProvider
  run_health_probe(node, target)
  run_https_probe(node, target)
  run_throughput_probe(node, target, budget)

RankingProvider
  rank(nodes, scenario, context) -> RankedCandidate[]

DecisionProvider
  evaluate(current, candidates, policy) -> Decision
```

写接口必须与读接口分离，并要求显式授权上下文。
