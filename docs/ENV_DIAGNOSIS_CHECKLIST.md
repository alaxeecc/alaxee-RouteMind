# 只读环境诊断清单（Phase 0）

- 状态：Ready to run
- 日期：2026-12-08
- 目标机器：Windows 11 + Clash Party 2.0.4 + Mihomo 兼容核心
- 关联：`ADR-001-PROBE-CHANNEL.md`（§5 假设验证）、`ROADMAP.md` Phase 0
- **铁律：本清单全程只允许 GET 请求。任何 PUT / PATCH / DELETE 都不属于 Phase 0。**
  不修改任何配置、不切换任何代理组、不触发订阅更新、不进行大流量测试。

## 0. 准备

在 Clash Party 主界面：**侧边栏「设置」→「Mihomo 设置」**（页面标题为"内核设置"）。这一页里找两个字段（UI 里不叫"外部控制"）：

- **「监听地址」** = external-controller，形如 `127.0.0.1:9090` → 抄进 `$ctrl`；
  ⚠️ 默认是**空的**（Clash Party GUI 走命名管道连内核，不需要它），空则外部无 HTTP API——**填 `127.0.0.1:9090` 并保存**（内核会自动重启）再继续本清单；
- **「访问密钥」** = secret，密码框默认显示圆点，点右侧**眼睛图标**显示明文 → 抄进环境变量。留空则命令免鉴权（去掉 `-H` 头）。
  ⚠️ 只复制现有密钥；**不要点「生成密钥」按钮**（它会替换掉当前密钥）。Secret 仅存于本机环境变量，**不粘贴进本文件、不进 Git、不进任何输出**。

```powershell
$env:MIHOMO_SECRET = "<仅在本机会话中设置>"
$ctrl = "http://127.0.0.1:9090"          # 以实际为准
$hdr  = @{ Authorization = "Bearer $env:MIHOMO_SECRET" }
```

## 1. 版本与环境

- [ ] Windows 版本（`winver`）
- [ ] Clash Party 版本（关于界面）
- [ ] 核心版本：

```powershell
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/version"
```

记录：`____________`（期望形如 `{"version":"v1.x.x","meta":true}`）

## 2. Controller 能力矩阵（逐项记录 HTTP 状态与返回格式）

| 能力 | 端点（GET） | 状态 | 备注 |
|---|---|---|---|
| 核心配置概览 | `/configs` | | 响应可能含敏感字段，只记字段名 |
| 代理 / 组清单 | `/proxies` | | 见 §3 |
| 组 / 节点详情 | `/proxies/{name}` | | |
| 单代理延迟测试 | `/proxies/{name}/delay` | | ADR-001 通道 A，核心验证项 |
| 组延迟测试 | `/group/{name}/delay` | | 若 404 记录之 |
| 实时连接 | `/connections` | | 见 §5 |
| 代理提供者 | `/providers/proxies` | | |
| DNS 查询 | `/dns/query?name=example.com&type=A` | | |
| Smart 权重查询 | 候选路径（见下） | | 按 Clash Party 文档所述"权重查询接口"尝试 |

- [ ] Smart 权重接口：尝试候选路径并记录真实路径与字段名；404 也须记录（"能力缺失"是有效结论）。

## 3. 代理与组盘点（只读）

```powershell
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/proxies" > "$env:TEMP\proxies.json"
```

- [ ] 代理节点总数：`______`；代理组总数：`______`
- [ ] 各组：名称、`type`（selector / url-test / fallback / load-balance / smart…）、当前 `now`
- [ ] 识别承载实际流量的组与 Smart 组结构（对照 Clash Party 界面）
- ⚠️ `proxies.json` 含节点名等信息，**仅本机留存，不要提交、不要粘贴进报告原文**

## 4. L1 delay API 抽测（2–3 个节点即可）

```powershell
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" `
  "$ctrl/proxies/<节点名>/delay?timeout=5000&url=http://www.gstatic.com/generate_204"
```

- [ ] 成功返回格式（期望 `{"delay": 123}`）：`____________`
- [ ] 失败时的错误文本样式（超时 / 握手失败 / 其他）：`____________`
- [ ] **确认该请求不改变任何组的选择、不产生配置变更**（测试前后各截一次 `/proxies` 中相关组的 `now`）

## 5. 被动观测能力（/connections）

```powershell
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/connections" > "$env:TEMP\conns.json"
```

- [ ] 记录**字段名清单**（不要记录真实值）：`metadata` 内有哪些键（host / destinationIP / network / processPath / …）、顶层是否有 `chains` / `rule` / `rulePayload` / `upload` / `download` / `start`
- [ ] 标注必须脱敏的字段（域名、进程路径、目标 IP 等）——回填 ADR-001 §2.3 的脱敏方案

## 6. Smart Core 行为只读观察

- [ ] 自动 Smart 规则覆写（「使用自动 Smart 规则覆写」开关）是否启用：`是 / 否 / 不确定`
- [ ] 「启用 Smart 内核」开关状态：`____________`
- [ ] LightGBM / 数据采集开关（「使用 LightGBM」/「收集数据」）状态：`____________`
- [ ] 本地数据目录与文件清单（**仅列文件名与大小**，不打开内容）：`____________`
- [ ] MCP 服务（应用设置 → MCP）：是否启用、端口、是否开启「允许 MCP 编辑和操作」（**MCP Token 不记录**）——这是 RouteMind Phase 4 的备用集成通道（含 selectProxy / resetProxy 操作），`____________`

## 7. 测试组可行性评估（只评估，不执行任何写操作）

- [ ] 配置来源：订阅远端 / 本地 profile / 混合？新增 `proxy-group` 应写入何处才能在订阅刷新后存活？`____________`
- [ ] `PUT /proxies/{name}` 是否仅对 Selector 类型组生效（查官方文档或源码，**不要实际调用**）：`____________`
- [ ] Smart 覆写是否会接管或清除用户新增的组 / 监听器？`____________`
- [ ] 拟定测试入站端口 `127.0.0.1:17891` 是否被占用（`netstat -ano | findstr 17891`）：`是 / 否`

## 8. 输出与回填

- [ ] 能力矩阵结论：L1（通道 A）`✓/✗`；L2/L3（通道 B）`✓/✗/有条件`；被动基线（通道 D）`✓/✗`
- [ ] ADR-001 §5 假设 1–5 逐项验证结论，回填至 ADR-001
- [ ] 产出脱敏诊断报告（建议 `docs/phase0-env-report.md`）：节点名、域名、IP、Secret、订阅信息一律不得出现
- [ ] 更新 `PROJECT_STATE.md` 检查点

## 附：诊断命令速查（全部为 GET）

```powershell
# 版本
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/version"
# 配置概览
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/configs"
# 代理与组
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/proxies"
# 单代理延迟
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/proxies/<节点名>/delay?timeout=5000&url=http://www.gstatic.com/generate_204"
# 实时连接
curl.exe -s -H "Authorization: Bearer $env:MIHOMO_SECRET" "$ctrl/connections"
```
