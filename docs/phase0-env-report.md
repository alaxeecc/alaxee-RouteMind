# Phase 0 环境诊断报告(进行中)

- 状态:进行中 — UI 快照已采集,API 探测待执行
- 日期:2026-12-08
- 来源:用户提供的「内核设置」页截图 + Clash Party 源码分析(`mihomo-party-org/clash-party`)

## 1. 环境版本

| 项 | 值 | 来源 |
|---|---|---|
| Windows | 11(待补具体版本) | 待补 |
| Clash Party | 2.0.4 | 用户提供 |
| Mihomo 内核 | **Smart 版**(构建号 `alpha-smart-6a80483`,约 88.12 MB) | 截图 |

## 2. 内核设置快照(2026-12-08,截图)

| 设置项 | 状态 |
|---|---|
| 混合端口 | `7890`,启用 |
| Socks 端口 / Http 端口 | `7891` / `7892`,均关闭 |
| **监听地址(external-controller)** | **空** |
| **访问密钥(secret)** | **空** |
| IPv6 | 开 |
| 允许局域网连接 | 关(✅ 符合安全约束) |
| 启用 Smart 内核 | 是(内核版本选了「Smart 版」) |
| 使用自动 Smart 规则覆写 | 待补(截图未覆盖该开关) |
| 使用 LightGBM | **关** |
| 收集数据 | **开**,数据收集文件大小 100 MB |
| 自动更新模型 | 关;模型下载地址留空 |
| 嗅探 | 开 |
| 当前配置 | `Alaxee-Merged-Mihomo-…`(本地) |
| 系统代理 / 虚拟网卡(TUN) | 当前均关 |
| 代理组 / 规则 | 13 组 / 21 条 |

## 3. 架构发现(源码分析)

1. **GUI ↔ 内核走 Windows 命名管道,不走 HTTP**:`src/main/core/mihomoApi.ts` 使用 axios `socketPath` 直连 IPC 管道(另有 WebSocket over pipe)。因此「监听地址」为空时应用完全正常,但**外部程序没有任何 HTTP API 可用**。且管道名为动态生成(`manager.ts#getMihomoIpcPath`:会话名 + 进程 PID + 管理员状态),每次启动都变,不可作为稳定的第三方集成契约。
2. 「监听地址」为空时,生成配置会删除 `external-controller` 键(`factory.ts`);填入后才会启动 HTTP 控制器并重启内核。
3. Clash Party 另提供 **MCP 服务**(可选,带 Token,含 selectProxy/resetProxy 写操作)→ ADR-001 已记为 Phase 4 备用通道。
4. 命名管道本身承载完整 REST API,Python 侧可作为后续备选通道(自定义传输层),当前 ADR-001 优先 HTTP 回环。

## 4. ADR-001 假设验证

| # | 假设 | 状态 |
|---|---|---|
| 1 | `GET /proxies/{name}/delay` 可用、无状态变更 | ⏳ 待 API 开启后验证 |
| 2 | `PUT /proxies/{name}` 仅对 Selector 组生效 | ⏳ 待查证(只读文档/源码,不实调) |
| 3 | Smart 规则覆写不清除用户新增组/监听器 | ⏳ 待验证 |
| 4 | Smart 权重查询接口路径 | ⏳ 待探测 |
| 5 | `/connections` 字段清单 | ⏳ 待采集 |

## 5. 下一步(用户操作)

1. 「内核设置」→「监听地址」填 `127.0.0.1:9090` → 保存(内核自动重启)。访问密钥可留空(仅回环 + 局域网关闭,风险可控)。
2. 执行 `docs/ENV_DIAGNOSIS_CHECKLIST.md` 第 2–7 步的只读命令(密钥为空时去掉 `-H` 鉴权头)。
3. 结果回填本报告与 ADR-001 §5。
