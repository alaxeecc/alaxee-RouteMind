# Architecture Decision Records (ADR) — 架构探索与最优解落地

- 状态：Accepted (2026-12-08)
- 依据：针对 `mihomo-party-org/clash-party`（`smart_core` 分支，v2.0.x）与 `vernesong/mihomo`（Smart Core 内核实现）源码级核查结论

本文档记录项目在审查阶段识别出的核心工程矛盾，以及经源码探索验证后的**全局最优解**。

---

## ADR-001：Windows 11 下 Clash Party / Mihomo Controller 的双模本地传输

### 背景与事实核查
传统方案假设 Clash 客户端总是在 `127.0.0.1:9090` 暴露 HTTP Controller。但经核查 `mihomo-party-org/clash-party` 源码（`src/main/core/manager.ts`、`src/main/utils/template.ts`）：
1. Clash Party 默认配置中 `'external-controller': ''`（**默认不监听 TCP 端口**，减少端口暴露面）。
2. 在 Windows 上，Clash Party 通过 `-ext-ctl-pipe` 启动内核，监听 **Windows Named Pipe**：
   - 管理员模式：`\\.\pipe\MihomoParty\mihomo-admin-<SESSION>-<PID>`
   - 普通用户模式：`\\.\pipe\MihomoParty\mihomo-user-<SESSION>-<PID>`
   - （非 Windows 环境使用 Unix Domain Socket：`/tmp/mihomo-party-<uid>-<pid>.sock`）
3. 核查 `vernesong/mihomo`（`adapter/inbound/listen_windows.go`），该 Named Pipe 的默认安全描述符为 `D:PAI(A;OICI;GWGR;;;BU)(A;OICI;GWGR;;;SY)`，允许本机同会话用户直接以 HTTP-over-Named-Pipe 方式读写访问，且无须开启任何公网/局域网端口。

### 最优决策
`MihomoAdapter` 采用 **Named Pipe 优先、Loopback TCP 回退** 的双模本地传输层：
1. **自动发现 Windows Named Pipe**（扫描 `\\.\pipe\MihomoParty\*` 或读取用户指定路径），直接通过 IPC 管道承载 HTTP/WebSocket 请求——**真正实现零配置修改接入 Clash Party 2.0.4+**。
2. **兼容标准 Loopback TCP**（`127.0.0.1` / `::1` + Bearer Secret），兼容其他显式开启 `external-controller` 的 Mihomo 客户端。
3. **安全硬约束**：严禁连接非回环 IP（除非通过专门的安全白名单开关显式解除），所有日志对 `Secret` 与本地用户名路径自动脱敏。

---

## ADR-002：在不干扰生产流量前提下的分级探测通道（解耦“只读”与“单节点深度测速”矛盾）

### 背景与事实核查
审查发现原架构存在核心矛盾：
- Mihomo 的 `GET /proxies/{name}/delay`（源码 `adapter/adapter.go`）在底层通过 `p.DialContext` 发送 `HEAD` 请求（开启 `unified-delay: true` 时连发两次以剥离握手时间），仅返回单一整数毫秒值，**无法测得单节点持续下载吞吐量（Level 3）与详细分段耗时（Level 2）**。
- 若直接向常规混合端口（如 `7890`）发 HTTP 请求，流量会按当前全局规则/Smart Group 路由，无法在不切换用户生产线路的前提下指定测量候选节点 `Node_X`。
- 同时，核查 `vernesong/mihomo` 源码发现三项关键机制：
  1. **被动连接与 Smart 指标极其丰富**：`GET /connections`（及 WebSocket 流）实时暴露每条真实用户连接的 `chains`（实际落地的节点链）、`rule`、`metadata`（含 `host`、`destinationIP`、`destinationIPASN`）、`upload`/`download` 累计字节以及 **`maxUploadRate`/`maxDownloadRate`（滑动窗口峰值速率）**；同时 `GET /group/{name}/weights` 与 `GET /group/weights` 可直接读取 Smart Core 的节点权重缓存；若用户开启了 `collectdata: true`，工作目录下还会生成包含 `connect_time`、`latency`、`loss_rate`、`cumul_loss_rate`、`exit_region` 等 42 列特征的 `smart_weight_data.csv`。
  2. **内置 Listener `SpecialProxy` 隔离绑定**：Mihomo 的 `listeners` 配置块（`listener/inbound/base.go` 与 `tunnel/tunnel.go:resolveMetadata`）原生支持 `proxy: <GroupOrProxyName>` 属性。当流量从带有 `SpecialProxy` 的本地端口进入时，`resolveMetadata` 在第 328 行**直接短路所有分流规则和 Smart Group**，强制走向指定的专用代理组！

### 最优决策：三层无感观测与旁路探测架构

将探测机制按侵入性严格分级，彻底消除矛盾：

1. **Tier A — 零配置纯只读模式（Phase 0–1 默认）**
   - **主动延迟基线**：调用 `GET /proxies/{name}/delay?url=...&timeout=...`（及 Provider healthcheck）获取各节点在不同目标 URL 下的可达性与 URLTest RTT；配合 `DIRECT` 延迟作为本机网络基线。
   - **被动真实流量遥测**：通过 `/connections` 流观测用户日常真实流量在 Smart Core 调度下落到哪个节点、持续时长、总吞吐与 `maxDownloadRate`，再结合 `/group/weights` 对照 Smart Core 内部评分。**零额外带宽消耗，零配置改动**。

2. **Tier B — 专用旁路探测组（Dedicated Probe Listener + Hidden Probe Selector，Phase 2+ 主动深度探测最优解）**
   - 当进入需要主动测量候选节点 **TLS / TTFB / 受控吞吐量（Level 2 & Level 3）** 的阶段时，提供一个**可选、幂等、一键可撤销**的 Clash Party JavaScript/YAML 旁路覆写模板（仅几十行，完全不触碰用户的业务代理组和分流规则）：
     - 新增一个隐藏的专用组：`name: __routemind_probe`, `type: selector`, 包含所有候选节点及 `DIRECT`，`hidden: true`。
     - 新增一个仅绑定回环地址的本地入口：`listeners: [{ name: routemind-probe-in, type: mixed, listen: 127.0.0.1, port: <local_port>, proxy: __routemind_probe }]`。
   - **工作方式**：RouteMind 探针需要测 `Node_X` 时，仅切换 `__routemind_probe` 到 `Node_X`，随后通过 `127.0.0.1:<local_port>` 发起精细计时的 HTTPS/下载请求（精确拆解 TCP 建连、TLS 握手、TTFB、分块吞吐曲线）。
   - **核心优势**：
     - **100% 生产流量零干扰**：用户浏览器和系统流量绝不会经过 `routemind-probe-in`，用户的 `Smart Group` 或日常组纹丝不动；
     - **零凭据接触**：依然由 Mihomo 内核完成 VLESS/Trojan/Hysteria2 等复杂协议代理转发，RouteMind 永远不需要解析订阅或触碰节点密码/UUID；
     - **原生对比直连基线**：将 `__routemind_probe` 切到 `DIRECT` 即可用完全一致的代码路径测得本机运营商直连指标，精准剥离本地网络瓶颈与节点瓶颈。

3. **Tier C — 受控业务选路（Phase 4，用户显式授权后）**
   - 仅对用户明确交由 RouteMind 托管的专用业务 `Selector` 组执行带滞回、冷却与故障回退的切换；绝不与 `type: smart` 组争抢同一组的控制权。

---

## ADR-003：节点双层身份标识（Dual-Layer Node Identity）

### 背景与问题
由于安全边界禁止读取节点服务器 IP/UUID 等凭据，若仅对代理名称 `name` 做 HMAC 哈希，一旦机场订阅更新节点倍率或状态后缀（例如 `🇭🇰 香港 IEPL 01 | 1.0x` 变为 `🇭🇰 香港 IEPL 01 | 1.5x`），哈希即改变，导致历史样本全部断链。

### 最优决策
引入双层匿名标识：
1. **`node_key_exact`（精确匿名 ID）**：`HMAC-SHA256(local_salt, proxy_type + "\0" + raw_name)`，用于运行期 API 精确寻址与当前配置周期内的严格匹配。
2. **`node_lineage_id`（归一化谱系 ID）**：先对 `raw_name` 执行确定性清洗（剥离倍率标记如 `1.0x`/`倍率:2`、流量/到期提示、首尾装饰性空白与常见状态括注，保留地区、编号、线路类型如 `IEPL`/`BGP`/`IPLC` 与 `proxy_type`），再计算 `HMAC-SHA256(local_salt, proxy_type + "\0" + canonical_name)`。
3. **评分继承策略**：当新出现的 `node_key_exact` 命中已有的 `node_lineage_id` 时，允许以**折减置信度（Prior Decay，例如样本权重乘 0.6）**继承谱系历史先验，避免订阅微调引发全量冷启动，同时在新样本积累后迅速收敛到真实表现。本地盐值 `local_salt` 随机生成并存于本机数据目录（不入库 Git），确保导出的数据库或报告无法被彩虹表反推原始节点名。

---

## ADR-004：本机网络环境画像（Network Context Isolation）

### 背景与问题
Windows 11 设备可能在家用宽带、手机热点、公司网络或 VPN/TUN 开关状态间切换。不同物理出口下同一代理节点的延迟与吞吐分布截然不同，混合统计会严重污染分位数与机器学习特征。

### 最优决策
每次探测批次绑定一个匿名化的 `network_context_id`：
- 由本机活跃默认出口网卡类型、本地网关特征哈希、Mihomo 当前 `mode` 及 `tun.enable` 状态组合计算本地匿名指纹（不存储明文 MAC、公网 IP 或 Wi-Fi SSID）。
- 每个探测周期同步记录一条 `DIRECT`（或本机控制面基准）健康样本。当本地基准出现断崖式恶化时，自动判定为**本地/ISP 网络异常**，冻结节点惩罚与自动切换，防止因本机 Wi-Fi 抖动引发无意义的全局换线风暴。

---

## ADR-005：工程语言与技术栈选型

### 候选对比
| 维度 | Python 3.11+（模块化单栈） | Go / Rust + Python 双栈 | Node.js / TypeScript |
|---|---|---|---|
| Windows Named Pipe + 精细异步探测 | 原生支持（`ctypes`/`win32file` + `asyncio`/`ssl` 计时） | Go 原生极强，但跨栈维护成本高 | Named Pipe 支持好（`net`），但 ML 生态弱 |
| SQLite（WAL）时间序列与统计分位数 | 标准库 `sqlite3` 原生内置，零外部依赖即可跑通 Phase 0–2 | 需 CGO 或纯 Go SQLite 驱动 | 需 native addon 编译 |
| LightGBM / Learning-to-Rank（Phase 5） | **一等公民原生生态**，特征工程在线/离线同源，零特征偏移 | 必须拆成离线 Python 训练 + 在线推理双套代码 | 生态薄弱 |
| Phase 0 诊断工具零依赖可执行性 | **极高**（仅用标准库即可完成只读诊断与单元测试） | 需编译分发二进制 | 需 Node 环境与 `node_modules` |

### 最优决策
采用 **Python 3.11+（`src/` 标准包布局，核心基础层零第三方强依赖，按阶段渐进引入可选依赖）**：
- **Phase 0–1 核心层**：优先基于 Python 标准库（`sqlite3` WAL、`asyncio`、`ssl`、`http.client`、`hmac`、`hashlib`、`dataclasses`、`unittest`）构建，保证在任何装有 Python 3.11+ 的 Windows 11 机器上**开箱即用、零编译痛点、极易审计安全性**。
- **Phase 2–5 扩展层**：通过 `pyproject.toml` 的 `optional-dependencies` 按需引入 `httpx`/`aiohttp`（HTTP/2 探测）与 `lightgbm`/`numpy`（Phase 5 排序学习），保持架构同源，彻底消除训练与在线评分之间的特征计算不一致（Training-Serving Skew）。
