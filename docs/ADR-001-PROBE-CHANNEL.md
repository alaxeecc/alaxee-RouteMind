# ADR-001 — 受控探测通道设计（Probe Channel）

- 状态：Accepted
- 日期：2026-12-08
- 关联：`PROJECT_PROPOSAL.md` §6（分级探测）、`ARCHITECTURE.md` §2.2–2.3、`ROADMAP.md` Phase 1–2、`ENV_DIAGNOSIS_CHECKLIST.md`

## 1. 背景与问题

RouteMind 的 L1–L3 探测都必须回答同一个问题：**测试流量如何经由"指定节点"转发，而不扰动用户正在使用的代理路径？** 这是 2026-12-08 项目审查确认的关键设计缺口。约束条件：

1. 不实现任何代理协议（VLESS / VMess / Trojan 等），不 Fork 或修改内核；
2. 不切换、不修改用户正在使用的代理组与默认出站；
3. 测量能力须覆盖：L1 可达性与延迟、L2 HTTPS 阶段耗时（隧道建立 / TLS / TTFB）、L3 受控吞吐；
4. 一切写操作最小化、显式授权、可回退、可审计。

## 2. 决策（最优组合）

采用**三层通道组合**，按探测级别选择最小侵入的通道：

| 级别 | 通道 | 侵入性 | 能测什么 |
|---|---|---|---|
| L1 健康 / 延迟 | Mihomo `GET /proxies/{name}/delay` | 只读 | 可达性、总延迟、粗粒度失败分类 |
| L2 体验 / TTFB | 专用 `RouteMind-Probe` Selector 组 + 仅 loopback 的专用入站 | 隔离写 | 隧道建立、TLS、TTFB、状态码 |
| L3 吞吐 | 同 L2 通道 + 受控下载目标 | 隔离写 | 限长 / 限时持续吞吐与稳定性 |
| 被动基线 | `GET /connections` 轮询 | 只读 | Smart Core 真实选路、真实流量统计、场景标签 |

### 2.1 通道 A — L1 per-proxy delay API

- 端点：`GET /proxies/{name}/delay?timeout=<ms>&url=<small-probe-url>`，`Authorization: Bearer <secret>`。
- 特点：真正的只读（GET），不切换任何组；可对全量节点低并发批量执行。
- 限制：只返回总延迟；无法拆分 DNS / TCP / TLS；测不了 TTFB 与吞吐；失败原因只有错误文本（timeout / handshake / EOF 等）→ 适配层规范化为 `failure_code`。
- 用途：全量节点快速初筛，正对应"全量低成本探测"的设计。

### 2.2 通道 B — L2/L3 专用测试 Selector 组 + 专用入站

一次性、由用户**显式创建**的配置片段。RouteMind 只生成模板，**永不自动改写**订阅或配置文件：

```yaml
# mihomo-probe-block（示例，由用户手动合并进配置）
proxy-groups:
  - name: RouteMind-Probe
    type: selector
    proxies: []            # 候选节点清单由模板/API 填充
listeners:
  - name: routemind-probe-in
    type: mixed
    port: 17891
    listen: 127.0.0.1      # 仅 loopback，绝不暴露到 LAN
    proxy: RouteMind-Probe
```

探测流程：

1. `PUT /proxies/RouteMind-Probe {"name": <node>}` 将**测试组**切到目标节点（写操作仅作用于该专用组）；
2. 探测器以 `http://127.0.0.1:17891` 为 HTTP 代理发起 HTTPS 请求（CONNECT 隧道）；
3. 客户端侧分段计时：隧道建立（≈ 远端 DNS + TCP + 节点 RTT）→ TLS 握手（端到端）→ TTFB → 限时/限量下载测吞吐；
4. 记录样本后**恢复测试组此前的选择**；同一节点的多目标探测批量执行以摊薄切换成本。

为什么必须是专用组而不是用户在用的组：任何对生产组的切换都会扰动真实流量，违背"影子优先、避免抖动"原则。专用测试组 + 专用入站把"写"的作用域收窄到一个用户显式授权、**无用户流量经过**的组——这是对"只读优先"原则唯一且必要的例外，仅在 Phase 2 启用；Phase 1 仍为纯只读。

### 2.3 通道 D — 被动基线（/connections）

- 轮询 `GET /connections`，记录 `chains`（Smart Core 实际选路）、`rule` / `rulePayload`、`upload` / `download`、起止时间，聚合为时段统计。
- 用途：（i）场景标签——哪类目标实际走了哪个节点；（ii）Smart Core 对照基线；（iii）真实流量的粗略吞吐与时段画像。
- **隐私红线**：该接口响应含真实目标域名、进程路径等敏感数据——必须**采集即脱敏**（域名哈希 / 分类化，进程名丢弃或归类），原始响应不落盘、不进日志、不进 Git；仅匿名节点 ID 与聚合统计入库。

## 3. 否决的备选方案

| 方案 | 否决理由 |
|---|---|
| 自建协议客户端直连节点 | 与"不实现协议 / 内核"的非目标直接冲突；工程量与维护成本巨大 |
| 切换用户在用的代理组来测速 | 扰动生产流量，触发路由抖动，违背影子优先 |
| 仅用单一 CDN / Speedtest 结果代表全部 | 与多目标、可比性原则冲突 |
| 仅用 delay API 覆盖 L2 / L3 | 能力不足：无 TTFB、无吞吐、无阶段耗时 |
| 以 Smart Core 内部采集数据为唯一测量来源 | 采样与数据模型不受控；作对照基线可以，作主测量不可控 |

## 4. 后果与代价

- Phase 1（纯只读）即可开工：通道 A（delay 探测）+ 通道 D（被动观测）+ SQLite 存储。
- Phase 2 起需要用户一次性合并配置片段并确认测试组存在；提供验证脚本（测试组可切换、测试入站仅 loopback、组不被 Smart 接管）。
- 样本必须携带 `method_version`：delay API 与隧道探测语义不同，**不得混池聚合**（`probe_samples.method_version` 字段已为此设计）。
- 测试组在订阅刷新 / Smart 覆写下能否存活 → 列入 Phase 0 验证项（见 §5）。
- 若未来核心提供更细粒度只读探测能力，适配层可平滑替换通道，不影响上层统计与排名。
- 另注 1：Clash Party 提供带鉴权的 **MCP 服务**（含 `selectProxy` / `resetProxy` 等操作，写权限可关闭），可作为 Phase 4 受控执行的备用适配通道候选；其 Token 属敏感凭据，同样不得入 Git。
- 另注 2：Clash Party GUI 自身通过 **Windows 命名管道**连接内核（`mihomoApi.ts`，axios `socketPath`），不依赖 HTTP 控制器；「监听地址」为空时外部无 HTTP API 可用，需用户显式填写（如 `127.0.0.1:9090`）方可启用本 ADR 的 HTTP 通道。命名管道承载同一套 REST API，可作为后续备选传输（Python 侧需自定义传输层）。

## 5. 待 Phase 0 验证的假设

1. `GET /proxies/{name}/delay` 在目标版本可用，且确认不产生任何状态变更；
2. `PUT /proxies/{name}` 手动选择仅对 Selector 类型组生效，且作用域仅限指定组；
3. Clash Party 的 Smart 规则覆写不会接管或清除用户新增的 `RouteMind-Probe` 组与监听器；
4. Smart 权重查询接口的真实路径与字段（若存在）；
5. `/connections` 完整字段清单（用于设计脱敏方案）。

2026-12-08 实测进度（Windows 11、Clash Party 2.0.5、Smart `alpha-smart-6a80483`）：命名管道 `/version`、`/proxies`、`/configs` 和 `/connections` 返回 200；单个 Vless 节点的 delay 返回 200 / 486 ms，但尚不能据此证明无状态变更。`/connections` 字段名已记录在环境报告，脱敏设计仍需完成。`/smart/weights`、`/smart`、`/providers/smart` 均为 404，不排除其他路径。用户现有配置中 `RM-测速` Selector 已存在,且 `127.0.0.1:47890` 有监听;监听进程名为 `mihomo-smart`,其流量路径、隔离性和是否被其他工具使用尚待确认,不能直接复用或写入。假设 2、3 尚未验证；Phase 0 不实调写接口。监听地址设置未能保存，管道可行性及动态发现、安全边界需要进一步评估，尚未取代本 ADR 的长期传输决策。详见 `docs/phase0-env-report.md`。
