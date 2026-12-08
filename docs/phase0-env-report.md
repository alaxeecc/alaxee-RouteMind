# Phase 0 环境诊断报告(进行中)

- 状态:进行中 — UI 快照已采集,命名管道只读 API 探测进行中
- 日期:2026-12-08
- 来源:用户提供的「内核设置」页截图 + Clash Party 源码分析(`mihomo-party-org/clash-party`)

## 1. 环境版本

| 项 | 值 | 来源 |
|---|---|---|
| Windows | 11(待补具体版本) | 待补 |
| Clash Party | 2.0.5(更正此前的 2.0.4) | 用户提供 |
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
| 使用自动 Smart 规则覆写 | 关(用户截图确认) |
| 使用 LightGBM | **关** |
| 收集数据 | **开**,数据收集文件大小 100 MB |
| 自动更新模型 | 关;模型下载地址留空 |
| 嗅探 | 开 |
| 当前配置 | `Alaxee-Merged-Mihomo-…`(本地) |
| 系统代理 / 虚拟网卡(TUN) | 当前均关 |
| 代理组 / 规则 | 13 组 / 21 条 |

## 3. 架构发现(源码分析)

1. **GUI ↔ 内核走 Windows 命名管道,不走 HTTP**:`src/main/core/mihomoApi.ts` 使用 axios `socketPath` 直连 IPC 管道(另有 WebSocket over pipe)。因此「监听地址」为空时应用完全正常,但无需 TCP 监听也可通过管道访问 HTTP API。管道名为动态生成(`manager.ts#getMihomoIpcPath`:会话名 + 进程 PID + 管理员状态),每次启动都变,不是稳定的第三方集成契约,需要安全发现和重新连接。
2. 「监听地址」为空时,生成配置会删除 `external-controller` 键(`factory.ts`);填入后才会启动 HTTP 控制器并重启内核。
3. Clash Party 另提供 **MCP 服务**(可选,带 Token,含 selectProxy/resetProxy 写操作)→ ADR-001 已记为 Phase 4 备用通道。
4. 命名管道本身承载完整 REST API,Python 侧可作为后续备选通道(自定义传输层),当前 ADR-001 优先 HTTP 回环。

## 4. ADR-001 假设验证

| # | 假设 | 状态 |
|---|---|---|
| 1 | `GET /proxies/{name}/delay` 可用、无状态变更 | 🟡 命名管道实测一次 Vless 节点返回 200、486 ms;未独立验证无状态变更及失败样本 |
| 2 | `PUT /proxies/{name}` 仅对 Selector 组生效 | ⏳ 待查证(只读文档/源码,不实调) |
| 3 | Smart 规则覆写不清除用户新增组/监听器 | ⏳ 待验证 |
| 4 | Smart 权重查询接口路径 | 🟡 三个候选路径均 404;真实接口是否存在及路径仍未知 |
| 5 | `/connections` 字段清单 | ✅ 已通过命名管道采集字段名,未采集字段值 |

## 5. 已完成的只读 API 探测

- 用户尝试在本地配置模式下保存 `127.0.0.1:9090`,确认按钮无反应且切页后为空;重启应用仍如此。9090 无监听,连接 `/version` 失败。原因尚未确定,不再要求修改设置。
- 通过动态发现的 Clash Party 命名管道,`GET /version` 返回 200,版本 `alpha-smart-6a80483`。
- `GET /proxies` 返回 200:37 个条目,其中 26 个含 `all` 字段的组(Fallback 3、LoadBalance 1、Selector 21、Smart 1)。该统计口径不等同 UI 显示的 13 组。
- 端口 `17891` 检查未发现 TCP 监听;不能保证未来端口可绑定。用户提供的自定义脚本声明了独立测速组与 `127.0.0.1:47890` 监听器,用户实测 `RM-测速` 和 `下载优选` 均存在且类型为 Selector,`127.0.0.1:47890` 有 TCP 监听。用户进一步确认监听进程名为 `mihomo-smart`。尚未验证实际流量路径、写入副作用及是否由其他工具使用;不保存脚本中的节点凭据。
- Smart 权重候选路径 `/smart/weights`、`/smart`、`/providers/smart` 均返回 404;不代表不存在其他接口。
- `/configs` 返回 200,包含 mixed-port、mode、ipv6、sniffing、lgbm-auto-update、smart-collector-size 等字段;只记录字段名。
- `/connections` 返回 200,顶层字段 `downloadTotal`, `uploadTotal`, `connections`, `memory`;20 条当前连接。条目字段包括 `id`, `metadata`, `upload`, `download`, `start`, `chains`, `providerChains`, `rule`, `rulePayload`, `maxUploadRate`, `maxDownloadRate`。metadata 包含 IP、端口、host、进程路径、用户名、Smart 目标等敏感字段,只采集字段名,未保存值。
- 对自动选出的一个 Vless 节点执行 `GET /proxies/{name}/delay`,目标为 `http://www.gstatic.com/generate_204`,返回 200、486 ms。一次成功不代表其他节点均可用。

## 6. 下一步

1. 只读确认现有自定义测速组与监听器的实际状态;不保存原始流量或敏感值。
2. 评估管道发现、重连、权限与安全边界;结合实际情况更新 ADR-001 的传输决策。测试组持久性及写接口行为仍未验证。
3. 根据诊断编写 Phase 1 计划。用户无需为诊断开启 TCP 监听。
