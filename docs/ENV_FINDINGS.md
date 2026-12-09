# 实际环境观察记录

> 来源：用户截图（Clash Party「代理组与节点」页面，2026-11-22）+ 对照用户**同一版本**内核与 Clash Party 的源码逐行核实。
> 不含订阅地址、节点凭据、Controller 密钥。节点名只记录家族前缀。

## 1. 截图里能确定的事

| 项目 | 观察值 | 含义 |
|---|---|---|
| 内核版本 | `alpha-smart-6a80483` | 正好是 vernesong/mihomo `Alpha` 分支最新提交 `6a80483`（2026-11-18），下面的源码结论都基于这个版本 |
| 主分组 | `SMART-NEXUS`，类型 Smart，当前值 `Smart - Select` | 源码 `smart.go: Now()`：没有钉住任何节点时才返回 `"Smart - Select"`。**→ Smart 正在自动选，没被手动固定** |
| 分组名 | 没有 `(Smart Group)` 后缀 | 这是配置里原生写的 smart 组，不是 Clash Party 从 url-test 转换来的 |
| 节点数 | 88 | 偏多 |
| 节点协议 | 全部 VLESS，全部标 xudp | — |
| 模式 | 规则模式；系统代理 开；虚拟网卡(TUN) 关；嗅探 关；DNS 开 | 不走系统代理的 App 不会被代理 |
| 代理组总数 | 8 | 见下方「8 个分组」 |

### 节点池其实是两个"家族"（列表按延迟从低到高排）

| 家族 | 名字特征 | 截图里的延迟 | 数量（估） |
|---|---|---|---|
| A | `[Alaxee] 天诚优选1 \| JP/KR/HK/SG …` | 51 – 105 ms | ~21 |
| B | `[Pages] 优选IPv4_LAX/FRA …`、`[Pages] 优选域名 …`、`[Alaxee] JP 电信优选[某域名]` | 173 ms 起（其中一个电信优选 91 ms） | Pages 约 18 个；电信优选数量未知 |

> 更正（看到第二张截图后）：88 个里排在 216 ms 之后、截图没露出名字的那 50 多个，**大部分属于 ALAXEE 订阅**（ALAXEE-SUB-GROUP 有 68 项，PAGES-SUB-GROUP 只有 19 项，且每个组都含一个 DIRECT）。所以「慢的那批 ≈ 66 个 Cloudflare 节点」的说法不准确：Cloudflare 风格的 Pages 节点约 18 个，其余慢节点名字未知。优先级覆写只按名字压低 `Pages` 和 `电信优选`，其余节点交给 Smart 按延迟自己判断。

### 8 个分组（第二张截图）

| 分组 | 类型 | 当前选中 | 项数 |
|---|---|---|---|
| SMART-NEXUS | Smart | Smart - Select（自动） | 88 |
| ALAXEE-SUB-GROUP | Selector | DIRECT | 68 |
| PAGES-SUB-GROUP | Selector | DIRECT | 19 |
| STRAWBERRY-SUB-GROUP | Selector | DIRECT | 3 |
| VPS-MANUAL | Selector | Alaxee-VPS-B | 3 |
| MANUAL-SELECT | Selector | SMART-NEXUS | 6 |
| PROXY | Selector | SMART-NEXUS | 7 |
| GLOBAL | Selector | **REJECT** | 11 |

- 没有任何 url-test / load-balance 组 → Clash Party 走的是「找到现成 smart 组 + 改写规则」那条路。
- 没有「国内直连」「广告拦截」「AI 专用」这类分组 → 第 3 节担心的大部分后果**不成立**。
- 主要入口 PROXY 和 MANUAL-SELECT 本来就选的 SMART-NEXUS → 改写前后流量走向基本一样。
- 唯一可能被改写影响的：如果有规则原本专门指向 VPS-MANUAL 或某个 SUB-GROUP，现在也会改走 SMART-NEXUS。无法从截图确认，影响面小。
- **GLOBAL 当前是 REJECT**：只在点了「全局」模式时生效，届时会拦截所有流量。规则模式下无影响。

B 家族的命名方式（“优选 IP / 优选域名 / Pages”）非常像 Cloudflare Workers / Pages 一类搭法。**这一点是从名字推断的，未核实。** 如果属实，这类节点常见的问题是：
- 真正的 UDP 基本走不通（标了 xudp 也一样）；
- 访问同样托管在 Cloudflare 上的网站时可能失败（除非配了中转 IP）；
- 出口 IP 经常变，长连接（看视频）容易断。

这些都和"偶尔打不开 / 视频卡"对得上，但需要实际连接记录才能坐实。

## 2. 从源码核实的 Smart 行为（版本 6a80483）

1. **按网站分别学习**：每个目标站点（或 ASN）单独记账，选出最多 10 个候选（`maxSelected = 10`），一次**同时拨 5 个**（`parallelDials = 5`），谁先通用谁，然后对这个站点"粘住"赢家。
2. **新网站（没有历史数据）时**：候选按「节点优先级系数 → 测速延迟」排序。**只要设了优先级，系数比延迟优先**——系数高的节点会整体排在前面。
3. **`policy-priority` 方向**：`>1` 抬高，`<1` 压低，默认 1。格式 `规则:系数;规则:系数`，按节点名匹配，第一个命中的生效。系数同时乘在权重上（LightGBM 开着时也一样）。
   - 注意：解析时会先去掉反斜杠再当正则编译，所以 `[Pages]` 这种带方括号的写法会被当成"字符集"误匹配几乎所有节点。**要写成不带方括号的 `Pages`。**
4. 还内置了：卡顿检测、出口异常检测、丢包/失败拉黑与恢复、MAD 异常波动判断。它比官方文档描述的复杂得多。

## 3. 一个新发现的隐患：「使用自动 Smart 规则覆写」会改写规则

来源：Clash Party 源码 `src/main/config/smartOverride.ts`，以及界面提示原文：

> 替换 url-test 和 load-balance 为 Smart 规则组；**如果没有上述规则组，则提取订阅中的所有节点，并替换默认规则**

具体逻辑：
- **如果配置里有 url-test / load-balance 组**：只把它们改成 smart 并加 `(Smart Group)` 后缀，规则不动。无害。
- **如果没有**（只找到现成的 smart 组，比如 `SMART-NEXUS`）：把**所有**规则的目标，除了字面写成 `DIRECT / REJECT / REJECT-DROP / PASS / COMPATIBLE` 的，**全部改指向这个 smart 组**。

可能的后果（取决于配置里其余 7 个组是什么）：
- 原本指向「全球直连」这类**组**的国内网站 → 被送去日本/韩国绕一圈 → 国内网页/App 变慢、国内视频卡；
- 原本指向「广告拦截」组的规则 → 失效；
- 原本指向「AI / 美国」专用组的网站 → 被送进含香港节点的 Smart → 某些服务直接拒绝。

**结论（第二张截图后）：基本未命中，不需要关这个开关。** 详见第 1 节「8 个分组」。

执行顺序（`src/main/core/factory.ts`）：用户自己的覆写 → 规则覆写 → **Smart 自动覆写最后执行**。Smart 自动覆写只在 `policy-priority` 为空时才写入空值，所以用户覆写里设的优先级不会被冲掉。

## 4. 用户确认的节点构成（第三次对话）

用户原话要点：88 个节点里约 67 个是 Cloudflare 节点（由 edgetunnel 和另一个 CF 项目创建）；另有 1 个机场订阅（几个节点）；2 台 VPS，其中 1 台近期莫名不能用，另 1 台正常（即 VPS-MANUAL 当前选中的 Alaxee-VPS-B）。

结合分组数量：ALAXEE-SUB-GROUP 67 + PAGES-SUB-GROUP 18（各去掉一个 DIRECT）≈ 85 个都在 Cloudflare 上，**真正不走 Cloudflare 的只有 ~2 个机场节点 + 1 台能用的 VPS**。第 1 节里「天诚优选」那批低延迟节点，也是 Cloudflare 节点（用的是低延迟的优选入口 IP）。

### 这对「智能选节点」意味着什么

在 85 个 Cloudflare 节点之间挑，变的主要是「从用户家到 Cloudflare 的入口」，出口那一段都是 Cloudflare 的网络，共享同一组限制（Cloudflare 官方文档已核实）：

| 限制 | 出处 | 对体验的影响 |
|---|---|---|
| Workers 出站 TCP **不能连 Cloudflare 自己的 IP 段** | developers.cloudflare.com/workers/runtime-apis/tcp-sockets/ →「Outbound TCP sockets to Cloudflare IP ranges are blocked」 | 大量网站本身就托管在 Cloudflare 上。edgetunnel 这类项目靠一个中转地址（PROXYIP）绕过；中转慢或失效 → 这些网站慢、打不开、要刷新 |
| 不支持 UDP 出站（`connect()` 只有 TCP） | 同上 | 语音/视频通话、游戏类 UDP 流量走不通 |
| 免费版每天 100,000 次请求 | developers.cloudflare.com/workers/platform/limits/ | 每条新连接都算一次请求；超了以后，这个账号下的节点当天全挂 |

结论：
- 节点选择**的天花板被 Cloudflare 的共同限制压住了**，在 Cloudflare 节点之间再怎么挑也绕不开这三条。
- 池子里那 ~3 个非 Cloudflare 节点是唯一能兜住这三类情况的后备。Smart 按网站分别学习（第 2 节），理论上会学到「某些网站只有走它们才通」。**它们必须留在 SMART-NEXUS 里，并且保持可用。**
- 「偶尔打不开 / 要刷新几次」的头号嫌疑从「选错节点」改为「Cloudflare 网站 + 中转地址质量」。需要连接记录才能坐实。

### 第三张截图里的变化

- 左上角当前配置变成了 **edgetunnel**（之前是本地的 Alaxee-Merged-Mihomo），代理组数 8 → 9，「DNS 覆写」变成关闭。
- 覆写页面已有一个 Clash Party 自动生成的 **Smart Core Override**（来自「使用自动 Smart 规则覆写」开关），保持开启即可。
- 用户粘贴的 v1 脚本执行成功，但日志里没有「已设置节点优先级」→ 当时配置里没有 smart 类型的分组（推测 edgetunnel 配置里是 url-test，要等 Smart Core Override 最后一步才转成 smart）。已改为 v2。
- 如果当前用的是 edgetunnel 配置，里面很可能只有 edgetunnel 自己的节点，**连那 ~3 个非 Cloudflare 后备都没有**。

## 5. 第四次对话：v2 生效 + 用户要求重写配置

### v2 执行日志（第四张截图）
v2 在当前配置里生效：`♻️ 自动选择 (url-test)`、`负载均衡 (load-balance)` 已写入优先级。日志里看到的分组还有 `故障转移 (fallback)`、`🎯 全球直连`、`全球拦截`、`🐟 漏网之鱼`、`CloudFlareCDN`（均为 select），这是 **edgetunnel 订阅自带的配置**，不是用户让 AI 合并的 Alaxee-Merged-Mihomo（后者的分组是 SMART-NEXUS / ALAXEE-SUB-GROUP / …）。用户以为自己在用合并配置，实际还停在 edgetunnel 配置上。

在 edgetunnel 配置下，Smart Core Override 走「转换」分支：url-test / load-balance 改成 smart 并改名加 `(Smart Group)`，规则不改写。流量是否真的进 Smart，取决于外层 select 分组当前选了什么。

### 用户请求
「帮我检查 AI 写的合并配置，看有没有优化的地方，重新写一个；我可以把订阅和节点信息给你。」

### 决定：不让用户发订阅地址和节点信息
- 订阅地址 / UUID 就是钥匙，发到对话里有泄露风险，也违反本项目「不存凭据」的约束。
- 也没必要：优化做成**覆写脚本**，直接套在用户电脑上已有的合并配置上，节点信息不离开本机；开关一拨就能对比新旧，随时撤销。
- 为此 v3 = v2 + 只读体检：把配置**结构**打印到执行日志（订阅源类型、节点家族和是否像 CF、分组、规则汇总、DNS），**不打印**地址、UUID、密码、密钥、服务器 IP。已用含假凭据的样例配置验证输出里不含任何凭据。

### 重写方向草案（拿到体检结果后定稿）
1. **Cloudflare 上的网站优先走非 CF 节点**：新增一个 Smart 分组，成员相同，但用 `policy-priority` 把 VPS / 机场节点抬高（新网站排序时系数先于延迟，见第 2 节）；规则用 Cloudflare 官方 IP 段（`IP-CIDR`，列表见第 6 节）指向该分组，放在国内直连之后、「国外网站 → 代理」类规则之前。CF 节点访问这类网站要绕中转地址（PROXYIP），非 CF 节点直接连。CF 节点仍是后备。
   - 代价：只有 1 台能用的 VPS + 2 个机场节点来接这部分流量，带宽集中；需要观察。
2. 主分组保持「一个 Smart 装全部能用的节点」，那台坏掉的 VPS 先移出。
3. 保留国内直连；检查 DNS 是否合理（国内/国外分开解析、节点域名解析不绕代理）。
4. 只做体检结果证明有问题的改动，不为改而改。

## 6. 第五次对话：合并配置的体检日志（只收到最后一屏）

用户已切到 Alaxee-Merged-Mihomo，v3 生效：`已设置优先级：SMART-NEXUS`。截图只包含日志末尾：

| 项目 | 值 | 评价 |
|---|---|---|
| DNS | 开，fake-ip，ipv6=false，nameserver = doh.pub、dns.alidns.com，fallback 空，节点域名解析 = doh.pub、dns.alidns.com，nameserver-policy 0 条 | 常见的「fake-ip + 国内 DoH」写法，合理。**和 Clash Party 自带的默认 DNS 完全一样**（源码 `src/shared/appConfig.ts`：fake-ip + doh.pub + alidns） |
| 嗅探 / TUN | 配置里有这两个字段，但都没开 | 只用系统代理时，嗅探作用不大 |
| 其他 | unified-delay=true，tcp-concurrent=true，ipv6=false，geodata-mode=false（用 MMDB） | 合理 |
| 顶层字段 | 有 `lgbm-url`、`lgbm-auto-update`、`sub-rules`、`rule-providers`、`hosts` | 配置自带 LightGBM 模型地址；规则里用了子规则 |

### 用户问：切到合并配置后，「DNS 覆写」变开、「嗅探覆写」变关
- **DNS 覆写**：打开时，用 Clash Party 自己的 DNS 设置替换配置里的 DNS。两边内容一模一样 → **开关怎么拨效果都一样，不用管。**
- **嗅探覆写**：打开时，Clash Party 会塞入它自己的嗅探设置（Clash Party 默认就是开）。只开系统代理时，浏览器本来就会把网址告诉代理，嗅探作用很小；有些 App 只用 IP 连接时才有帮助。**建议开着，没坏处。**
- 用户不确定这两个开关是谁拨的。Clash Party 有一个「DNS 保护」：配置里写了 `proxy-server-nameserver` / `nameserver-policy` 时，会自动关掉 DNS 覆写（`src/main/core/dnsOverrideGuard.ts`）。具体为什么在两个配置间来回变，没必要深究，因为上面已经说明两种状态效果一样。

### 用户说「节点信息发给你也没关系」
仍然建议不发，理由是和他本人体验直接相关的：别人拿到 edgetunnel 订阅地址 / UUID，就能用他的 Workers，消耗同一份每天 10 万次的免费额度 → 他的节点会提前用完、晚上挂掉。而且滚动截日志比找、复制配置文件更省事。尊重用户选择，但不主动索取。

### 准备好的素材：Cloudflare 官方 IP 段（2026-11-22 从 cloudflare.com/ips-v4、ips-v6 获取）
IPv4：173.245.48.0/20, 103.21.244.0/22, 103.22.200.0/22, 103.31.4.0/22, 141.101.64.0/18, 108.162.192.0/18, 190.93.240.0/20, 188.114.96.0/20, 197.234.240.0/22, 198.41.128.0/17, 162.158.0.0/15, 104.16.0.0/13, 104.24.0.0/14, 172.64.0.0/13, 131.0.72.0/22
IPv6：2400:cb00::/32, 2606:4700::/32, 2803:f800::/32, 2405:b500::/32, 2405:8100::/32, 2a06:98c0::/29, 2c0f:f248::/32

用途：第 5 节方案 1 的规则直接写这些 IP 段（`IP-CIDR`），不依赖 GEOIP 数据库里有没有 `cloudflare` 分类（当前 geodata-mode=false，用的是 MMDB，未核实是否带该分类），也不需要下载规则集。
插入位置要看规则顺序：必须在国内直连规则之后、「大部分国外网站 → 代理」那类规则之前，否则命中不到。**这就是还需要日志上半部分的原因。**

## 7. 第六次对话：合并配置的完整体检结果 → v4 优化

### 体检日志上半部分（三张截图）
| 项目 | 值 |
|---|---|
| 直接写在配置里的节点 | 2 个：`VPS-A-USD-REALITY`、`Alaxee-VPS-B`（都是 vless/tcp/tls/reality/udp/443，不是 CF） |
| 节点订阅源 | 3 个 http：`STRAWBERRY-SUB`（前缀 [Strawberry]）、`PAGES-SUB`（[Pages]）、`ALAXEE-SUB`（[Alaxee]），**测速间隔都是 300 秒** |
| SMART-NEXUS | smart，直接成员 `Alaxee-VPS-B` + 三个订阅源，容差 50（坏掉的 VPS-A 不在里面，正确） |
| 其他分组 | ALAXEE/PAGES/STRAWBERRY-SUB-GROUP（select，DIRECT + 对应订阅源）；VPS-MANUAL [VPS-B, VPS-A, DIRECT]；MANUAL-SELECT、PROXY（select，各组 + DIRECT） |
| **规则** | **只有 1 条：`MATCH,PROXY`**，规则集 0 个 |

### 三个实质问题（按影响排序）
1. **没有国内直连规则**：所有流量（百度、B 站、淘宝、微信……）都经 PROXY → SMART-NEXUS → 绕到国外 Cloudflare 节点。直接对应「网页/App 打开慢」和国内视频卡；国内服务看到的是国外 IP。另外再加上 Smart Core Override 的改写，实际是 `MATCH,SMART-NEXUS`。
2. **国内流量也在消耗 Cloudflare 每日免费额度**：每条经 CF 节点的新连接 = 一次 Worker 请求；免费版每天 10 万次，UTC 零点（北京时间早上 8 点）重置，超了返回 Error 1027（官方 limits 文档已核实；Pages Functions 共用这份额度，官方 Pages pricing 文档已核实）。用到傍晚或晚上额度耗光 → 节点集体失效，可以解释「晚上变慢 / 打不开」。**是否真的超额未核实**，需要看 Cloudflare 后台。
3. **测速本身也在耗额度**：provider health-check 默认 lazy=true，但 SMART-NEXUS 一直在用，所以每 300 秒会把每个节点测一遍（源码 adapter/provider/healthcheck.go）。如果约 85 个 CF 节点在同一个账号下：85 × 288 ≈ **每天 2.4 万次**，约占免费额度的四分之一。

另外（官方 limits 文档）：Cloudflare 例行升级运行时会给已有 WebSocket 连接最多 20 分钟收尾，之后断开 → 长时间看视频偶尔断流，这一点通过选节点改变不了。

### v4（`overrides/smart-priority.js`）
1. 主分组优先级不变（Pages 0.5、电信优选 0.6）。
2. 接管 Smart 学习设置：所有 smart 组 `uselightgbm: true`、`collectdata: true`，`profile.smart-collector-size: 100`（和用户当前界面设置一致，不引入新变量）。
3. 新增 `CF-SITES`（smart，成员复制 SMART-NEXUS），`policy-priority: VPS:3;Strawberry:3;Pages:0.5;电信优选:0.6`。
4. 规则前面插入：`GEOSITE,private` + 私有网段 → DIRECT；`GEOSITE,cn` → DIRECT；Cloudflare 官方 15 段 IPv4 + 7 段 IPv6 → CF-SITES；`GEOIP,CN` → DIRECT；最后保留原来的 `MATCH,PROXY`。已有国内直连规则时不重复添加；脚本可重复执行（已测试）。
5. 订阅源测速间隔 < 900 秒的改为 900 秒（2.4 万 → 约 8 千次/天，按上面的假设）。

**必须关掉「使用自动 Smart 规则覆写」**：它在这个配置上走「找到现成 smart 组」分支，会把所有非内置目标的规则改指向第一个 smart 组（SMART-NEXUS），CF-SITES 规则会被吞掉；国内直连（目标是 DIRECT）不受影响。它原本做的另外两件事（LightGBM/收集数据、数据文件大小）由 v4 第 2 步接管。

验证情况：
- 规则类型 `GEOSITE / GEOIP / IP-CIDR / IP-CIDR6 / MATCH` 及 `no-resolve` 参数在 6a80483 的 rules/parser.go 中均存在；`smart-collector-size` 在 config/config.go 中存在；Clash Party 随附 geosite.dat / country.mmdb（factory.ts 的 copy 列表）。
- 用模拟的同结构配置跑过脚本：生成 35 条规则、CF-SITES 分组成员正确、重复执行不重复添加。
- **未能用真实内核跑 `mihomo -t`**：沙箱无法访问 GitHub release 资源域名，下载内核二进制失败。

### 预期效果（诚实版）
- 国内网站/App：应明显变快（直连，不再绕国外）。最有把握的一项。
- CF 额度：国内流量和测速不再消耗 → 额度更不容易用完。
- Cloudflare 上的网站：先走 VPS-B / 机场节点。效果取决于这 3 个节点的质量，需要观察。
- 改变不了：Cloudflare 例行升级导致的长连接断开；晚高峰入口拥堵。

## 8. 关于「收集数据，以后用自己的数据训练模型」（已核实，结论：不作为目标）

用户问：做完 v4 后，是不是就持续收集数据，过一段时间用自己的数据训练？

核实结果（内核 6a80483 源码 + 官方 LightGBM-Model 发布说明）：
1. **训练标签是 Smart 自己算的分**：`smart.go` 中写入 CSV 的是 `collectedWeight := adjWeight / priorityFactor`，即传统公式算出的权重；只对失败/降级连接做了强制压低。用这份数据训练，模型学到的是「模仿现有打分公式」，上限基本就是这个公式，很难比它更聪明。
2. **个性化学习本来就在自动进行**：Smart 按「网站 × 节点」记录真实连接的成功率、延迟、流量（第 2 节），这部分不依赖 LightGBM，也不需要训练。
3. **官方没有训练工具**：发布说明只写了「如需自行训练，可参考 transform.go 的特征变换，支持 LightGBM v4.x」，需要自己写训练程序。
4. **数据文件写满 100 MB 会自动停止收集**（`collector.go`：「Maximum file size limit reached … stopping data collection」），删掉文件会重新开始。开着无害。

结论：不需要、也不建议把「训练自己的模型」当成目标。收集开关保持现状即可。真正值得做的后续动作见第 7 节下一步。

## 8.5 VPS-A 连不上（用户描述）

用户：VPS 服务商后台显示主机正常运行，但代理连不上，SSH 也登不上。

- 不影响当前体验：VPS-A 本来就不在 SMART-NEXUS / CF-SITES 里（第 7 节）。
- 「后台显示正常，但从国内完全连不上（包括 SSH）」最常见的原因是 **IP 被封**；其次是机器内部问题（防火墙、SSH 服务挂了、内存或硬盘满），或服务商的网络故障。
- 区分方法（不用命令行）：用在线测速网站，分别从**国内**和**国外**测 `IP:22`（或节点端口 443）是否能连通：
  - 国内全不通、国外通 → IP 被封。只能换 IP（找服务商）或换机器；换了以后同样的用法仍可能再被封。
  - 国内国外都不通 → 机器本身的问题。用服务商后台的 VNC / 网页控制台直接登录，或先在后台重启一次。
- 价值：修好后多一个非 CF 节点，CF-SITES 更稳。优先级低于「看 Cloudflare 每日请求数」。

### 8.6 VPS-A 实测结果（2026-11-22，用 check-host.net 从国外测；IP 不入库）
- 端口 22：法国、德国、以色列×2、伊朗、摩尔多瓦、荷兰、俄罗斯、瑞典、乌克兰 10 个节点**全部能连**（约 150–220 ms）。
- 端口 443：日本、新加坡、美国洛杉矶、越南**全部能连**；洛杉矶约 2 ms，说明机器就在洛杉矶。香港节点没有返回结果（未完成，不算失败）。
- 结论：机器在运行，SSH 和代理端口都在监听；用户从国内全都连不上 → **几乎可以确定是 IP 被国内封了**。没有国内测试节点可用，这条结论由「国外全通 + 用户在国内全不通」推断得出。
- 注意：沙箱里直接用 `/dev/tcp` 测端口不可信，对任意 IP 和端口（包括 192.0.2.1 这种保留地址）都显示「连通」，是沙箱出口代理造成的假象。
- 处理：替用户写好英文工单，请 DediRock 更换 IPv4（是否收费以对方回复为准）。拿到新 IP 后，由覆写脚本改写 VPS-A 的 server 字段，并把它加回 SMART-NEXUS / CF-SITES，用户不需要手动改配置。

### 8.7 被封的 IP 还能怎么用（给用户的选项，按省事程度排序）
已知：22 和 443 两个端口在国内都不通 → 整个 IP 被封，不是只封了某个端口，所以**换端口没用**。
1. **找服务商换 IP**：工单已写好。最省事；可能收费；以后仍可能再被封。
2. **让流量先经过 Cloudflare 再到 VPS（俗称「套 CDN」或用 Cloudflare Tunnel）**：国内只连 Cloudflare，Cloudflare 再去连 VPS，被封的 IP 不用直接面对国内。和 Workers 节点不同，**出口仍是 VPS 自己的 IP**，所以：
   - 访问放在 Cloudflare 上的网站不需要中转地址（PROXYIP）；
   - 不占 Workers 每天 10 万次的免费额度；
   - 代价：要改服务器端的配置（Reality 不能经过 CDN，要换成 ws/xhttp + TLS）；稳定使用需要一个托管在 Cloudflare 的域名；延迟 = 国内到 Cloudflare 再到洛杉矶。
   - 要登录服务器：国内 SSH 不通，可以用服务商后台的网页控制台，或在 Clash Party 打开「虚拟网卡」后通过代理 SSH。
3. **IPv6**：如果 VPS 和家里宽带都有 IPv6，IPv6 地址可能没被封。未核实这台 VPS 有没有 IPv6；合并配置里 `ipv6: false`，要一起改。
4. **等**：封锁有时几周到几个月后会解除，不保证。
- 提醒用户：网上声称「付费解封」的服务基本不可信，封锁在国内这一侧，服务商和第三方都解不了。

### 8.8 用户选择：VPS-A 走 Cloudflare Tunnel（方案草案）
用户判断换 IP 治标不治本，要「一劳永逸」的 Cloudflare 方案。

- **能做到的**：国内只会看到 Cloudflare，看不到 VPS 的 IP，所以「IP 被封」这个问题基本不会再发生。出口仍是 VPS 自己的 IP：访问 Cloudflare 网站不需要 PROXYIP，不占 Workers 额度；VLESS 的 UDP 会封装在 WebSocket 里一起传，语音、视频通话类流量也能走（CF Workers 节点做不到）。
- **不是绝对一劳永逸**：域名可能被国内封（换一个子域名或域名即可，几分钟、几乎零成本，不用换 IP）；晚高峰国内到 Cloudflare 的入口可能拥堵；速度上限取决于 VPS 带宽。
- **架构**：VPS 上跑一个独立的 Xray（只监听本机端口，vless + ws），加一个 cloudflared（主动连到 Cloudflare，不需要开端口、不需要证书）→ Cloudflare 后台把 `子域名.用户的域名` 指到本机端口 → 客户端连优选 IP 或域名，走 443 端口 + TLS + ws。
- **不动原有配置**：用独立的服务名和目录，不覆盖 VPS 上原有的 Reality / 面板配置。
- **前置条件（待确认）**：① 用户有没有托管在 Cloudflare 的域名（命名隧道必须有）；② 怎么登录 VPS（国内 SSH 不通，需要在 Clash Party 打开「虚拟网卡」后经代理 SSH，或者用 DediRock 网页控制台）。
- 仓库是私有的，脚本不能用 `curl` 远程拉取 → 设计成让用户整段粘贴进终端执行。

### 8.9 实现（用户确认有域名 alaxee.cc）
- `tools/vps/cf-tunnel-setup.sh`：VPS 端一键脚本（仓库里是占位符版本）。流程：装基础工具 → 在 /opt/routemind 装独立的 Xray（只监听 127.0.0.1，vless+ws）→ 装 cloudflared → `cloudflared tunnel login`（用户在浏览器里点一次授权）→ 创建隧道 `routemind-vpsa`、绑定 `cf-vpsa.alaxee.cc` → 独立的 systemd 服务 → 自检（经 Cloudflare 访问 ws 路径，返回 400/404 才算通）。
  - 可以重复运行：已经授权过就跳过登录，隧道已存在就直接复用。
  - 已在沙箱里用桩命令（curl、systemctl、cloudflared、apt 都换成假的）跑通整个流程；生成的 xray.json 是合法 JSON；cloudflared 的 `tunnel list -o json -n` 参数和缩进 JSON 输出格式已对照 cloudflared 源码核实（`renderOutput` 用了 `SetIndent`），解析逻辑也按缩进格式修正过。
  - **没有在真实 VPS 上跑过。**
  - 给用户的版本外面包了一层 `cat > /root/rm-setup.sh <<'RMEOF' … RMEOF; bash /root/rm-setup.sh`：脚本里有 `set -e` 和 `exit`，如果直接粘进交互式终端，出错时会把 SSH 会话一起关掉。
- `overrides/smart-priority.js` v5：新增 `VPS-A-CF`（server = 隧道域名）、`VPS-A-CF-优选入口`（server = saas.sin.fan，用户配置里已经在用的优选域名），都是 vless/ws/tls/443，servername 和 Host 填隧道域名；加进 SMART-NEXUS、VPS-MANUAL，CF-SITES 会复制过去（名字带 VPS → 在 CF-SITES 里优先）。UUID 是占位符时自动跳过；重复执行不会重复添加（已测试）。
- 真实的 UUID 和 ws 路径只出现在对话里，**不入库**（已用 grep 确认两个文件里都没有）。
- 用户登录 VPS 的方式未知：国内 SSH 不通 → 先在 Clash Party 打开「虚拟网卡」，让 SSH 也走代理。

### 8.10 实际运行结果（2026-11-22）
- VPS 端：用户通过 SSH 登录成功（走 Clash Party 虚拟网卡）。脚本 6 步全部通过：Cloudflare 授权成功，Xray 服务 active，隧道服务 active，经 Cloudflare 访问返回 HTTP 400（正常，说明请求已经通过隧道到达 Xray）。
- 客户端：覆写 v5 的执行日志显示：已加入 VPS-A-CF、VPS-A-CF-优选入口；新增 CF-SITES；规则 1 → 新增 34 条；3 个订阅源测速间隔改为 900 秒；脚本执行成功。**这也说明 v4 的内容已经生效。**
- 国内实测（VPS-MANUAL 分组测速，image-12）：VPS-A-CF **397 ms，能连通** ✅；作为对比，Alaxee-VPS-B 155 ms，DIRECT 39 ms。VPS-A-CF-优选入口：**超时**（用户开了「隐藏不可用节点」，所以截图里看不到它）。→ 覆写升级到 **v6**，删掉这个入口。原因：它的名字带 VPS，在 CF-SITES 里会按 3 倍优先级被尝试，留着反而拖慢。v6 已用 node 测试，重复执行结果不变。
- 原来写的「还没确认」：从国内实际测出的延迟（让用户到 VPS-MANUAL 分组里点测速看数字，不要在 Smart 分组里点）。

### 8.11 只在覆写列表里禁用「Smart Core Override」不够牢靠（源码核实）
- 用户说覆写页一共有 3 个：Smart 那个已经在列表里手动禁用，还剩 2 个开着（其中一个是新建 JS，另一个是什么还不知道）。
- clash-party `src/main/config/smartOverride.ts`：只要「内核设置 → 使用自动 Smart 规则覆写」还开着，`manageSmartOverride()` 每次热重载都会调用 `createSmartOverride()`。生成的模板内容一旦变化（比如改了 LightGBM、收集数据或收集大小这些设置，或者软件更新换了模板），`addOverrideItem` 就会把整项覆盖掉，并带上 `global: true`，**在列表里手动禁用的状态会被悄悄改回启用**。
- 开关关掉时会调用 `removeSmartOverride()`，把这一项直接从列表里删掉。所以：**列表里还能看到 Smart Core Override，就说明内核设置里的开关还开着。** 正确做法是去内核设置里把开关关掉，关掉后列表应该只剩 2 项。
- `factory.ts` 的 `getOrderedOverrideIds`：Smart 覆写永远排在所有普通覆写之后执行，会把非直连规则改指向 Smart 组，还会把 url-test 类型的分组改名，会冲掉 v6 新加的 CF-SITES 规则。

- 第二个开着的文件，从执行日志（image-13）看是之前给的 **v3 体检版**：日志里有「体检结束」和「已设置优先级：SMART-NEXUS」。新建 JS 里的 v6 已经包含它全部的优化，两份同时开着属于重复，而且执行先后顺序会影响 SMART-NEXUS 的优先级最后由谁来写。→ 建议关掉它的全局启用，文件留着以后体检用，最终只开新建 JS 一个。
- 体检日志里顺便看到的当前状态：DNS 开，fake-ip，ipv6=false；nameserver 和节点域名解析都用 doh.pub、dns.alidns.com；fallback 为空；没有分流条目。嗅探开，TUN 关；unified-delay 和 tcp-concurrent 都是 true。没发现问题。

### 8.12 用户反馈「总是优先 VPS，可 VPS 不快」→ v7 取消所有偏好（2026-11-22）
- 用户的判断是对的，原因出在我的设置上。核对了内核源码（vernesong/mihomo Alpha 分支 `adapter/outboundgroup/smart.go` 里的 `filterProxies`）：
  - 历史数据不够时，Smart 用 `less()` 给候选节点排序，顺序是：是否可疑 → **policy-priority 系数（系数高的永远排前面）** → 延迟（差距在 tolerance 以内算一样）→ 节点在列表里的位置。所以系数一高，延迟再差也会被排到前面。
  - `CalculateWeight(input, priorityFactor)` 算出来的权重还要再乘一次这个系数。
  - v4–v6 的 CF-SITES 给 VPS 设了 3 倍系数，主分组又把 Pages 和电信优选压到 0.5、0.6，等于把 VPS 硬推到前面。
- v7 的改法：
  - 删掉所有 smart 分组上的 policy-priority；不再建 CF-SITES，也不再加 Cloudflare IP 段规则。
  - VPS-A-CF 放到 SMART-NEXUS 列表末尾，这样延迟差不多时，它不会因为排位靠前而被多选。
  - 保留：国内直连规则、测速间隔 900 秒、Smart 学习设置。
  - 已用 node 测试：原有的系数会被清掉；重复执行结果不变；UUID 是占位符时不加节点。
- 取舍：Workers 节点本身连不上 Cloudflare 自己的 IP。如果某个节点没配好 PROXYIP（中转地址），访问 Cloudflare 托管的网站会失败一次，之后 Smart 会针对这个网站记住失败、改用别的节点。我判断这比硬推慢的 VPS 好。
- 需要用户确认：PROXY 分组选的是不是 SMART-NEXUS。如果选成了 VPS-MANUAL，全部流量都会走 VPS。
- 必须跟用户讲清楚的上限：88 个节点里约 85 个是 Cloudflare 节点，晚高峰的表现取决于 Cloudflare 在国内的线路。选节点只能在现有节点里挑最好的；如果这些节点本身都慢，换哪个都快不起来。

- 用户确认（image-14）：PROXY 分组选的是 **SMART-NEXUS** ✅。各分组当前所选节点的测速：ALAXEE 33 ms、STRAWBERRY 38 ms、PAGES 39 ms、MANUAL-SELECT 44 ms、SMART-NEXUS 55 ms，VPS-MANUAL（当前是 VPS-A-CF）347 ms。从国内看，Cloudflare 节点的延迟远低于 VPS，进一步说明 v4–v6 偏向 VPS 是错的。注意：这些数字只是延迟，不代表带宽。

### 8.13 用户反馈「Smart 挑不出下载最快的线路，IDM 下载慢，网页也没变快」→ v8（2026-11-22）
- 核对源码（vernesong/mihomo Alpha 分支 `component/smart/weight.go`）：
  - Smart 的权重里**确实有吞吐量**（`calculateTrafficFactor`、按场景分配的 `trafficWeight`；识别为下载类场景 sceneTransfer 时，这个权重是 1.8），但这只是在基础分（成功率、连接耗时、延迟）上再乘一个加成。
  - 更关键的是，这些数据只有在**用过这个节点之后**才有。下载往往发生在一个新的 CDN 域名上，Smart 对它没有历史数据，只能按延迟排序（见 `filterProxies`）。
  - mihomo 里没有任何分组是按吞吐量挑节点的：url-test、fallback、load-balance 看的都是延迟或存活状态。
- v8 的改法（已用真实 mihomo 1.19.34 内核 `-t` 校验通过：用 npm 包 @pkgship/mihomo-linux-amd64，geodata 从 MetaCubeX/meta-rules-dat 的 release 分支 sparse clone 下来；smart 分组临时换成 url-test 来测。node 测试重复执行结果不变）：
  1. 新建「下载加速」分组：load-balance + round-robin（轮流分配），成员复制自 SMART-NEXUS。新规则 `AND,((PROCESS-NAME,IDMan.exe),(NOT,((GEOIP,CN)))),下载加速`，放在 GEOSITE,cn 后面。IDM 一个文件开多条连接，轮流分给不同节点，相当于几条线路一起下载；IDM 会把更多分段交给快的连接。这个分组不设 url，直接沿用订阅源的测速结果，不会增加 Workers 请求次数。
     - 代价：少数把下载链接和 IP 绑定的网站，换了 IP 可能报错，IDM 会自动重试。
  2. `GEOSITE,geolocation-!cn,<MATCH 的目标>`，放在 GEOIP,CN 前面。原因：GEOIP 规则要先把域名解析成 IP 才能判断，所以原来每个外国网站都要先在本地查一次 DoH，然后才走代理。现在已知的外国域名直接按名字交给代理。
  3. 如果 find-process-mode 是 off，改成 strict。Clash Party 默认就是 strict。
- 没做的：主动测吞吐量的工具（PowerShell 读取 smart_weight_data.csv 出速度报告）。沙箱里没有 PowerShell 无法验证，所以先不给用户。备注：这个 CSV 在 `%APPDATA%\mihomo-party\work\`（可能在以配置 ID 命名的子目录里），其中 maxdownloadrate_kb、download_mb 存的是 log1p 之后的值，要用 expm1 还原；表里有 host_raw 等浏览记录，只能在本地汇总，不能发出去。
- 跟用户说清楚的上限：大约 85/88 是 Workers 节点，ws 方式每条新连接都要额外握手一次，这是这类节点本身的特点，换节点也改不掉。

### 8.14 用户实测：手动选 VPS 下载快，用 Smart 下载慢 → v9（2026-11-22）
- 这条证据直接说明，问题是 Smart 根本选不到 VPS，而不是 VPS 慢。原因：Smart 对新网站按延迟排序（tolerance 50），VPS 在国内测的延迟是 155 / 397 ms，Cloudflare 节点只有 33–55 ms，VPS 进不了候选，也就永远攒不到它下载快的数据（weight.go 里的吞吐量加成只对用过的节点生效）。
- v9 把「下载加速」改成 fallback [VPS-轮流, SMART-NEXUS]。VPS-轮流是一个隐藏的 load-balance round-robin 分组，成员是 SMART-NEXUS 里直接写在配置里的节点，也就是用户自己的 Alaxee-VPS-B 和 VPS-A-CF。已经失效的 VPS-A-USD-REALITY 本来就不在 SMART-NEXUS 里，所以不会混进来。
  - 好处：不用知道哪台 VPS 更快，IDM 会把更多分段交给快的那台；两台都不通时，fallback 自动改走 Smart。
  - 已用真实 mihomo 1.19.34 `-t` 校验通过，node 测试重复执行结果不变。Clash Party 支持 `hidden` 分组（mihomoApi.ts 里有过滤）。
- v8 的全节点轮流方案已经弃用（会把 VPS 冲淡到 2/88）。
- 还没做、等用户反馈的：视频是不是也该走 VPS。需要用户对比：手动选 VPS 和 Smart 各看一次 YouTube，哪个更流畅。用户确认后，再加 GEOSITE youtube 之类的规则，指向同一个分组。

### 8.15 用户否决 v9 → 测速助手 + v10（2026-11-25）
- 用户原话：v9「限制太多…别的节点不一定就比 vps 差…太简陋」。要求：在**全部节点**里按**真实下载速度**选，不能固定偏向某个节点。
- 核实结论：只靠覆写做不到。mihomo 的 url-test / fallback / smart 健康检查都只发 HTTP **HEAD**（`adapter/adapter.go` URLTest），量的是延迟，不是带宽；Smart 的吞吐量加成只来自已经跑过的真实流量。所以必须有一个程序**真的去下载**。用户问「必须得用额外的小程序吗？」，解释后同意（「做」）。
- 方案（两部分，缺了助手也能正常用）：
  1. **覆写 v10**（`overrides/smart-priority.js`）：保留 v7 的基础部分，去掉 v9 的 VPS-轮流 / 下载加速。新增：
     - `RM-测速`（隐藏，select，全部节点）+ 本机测速入口 listener `127.0.0.1:47890`，`proxy: RM-测速`（`listener/inbound/base.go` 的 SpecialProxy 字段），助手从这里下载，不影响用户流量；
     - `测速第1名`（可见）/ `RM-第2名` / `RM-第3名`（隐藏）：select，第一个成员是 SMART-NEXUS，所以助手不在时默认就是 Smart；
     - `RM-下载池` = load-balance round-robin [前三名]；`下载优选` = fallback [RM-下载池, SMART-NEXUS]；`视频优选` = fallback [测速第1名, SMART-NEXUS]；
     - 规则：IDMan.exe（非 CN IP）→ 下载优选；GEOSITE youtube/netflix/disney/hbo/primevideo/twitch/vimeo → 视频优选；网页仍走 Smart。
     - 已校验：mihomo 1.19.34 `-t` 通过；listener 和全部视频 GEOSITE 都能加载；重复执行结果不变。
  2. **测速助手**（`tools/helper/`，Go，只用标准库，Windows 单文件 exe 约 7.4 MB）：
     - 通过 Clash Party 的命名管道（`\\.\pipe\MihomoParty\mihomo-user-…`，不需要 secret）控制内核；找不到管道时，从 Clash Party 的 work 目录 config.yaml 读 external-controller。
     - 每轮：在 RM-测速 里逐个切节点，经 47890 下载同一个测试文件（3 条并发、几秒、几 MB 封顶），EWMA 计分；把前三名写进三个分组。第 1 名防抖：挑战者要快 20% 以上才换；节点连续失败 2 次立刻出局。
     - 节奏：第一次启动做完整测速（全部存活节点）；之后只有用户在用网时，才每小时快速复测「前 5 名 + 2 个最久没测的」（约 50 MB），每 12 小时一次完整测速（88 个节点约 300 MB）。用户正在大量下载（> 1.5 MB/s）时推迟。
     - 分组被重置（Clash Party 重载配置）时自动补回；退出 / 卸载时把三个分组交还给 SMART-NEXUS。
     - 安装：双击一次 → 复制到 `%LOCALAPPDATA%\RouteMind\`，写 `HKCU\…\Run` 的 RouteMind 开机自启。再双击 → 问是否卸载。状态在 `status.txt`，日志在 `log.txt`（2 MB 轮换）。
- 端到端测试（沙箱：真实 mihomo 1.19.34 + 假网络，节点按指定速率限速）：
  - 订阅节点不在 `GET /proxies` 里，只在 `GET /providers/proxies` 里，第一次只找到 1 个节点 → 已修复（合并两处）。
  - 测得 39.9 / 25.0 / 12.0 / 3.0 Mbps（设定 40 / 25 / 12 / 3），排名正确写入分组；对调速率后下一轮复测就换了第 1 名（快了 33%）。
  - 手动把分组改回 Smart → 助手下一分钟补回；模拟用户大量下载 → 推迟测速，下载结束后继续；收到退出信号 → 三个分组回到 SMART-NEXUS。
  - unix socket 方式（对应 Windows 管道）连接成功。单元测试 `go test` 覆盖计分、决策、选测节点、防抖。
- 没能验证的：**真实 Windows 上的管道发现**（沙箱没有 Windows）、SmartScreen 对未签名 exe 的提示、真实节点上的测试文件可用性（内置 3 个测试地址，按顺序挑能下的）。
- 用户确认（image-15/16）：v10 已生效。「测速第1名」有 90 个成员（SMART-NEXUS + 89 个节点），当前是 SMART-NEXUS，也就是助手还没跑完第一轮或者还没装；「下载优选」→ RM-下载池，「视频优选」→ 测速第1名，都正常；VPS-A-CF 也在列表里。另外看到 GLOBAL 选的是 REJECT，只有切到「全局」模式时才有影响。
- 用户反馈（2026-11-27）：「一点也不好用，有时候都没网了」。没有日志，也不知道助手有没有装上。
  - 我自己设计上的毛病：第 1 版装好 1 分钟后就开始完整测速（89 个节点，每个 3 条连接满速下 3 秒，一共 5 分钟以上），而且只在开始前检查一次用户是不是在下载（> 1.5 MB/s 才算忙），测到一半用户开始上网也不会停。快速复测的触发条件还恰好是「用户刚用过网」。所以测速期间会占满带宽，网页看起来像断网。
  - **第 2 版**：
    - 只在用户空闲时测：上一分钟平均 < 150 KB/s，而且当下 < 100 KB/s；装好后等 3 分钟才开始。
    - 每测一个节点前停 1.5 秒，量用户自己的流量；> 60 KB/s 就马上暂停，先用已经测到的结果设好分组。
    - 完整测速可以分几次做完（state.full_start），下次只测剩下的。
    - 测速更轻：2 条连接，完整测速 2.5 秒 / 3 MB，快速复测 3 秒 / 6 MB。
    - 升级：新版写 version.txt；双击新版时，如果正在运行的是旧版，就自动结束旧版、替换文件、重新启动，测速成绩保留。
  - 端到端测试：开始测速 5 秒后模拟看视频（500 KB/s），测完第 3 个节点就暂停；用户停下后只测剩下的 4 个，然后完成这一轮。
  - 还不确定的：断网也可能跟助手无关（症状 4「偶尔打不开」本来就有，多半是 Cloudflare 节点的问题）。要用户的 log.txt 才能分清楚。
- 用户（2026-11-27）：「完全没感到提升，我已经关掉了；没有真正能提升体验的东西就算了」。没有升级到第 2 版。
  - 结论：在现有节点池里换着挑（Smart、覆写、测速助手）提升有限，因为约 85/88 是免费的 Cloudflare Workers/Pages 节点，晚高峰时它们从国内出去的线路是共同的瓶颈。真正能提升的只有线路本身，比如去中国大陆方向有优化线路的 VPS，或者付费的专线服务，但需要用户花钱，由用户决定。
  - 已告诉用户怎么彻底还原：双击 exe 卸载（不然开机还会自启，而且直接结束进程不会把分组交还给 Smart），覆写换回 v7 或关掉。
- 用户（2026-11-27，随后又说）：「下载倒是感觉更快了，能用上吞吐量大的节点，但是浏览器体验变差了，老是断联」。说明测速助手选下载节点是有效的；问题在浏览器那边。
  - 原因判断：① v10 把浏览器里的视频网站（YouTube 等）固定给了「测速第1名」，但吞吐量最大的节点往往延迟很高（VPS-A-CF 约 380 ms），开网页、加载缩略图和评论都不稳；② 第 1 版助手测速时会占满带宽。
  - **v11**：去掉「视频优选」分组和全部视频网站规则，浏览器流量全部回到 Smart；只保留 IDM → 下载优选（实测最快的前三名轮流用，不通时退回 Smart）。助手升级到第 2 版（只在空闲时测，用户一上网就停）。
- 用户：「不能把延迟和吞吐量结合一下吗？下载速度不能慢，浏览器体验也要好，找个最优解」。
  - **v12 + 助手第 3 版**：每类流量按自己需要的标准选节点。
    - 下载（IDM）：只看吞吐量，用前三名（不变）。
    - 浏览器：先过吞吐量门槛（不低于 8 Mbps，且不低于最快节点的 20%，门槛最高 20 Mbps），再过延迟上限（不超过 max(最低延迟×2, 最低延迟+150 ms)），然后按延迟从低到高排；同一订阅源最多 3 个。选出的节点填进 RM-浏览1…6。「浏览优选」= smart [RM-浏览1…6, SMART-NEXUS]，每个网站用哪个仍由 Smart 按经验挑，6 个都不行的网站会改走 SMART-NEXUS。
    - 浏览优选 只插进 MATCH 指向的 select 分组（PROXY）最前面。助手第一次选好节点后才把 PROXY 切过去（只在 PROXY 当时是 SMART-NEXUS 时，并记下 browse_on，用户手动改回就不再动）；退出 / 卸载时切回。
    - 延迟的测法：在测速入口上用全新连接访问 2 次 generate_204，和吞吐量测速同一轮、同一个节点。**不用**内核的 `/proxies/<节点>/delay`，原因有两个（e2e 里实际碰到）：① 订阅源里的节点返回 404；② 测速网址不通时，会把节点标成不可用（alive=false），影响 Smart 和 fallback。量不出延迟时用测速的首字节时间代替。
    - 快速复测也会带上浏览器正在用的节点。
  - e2e（fakenet 支持 `端口=Mbps/延迟ms`）：7 个节点，实测延迟与设定一致（21/32/42/52/121/252/382 ms）。浏览器选中 D(32 ms, 69 Mbps)、B(42, 25)、E(52, 22)；A（21 ms，但只有 3 Mbps）、C/F（被订阅源上限挡掉或延迟超限）和 VPS-B（382 ms，下载最快）都没进浏览器位置；IDM 前三名是 VPS-B、D、C。PROXY 自动切到 浏览优选，退出后所有分组和 PROXY 都回到 SMART-NEXUS。
  - 没能验证的：真实 Smart 内核里「smart 分组套 select 分组」的表现（沙箱内核没有 smart，测试时换成了 url-test；源码里 Smart 把成员当普通代理处理，经验按成员名记）。
- 用户（v12 之后）：「下载速度确实没什么问题，但是上网体验感觉还是差了，不知道为什么」。
  - 已排除：内核在 select 分组切换时不会断开连接（vernesong hub/route/proxies.go updateProxy 只调用 Set 和 SetSelected）。
  - 判断：
    - ① 「浏览优选」是一个新的 Smart 分组，没有 SMART-NEXUS 几周积累的按网站经验；6 个位置多数是 Cloudflare Workers 节点，打开 Cloudflare 托管的网站经常失败，Smart 要失败几次才会改走 SMART-NEXUS。
    - ② 助手的「空闲」判断太松：读网页时停几秒就开始测，下一次点击要等测速。
  - 结论：浏览器交还 SMART-NEXUS，让用户在 PROXY 里手动点回去（助手 v3 记了 browse_on，不会再切回去）；下载继续走助手。
  - **助手第 4 版**：
    - 要连续 5 分钟安静（每分钟平均 < 50 KB/s）才开始测；
    - 测速进行中每 0.4 秒看一次 `/connections`，只算 chains 里没有 RM-测速 的连接（也就是用户自己的）；用户的连接 0.4 秒内下载超过 16 KB 就取消这次测速，结果作废、不算失败；
    - 不再自动把 PROXY 切到「浏览优选」。
  - e2e 验证：测速途中用户开网页，同一秒内暂停；被打断的节点没有记成失败。测试脚本放进仓库 tools/helper/e2e/（gen.js、sub.yaml），沙箱重置后可以直接重建。
- 用户：「我对原来的浏览器体验也不够满意，我是想提升，不是让你给我换回去」。
  - 核实源码后找到一个能直接提升浏览器的点：**Smart 看到的延迟数字不包含建连接的成本**。
    - Clash Party 默认 `unified-delay: true`（template.ts:108），界面上叫「内核设置 → 使用 1-RTT 延迟测试」。受控配置在覆写之后合并（factory.ts:224 deepMerge(currentProfile, controledMihomoConfig)），所以**覆写改不了，只能在界面上关**。
    - mihomo adapter.go URLTest：开着这个选项时，先建好连接、发第一个请求，然后只给第二个请求计时，于是 TCP/TLS/WS 握手和 Worker 连目标网站的时间都不算。可打开网页时大量是新连接，这部分正是要等的时间。
    - smart.go filterProxies：没有按网站积累经验的目标（新网站、少去的网站），候选节点按健康检查延迟排序，而且「相差 ≤ tolerance（50 ms）算一样，按列表顺序排」。用户的 CF 节点 1-RTT 延迟都在 33–55 ms，基本都落在 50 ms 以内，所以 Smart 给新网站挑节点**几乎只看列表顺序**。
    - 关掉 1-RTT 后，延迟就是完整的新连接耗时（几百 ms，节点之间差距明显），50 ms 的容差也能真正区分节点。Smart 已经积累的经验（按节点名记）不受影响。
  - 同时建议打开「TCP 并发」（默认关）：直连国内网站时同时连几个 IP，用最先连上的那个。
  - 已排除：ws early data。mihomo transport/vmess/websocket.go 会自动解析 path 里的 `?ed=`，CF 订阅生成的节点一般都带，多半已经开着。
  - 浏览器回到 SMART-NEXUS（保留它的经验），配合上面两个开关。浏览优选 分组先留着不用。
- 关掉 1-RTT 之后用户截的图：SMART-NEXUS 里节点延迟 437 ms 到两千多 ms（VPS-B 1485，VPS-A-CF 2055）；以前同一批节点都是 33–55 ms。不同节点建一条新连接的耗时相差 4–5 倍，以前 Smart 完全看不到这个差别。
  - PROXY 仍选着「浏览优选」。它里面的 RM-浏览1…6 按真实建连算是 411–2922 ms（RM-浏览2 最慢），说明助手 latProbe 挑出来的「低延迟」节点按真实建连算并不快。
  - **覆写 v13**：去掉 浏览优选 和 RM-浏览1…6（助手 v4 找不到这些位置会直接跳过，不用换助手）；SMART-NEXUS 放到 PROXY 最前面，selector 原来选的「浏览优选」不在列表里了，按 selector.go selectedProxy 的逻辑会自动选第一个，不用用户手动点；测速网址 http://…/generate_204 → https://（同一网址，延迟里包含 https 网页必有的那次加密握手，请求次数不变）；订阅源测速间隔保持 ≥900 秒（Cloudflare 免费额度）。node 模拟测试和 mihomo 1.19.34 -t 都通过，重复执行不会重复添加。
- 用户截图确认 v13 已生效：代理组 10 个，没有浏览优选，PROXY = SMART-NEXUS，下载优选 = Fallback RM-下载池。GLOBAL 原来选的浏览优选没了，按顺序落到第一个（DIRECT）；只影响「全局」模式，「规则」模式不受影响，已告诉用户。
- 用户：YouTube 还是卡，不管是不是高峰期，整体都一般。查了源码，找到一个专门影响 YouTube 的问题：
  - target.go GetEffectiveTarget：`rr4---sn-xxx.googlevideo.com` 归到 `*.googlevideo.com`，所以 Smart 是按整个视频域名积累经验的（这一点没问题）。
  - smart.go selectProxies / smartDialBatchBounds：某个目标有了「固定的赢家」（unwrap pin）后，每条连接只拨这一个节点，失败才换下一个。weight.go 里流媒体场景确实会算吞吐量，但只算**用过的节点**。所以 Smart 给视频选的是「连得快、不出错」的节点，选定之后就一直用，不会去试别的节点会不会更快。
  - 助手知道每个节点的真实下载速度，但现在只用在 IDM 上。
  - v10 当年失败的条件和现在不一样：v10 把整个 GEOSITE youtube（网页、缩略图、接口都在内）绑到 测速第1名，而且当时助手 v1/v2 会在用户上网时测速、占满带宽（v4 已修）。
  - 候选 v14：只把 googlevideo.com（纯视频数据）交给 fallback [测速第1名, SMART-NEXUS]，网页和缩略图仍走 Smart。
  - 改之前先要数据：YouTube「详细统计信息」（连接速度、缓冲区状况、丢帧数）+ Clash Party「连接」页搜 googlevideo（看走的是哪个节点、速度多少）。卡顿也可能是本机丢帧，或者线路本身慢，这两种情况换节点都没用。
- 用户截的数据（2026-12-02 22:14，1080p60 AV1）：
  - YouTube 连接速度 3230 Kbps，丢帧 4/842（电脑没问题），截图时缓冲 28 秒。
  - Clash Party 连接页：googlevideo 分在两个节点上（JP 电信优选 op.chinwa…、天诚优选1 KR），正在传数据的那条 338 KB/s（约 2.7 Mbps）。两个都不是 测速第1名。
  - 结论：卡的原因是视频数据走的节点太慢，1080p60 需要约 3–5 Mbps，现在正好卡在边上。
  - **覆写 v14** = v13 + `视频优选` fallback [测速第1名, RM-第2名, RM-第3名, SMART-NEXUS] + 规则 `DOMAIN-SUFFIX,googlevideo.com,视频优选`（放在 IDM 规则之后、geolocation-!cn 之前）。
    - 助手的测速文件第一个就是 dl.google.com（谷歌 CDN），跟 googlevideo 同属谷歌，测出来的速度有参考价值。
    - 测试：node 模拟 + 重复执行结果不变；mihomo 1.19.34 -t 通过；实际运行时 googlevideo 走「视频优选 (match DomainSuffix/googlevideo.com)」，www.youtube.com 仍走 PROXY。
- 用户：「光 youtube 也不行啊，不能我说哪个慢就处理哪个，没有更智能更一劳永逸的办法吗」。
  - 根本原因不只在 YouTube：凡是需要持续速度的流量（视频、下载），Smart 都只用「连得快、不出错」的节点，不会去试更快的；助手却知道每个节点的真实速度。
  - **测速助手 v5 + 覆写 v15**：助手每 5 秒看一次 /connections，按网站（heavyKey 归并：开头像编号的那段去掉，比如 `rr3---sn-x.googlevideo.com` → `+.googlevideo.com`；公共 CDN 域名不归并）累计下载量。2 分钟内 ≥ 20 MB 就记为大流量网站。不算：测速助手自己的连接、直连、IDM。14 天没再大流量就移除，最多 300 个。
  - 列表在本机 `http://127.0.0.1:47891/heavy.txt` 提供，覆写 v15 定义规则集 `rm-heavy`（http，domain，text，interval 600，proxy DIRECT）和规则 `RULE-SET,rm-heavy,大流量优选`。列表变化时调 `PUT /providers/rules/rm-heavy`，内核马上重读。
  - 大流量优选 = fallback [测速第1名, RM-第2名, RM-第3名, SMART-NEXUS]；保留 googlevideo.com 这条规则作为起始。
  - 内核行为（mihomo 1.19.34 实测）：
    - 启动时拿不到列表：重试约 7 秒后报错，然后照常运行，规则集为空。
    - PUT 之后 ruleCount 正确更新；列表为空也不报错。
    - 内核重启、助手不在时：用缓存文件 ruleset/rm-heavy.txt。
  - 端到端测试（fakenet）：
    - 「Smart」（测试里是 url-test）选的是延迟最低、只有 3 Mbps 的 A 节点；下载 26 MB 用了 69 秒。
    - 助手在第 57 秒发现 `+.vid.e2e.test`，内核 ruleCount 变成 1。
    - 换一个主机名再下 26 MB，走 `Alaxee-VPS-B ← 测速第1名 ← 大流量优选 (RuleSet rm-heavy)`，约 4 秒。
    - 同时普通网站 `www.page.e2e.test` 仍走 SMART-NEXUS。
  - 助手 v5 exe：sha256 534f7734…2d2409，7,950,336 字节。
- 用户：「图片网站怎么办……在不降低体验的情况下用连接最快的不是更好吗……要么吞吐量最大，要么连接最快，要么能连上就不再换，太死板」。
  - 核实 Smart 什么时候换节点（smart.go checkNodeQuality）：出错、卡死（发了请求没回应）、丢包严重、权重太低时才换；**慢但能用不会换**。
  - **测速助手 v6 + 覆写 v16**：改成一个连续的公式，不再三选一。
    - 预计时间 = 新连接延迟 + 典型大小 ÷ 下载速度。
    - 延迟优先用内核 /proxies 的 history（关掉 1-RTT 后就是完整的新连接耗时，每次测速都会记录），没有时用助手自己的 latProbe / 首字节时间。下载速度用助手实测的。
    - 两档：均衡优选（典型 1 MB）；大流量优选（典型 16 MB，不再只看吞吐量）。第 1 位有 15% 防抖，第 2、3 位按顺序替补，最后退回 SMART-NEXUS。
    - 网站分档按 2 分钟下载量：≥ 3 MB → rm-medium，≥ 20 MB → rm-heavy（可以从均衡升为大流量）。普通网页仍走 Smart。
    - IDM 仍然只看吞吐量（测速第1名…，多线程下载以速度为主）。
  - 单元测试：例子里 1 MB 档选「连得快、速度 40」的节点，而不是延迟 2 秒、速度 120 的；16 MB 档选「延迟 0.9 秒、速度 90」的。
  - 端到端测试（fakenet）：
    - 图片站下 4 MB：走「Smart」（url-test 选了 3 Mbps 的 A）用了 10.7 秒。被分进均衡档后走 D（32 ms、66 Mbps），只要 0.67 秒。
    - 视频站：先在 3 MB 时进均衡档，到 21 MB 时升为大流量档。之后 26 MB 走 VPS-B，2.4 秒（之前 69 秒）。
    - 普通网页仍走 SMART-NEXUS。
  - exe：sha256 4aa41775…1254c4，7,966,720 字节。

- 用户（v16 之后）：「有些网页加载不出来了，一直加载」。
  - 判断：v16 把学到的网站（2 分钟 ≥ 3 MB 就算，门槛低，很多普通网站的主域名和图片域名都会进来）交给「均衡优选 / 大流量优选」里**固定的一个节点**。Smart 会按网站记住「这个节点连这个网站会卡」，固定节点不会。88 个节点里约 67 个是 Cloudflare 节点，其中 Workers 搭的常常连不上本身托管在 Cloudflare 上的网站（连接建立了但一直没回应），表现正是「一直加载」。没有用户机器上的日志，这是最可能的原因，不是已证实的原因。
  - **测速助手 v7（覆写不变，仍是 v16）**，tools/helper/guard.go：
    - 每 2 秒看一次 /connections（新增字段 upload、start、metadata.network）。走这两档的 TCP 连接：发了请求、8 秒还收不到 200 字节，或者没收到回应就断了 → 记「卡住」；收到 ≥ 1 KB → 记「正常」。UDP（QUIC）不算。
    - 同一网站 3 分钟内卡住 2 次且没正常过，或卡住 3 次 → 马上移出列表（PUT 规则集），再 DELETE /connections/<id> 关掉卡住的连接让浏览器重试（重试就走 Smart）。之后 1 天内不再归档，再犯 2 天、4 天……最多 14 天（guard.json）。
    - 同一节点 10 分钟内让 2 个不同网站卡住或卡住 4 次 → 6 小时内不放进分档（cost = Inf），并唤醒主循环马上重新挑。
    - 走 Smart 的连接同时有 ≥ 3 条卡住 = 整个网络的问题，不记。
    - 测速时每个节点多访问一次 https://cp.cloudflare.com/generate_204（3 秒超时，试 2 次）：连不上的节点标记 cf_bad，不放进分档（IDM 的下载池不受影响）。
  - 单元测试：卡住 → 交还 + 关连接 + 1 天/2 天；有正常回应时不动；断开无回应算卡住；一个节点卡两个网站 → 拉黑；全网卡住时不记；分档跳过被拉黑和 cf_bad 的节点。
  - 端到端测试（fakenet 新增 -blackhole：D 节点连 *.cf.e2e.test 时接受连接但不回应）：
    - 关掉 Cloudflare 检查：图片站 img.cf.e2e.test 在均衡档、走 D。两个请求卡住，第 10.5 秒助手把网站交还 Smart 并关掉连接；再请求马上有数据（走 Smart）。
    - 打开 Cloudflare 检查（测试地址 probe.cf.e2e.test）：第一轮测速发现 D 连不上 → RM-均衡1 从 D 换成 B；图片站 0.04 秒打开。
  - exe：sha256 2c0bcb18…856284，8,002,560 字节。

- 用户（v7 之后）：「有时候还是会加载某些网页很慢……那么多节点总能找到一个能用的……用起来很便秘……不能光让我反馈，你应该找到理论上最好的方案」。
  - 源码核实（vernesong/mihomo Alpha，2026-12-05，adapter/outboundgroup/smart.go DialContext）：Smart 只在**拨号失败**时换节点重试（前 3 次逐个，之后每批 5 个并行）；拨号成功就把连接交出去。VLESS/WS 节点「拨号成功」= 到节点的 WebSocket 建好，节点再去连网站发生在这之后（NeedHandshake，第一次写入时）。所以「连上了但不回应」不会重试，只能等浏览器超时；Smart 只记下首字节延迟，供以后挑节点参考。
  - 理论：网页一次建几十条新连接，每条只押一个节点。单条卡住概率 p，n 条至少卡一条 = 1 − (1 − p)^n（p = 3%、n = 30 → 60%）。对冲请求（hedged request，《The Tail at Scale》，Dean & Barroso 2013）：超过正常回应时间（第 75 百分位）还没回应就经过另一个独立节点再发一次，谁先回应用谁。两个独立节点同时卡住 ≈ p²（0.09%），30 条 → 约 3%；额外连接约 25%（只有慢的那四分之一才叫替补）。
  - **测速助手 v8 + 覆写 v17**（tools/helper/race.go）：
    - 内核：`AND,((NETWORK,TCP),(DST-PORT,443),(GEOSITE,geolocation-!cn)),网页竞速`，以及 MATCH 前的 `AND,((NETWORK,TCP),(DST-PORT,443)),网页竞速`。网页竞速 = fallback [RM-竞速入口（http 127.0.0.1:47892）, 原兜底分组]，interval 120，max-failed-times 2。
    - 助手经过 listener rm-race0/1/2（47893–47895，绑原兜底分组、RM-均衡1、RM-均衡2）出去。只对 TLS（第一段是握手记录 0x16 0x03）做竞速：把完整的 ClientHello 发给各路，第一路先收到网站数据的胜出，其余关掉。非 TLS 只走 Smart。
    - 叫替补的时机：Smart 一路最近 300 次回应时间的第 75 百分位，限制在 0.3～1.5 秒（数据不够时 0.7 秒）；某一路直接失败马上叫下一路。某网站替补赢的比例（滑动平均）≥ 0.5 且至少 3 次 → 一开始就各路同时走。
    - 图片类网站（rm-medium）：均衡优选 = fallback [RM-竞速入口-均衡（47896）, RM-均衡1..3, SMART-NEXUS]，先走均衡第 1 名，没回应再叫 Smart、第 2 名。
    - 输的 Smart 一路继续等到回应或 15 秒，所以能精确算出「只用 Smart」的等待时间。status.txt 最前面是「网页体检」：现在实际 vs 只用 Smart 的中位数、90 百分位、超过 5 秒的比例、替补赢的比例和节点，并用规则判断慢在哪里（新连接本身慢 / Smart 卡住 / 两路都慢 / 晚高峰）。
    - 助手启动后马上让内核重测入口（GET /proxies/<入口>/delay），不用等 2 分钟。
    - 有分组用 include-all 时不启用（入口会被塞进 Smart，绕成圈）。
  - 单元测试（加 -race）：Smart 快时不叫替补；Smart 不回应 → 0.7 秒后替补回应；Smart 直接失败 → 马上替补；替补连赢 3 次 → 之后立刻同时走；非 TLS 只走 Smart；图片入口先走均衡第 1 名；体检报告内容。
  - 端到端测试（fakenet 新增 -tls :18443 自签 https；A 节点（Smart 选中）连 *.cf.e2e.test 不回应）：
    - 只用 Smart：12 秒超时，打不开。
    - 经过 7890（规则 → 网页竞速）：0.74 秒（0.7 秒叫替补 D）。学会后 0.036 秒。
    - 普通网站 0.02～0.03 秒（不叫替补）；大文件经过竞速约 58 Mbps（D 节点上限 60）。
    - 助手关掉：6 次请求全部成功（内核自动改走 PROXY）。助手再启动：1 秒内改回网页竞速。
  - exe：sha256 bb95065f…bd477aa，8,096,256 字节。

- 用户问：「收集本机数据」收集的数据有没有用？源码核实（vernesong/mihomo Alpha，component/smart/lightgbm/collector.go，adapter/outboundgroup/smart.go collectConnectionData）：
  - 写到内核工作目录的 `smart_weight_data.csv`（Clash Party 的 mihomoWorkDir() = 应用数据目录\work，分配置工作目录时在其子目录。用户电脑上 `%APPDATA%\mihomo-party` 不存在——打包后应用名可能是 productName「Clash Party」，或是便携版 data 目录；最可靠的打开方式：托盘图标右键 → 打开目录 → 工作目录）；表头不匹配时旧文件改名为 `.bak.<时间>`。超过 smart-collector-size（覆写设 100 MB）就停止收集。
  - 每行一条连接：success/failure、connect_time、latency、上传/下载量和最高速率、时长、loss_rate、目标 ASN/国家/端口、group_name、node_name、host_raw、ip_raw、weight（Smart 自己算的分数）、weight_source（LightGBM/Traditional）、timestamp。
  - 内核从不读这个文件，只是给用户训练自己的 Model.bin 用；标签是 Smart 自己的分数，训练出来只会模仿现有打分，意义不大。
  - 对诊断有用：历史上每条连接用的节点、建连耗时、失败、丢包、时间 → 可以做「v17 之前」的基线。含浏览记录（域名、IP），只在临时目录分析，不进 Git。

- **收集数据分析结果（2026-11-22 至 12-05，v18 依据）**：只记汇总数字，不记网站名、IP、节点地址。
  - 数据：SMART-NEXUS 12.2 万条连接，2454 个网站，258 个节点名。「等待」= 建连时间 + 首包时间；CSV 里是 EMA 后再取 log1p 的值，按 EMA 公式 (2·旧+4·新)/6 反推出单次值。
  - 总体：等待中位数 691 ms，p90 1965 ms，超过 3 s 的 3.1%，超过 5 s 的 0.9%。
  - **原因一（能修）**：名字含「电信优选」的 20 个节点（按域名接入）拿到约 31% 的连接，但同一网站、同一 3 小时窗口比较（988 组），首包等待中位数 1175 ms，按 IP 优选的节点 597 ms；75% 的组里 IP 类更快，晚上 88%；12 天里每天都是 IP 类更快（53%–94%）。它们慢在首包（中位数 388 vs 211 ms，p90 1228 vs 611 ms），建连也慢（552 vs 323 ms）。Smart 给它们的分数只低一点（0.89 vs 1.01），不足以让开。模拟换成同网站同时段 IP 类节点的实测：中位数 691→618 ms，p90 1965→1681 ms，超过 2 s 的连接 9.6%→6.7%。→ v18 给 Smart 分组设 `policy-priority: 电信优选:0.6`（分数打六折，不禁用；源码里 weight×factor，AllowedWeight 0.4，冷启动排序 factor 高的在前）。
  - **原因二（选节点修不了）**：晚上变慢。建连中位数凌晨 2–9 点 262 ms，晚上 19–24 点 501 ms（p90 505→1513 ms）；同时在用的 32 个节点里晚上中位数是凌晨的 1.74 倍，连非 Cloudflare 的 VPS-B 也从 581 到 841 ms，所以主要是本机到境外的线路晚上拥堵。超过 3 s 的连接凌晨 0.4%、晚上约 5%，这部分是 v8 网页竞速针对的卡顿。
  - 节点名变化快：IP 类 211 个节点名，寿命中位数约 5 小时；28% 的连接用的是出现不到 24 小时的节点名。Smart 按节点名记经验，订阅一刷新就重新学；IP 类即使是新名字也更快，所以暂不处理。
  - 「发了请求却几乎没收到回应」的连接约 10%，但 IP 类和电信优选类在同网站同时段一样（11.4% vs 11.1%），主要是网站自身行为（广告、浏览器取消等），不能当作节点失败。CSV 里 failure 计数的增量也包含这类关闭，不能直接当失败率。
  - CSV 有约 200 行被并发写坏（列数不对、UTF-8 截断），已跳过。

- **测速助手一直没测成（v9 依据）**：用户截图「测速第1名 → SMART-NEXUS」、status.txt 只有「网页体检 0 条」，log.txt 从第 7 版启动起没有任何「测速开始」。
  原因：开测条件是「连续 5 分钟、每分钟平均下载 < 50 KB/s」，用户开着电脑时几乎一直在用网（视频等），关机前等不到。于是所有依赖测速成绩的部分（下载优选、均衡/大流量优选、网页竞速替补）都原样走 Smart——这也解释了之前「完全没感到提升」。
  另：网页竞速只有一路时直接放行不计时，体检显示 0 条，误导成「用得少」。log 里「已让内核改回经过网页竞速」反复出现：内核对入口的检查偶尔失败（只有 Smart 一路、5 秒超时）。v9 修复见 tools/README.md。

- **v9 第一份网页体检（v10 依据）**：484 条网页连接，实际 p50 0.3 秒 / p90 0.6 秒 / 超过 5 秒 0%；只用 Smart p50 0.6 秒 / p90 5.1 秒 / 超过 5 秒 10.3%（47 条 15 秒内完全没回应）。
  更正前面「约 10% 没回应主要是网站自身行为」的判断：至少这一批里，Smart 那一路 15 秒没回应时，替补节点照样很快拿到了回应，所以主要是 Smart 选的节点或线路的问题，不是网站。
  替补赢 80%，几乎都是同一个 HK 节点；内核延迟（每 15 分钟一起测全部节点）普遍 1–2 秒，跟真实网页回应时间（约 0.3 秒）对不上，导致挑替补时把这个节点换掉。→ v10 改用真实网页回应时间。

- **v10 网页体检（v11 依据）**：8297 条 / 24 小时，实际 p50 0.6 秒 / p90 1.4 秒 / 超过 5 秒 0.3%；只用 Smart p90 1.8 秒 / 超过 5 秒 2.3%（v9 那段是 10.3%，那段时间 Smart 的节点特别差）。叫替补 33%，替补先回应 15%。异常：均衡优选三个位置全是没测过下载的节点，测出 104 Mbps 的节点进不去。推断是 Cloudflare 检查（3 秒、一次失败就挡、只查测过的节点）把测过的快节点误挡；v11 放宽到 8 秒 + 连续 2 次、没测过的也查，并在 status.txt 写出挡掉原因，下一份数据可以直接确认。

- **v11 数据 + IDM 掉速（v12 依据）**：网页体检 9836 条 / 24 小时，实际 p90 1.6 秒、超过 5 秒 0.2%；只用 Smart p90 2.0 秒、超过 5 秒 2.1%。叫替补 37%，替补先回应 20%（VPS-B 1351 次）。v11 的 Cloudflare 检查（8 秒、连续 2 次）显示下载前 10 名里 7 个确实连不上 Cloudflare 上的网站、3 个内核判定不可用，均衡/大流量优选只剩 VPS-B（网页实测 916 ms）和 VPS-A-CF（2669 ms）——这是实测结果，不是偏向 VPS。用户反馈 IDM 一开始快、后面几十 KB：测速只量 2～3 秒，看不出 Workers 转发大文件中途被限制（edgetunnel #1557、#1364）。v12 加下载监护，按真实下载换节点并让 IDM 续传。

- **v12 第一份下载监护（v13 依据）**：约 1.1 GB，两个主力节点平均 3.3 / 2.8 MB/s；4 次判定里 2 次是「0 KB/s」（连接空着或卡住分不清），把最好的 HK 节点停了 6 小时，属误伤；同一次慢被重复加重。v13：0 字节只重连不暂停、暂停期不加重、下载池优先用可用节点。还有约 43 MB 走了法兰克福节点和 VPS-B（都不在下载池前三），推测是下载池暂时不可用、退回了 Smart，v13 的报告会写出这部分有多少。

- **v13 后 IDM 下载不了（v14 依据）**：用户反馈，无日志。助手唯一能直接打断进行中下载的动作是关连接（v12 起，v13 更频繁）；一次性 / 会过期的下载链接、以及 IDM 等用户点「开始下载」时空着的第一条连接，被关后都会失败。v14 彻底不关连接，只把掉速节点移出下载池。教训：会打断用户正在进行的事的动作，代价不对称，不要做。

- **v14 后「速度还是慢」（v15 + 覆写 v19 依据）**：节点持续速度约 3 MB/s / 个，远低于 2～3 秒测速值；下载池只有 3 个节点；下载优选的 fallback 健康检查在 IDM 跑满网络时可能超时，把 IDM 切到 Smart 的低速节点。v19 下载池 6 个、无健康检查、下载优选改 select；v15 慢节点不进池、报告 IDM 合计速度和连接数。没有用户线路带宽数据，无法判断上限在节点还是在线路，下一份报告的「IDM 合计最快」可以回答。

- **v15 第一份 IDM 合计（v16 依据）**：下载时平均 2.4 MB/s、最快 14.0 MB/s（线路至少能跑 112 Mbps）、同时最多 32 条连接；掉速判定 36 次，前 15 名停了 13 个——按节点合计比较在多连接时误判，反而把 IDM 推到慢节点和网页替补 VPS-B 上（VPS-B 网页实测 0.9 → 2.0 秒）。678 MB 没走下载池（统计时段含 v19 之前）。网页：只用 Smart 卡住 2.4%，竞速后 0.2%。v16 按每条连接判定、最多停 3 个、清空旧停用、替补不给 IDM。

- **v16 报告（v17 依据）**：误判消失（3 次，均为每条 21～27 KB/s vs 529 KB/s），但 IDM 合计仍 2.2 MB/s（最快 19.7 MB/s，线路至少 158 Mbps），另有 21 次「停满 3 个后又有节点每条慢 10 倍以上」。结论：测速爆发值（≈10 MB/s）与真实持续速度（每节点 0.3～1.5 MB/s）几乎无关，按测速名次补位会不断补进慢节点。v17 用 IDM 真实下载里的「每条连接 ÷ 同一下载最快节点」给下载池排序。同期均衡优选只剩 VPS-A-CF（1971 ms）：其余节点被 CF 检查排除，VPS-B 原因未确认（可能是被 IDM 占满时的卡住暂停，6 小时后自动恢复）。

- **v17 报告（12-09 11:21，v18 依据）**：真实下载排序生效（测速第 1 名真下载仅 26%；在用节点 1.5～1.6 MB/s、相对 78～92%），IDM 合计 v16 后约 3.0 MB/s（之前约 2.0），最多 76 条连接，峰值 95 MB/s（可疑）。网页 24 小时：>5 秒 1.7%（之前 0.2%），只用 Smart 4.5%（之前 2.4%），「两路都慢」1.7%。混杂因素：晚高峰、夜里替补只剩 VPS-A-CF（VPS-B 早上已回到 660 ms，符合 6 小时暂停后恢复）、IDM 一天 17 GB。v18 先按「IDM 是否在下载」「晚上与否」分开统计再决定怎么改。

- **浏览器扩展 alaxee-Proxy 的「智能分流（试用）」会干扰网页体验和体检统计**（用户 12-09 告知已改用它；代码核对 `src/smart-beta-policy.js` v0.4.1）：试用时忽略白名单，所有域名先走代理；某域名经代理成功满 3 次后，会把这个域名整个切成**直连试验**（最长 2 分钟，到第一个请求结束为止），失败则冷却 1 小时后可再试。被墙的网站直连会一直等到超时，试验期间这个网站的页面就卡住，每小时左右可能重演一次；这些直连请求不经过 Clash，RouteMind 看不到。另外被切成直连的域名从体检里消失（12-09 网页连接数 9849 → 8259），前后两次体检的数字不能直接比。该项目自己的 README 也写着「暂不建议使用」「已收到开启后网页超时的反馈」。建议扩展用固定「全部走代理 127.0.0.1:7890」，分流交给 Clash 规则。

- **12-09 22:13 报告（v19 依据）**：仍是 v17 在运行（无 v18 统计行）。网页实际 >5 秒 2.3%、只用 Smart 4.5%（277 条无回应）、两路都慢 2.3%；替补实际只有 VPS-B（赢 719 次，夜里 831 ms / 7.9 Mbps），大流量优选第 1 名同为 VPS-B——大流量与网页替补共用一个慢节点（同 v15 时 IDM 占用 VPS-B 的机制）。v19 让大流量优选避开替补，否则交还 Smart。

- **用户 12-09：扩展的智能分流已关，但它「能让一些不容易显示的页面显示出来」（v20 依据）**：经代理打不开的典型原因——Cloudflare Workers 节点连不上 Cloudflare 上的网站（v11 检查里前 10 名 7～9 个不通过）、网站拒绝数据中心/代理 IP，而网页竞速的替补实际只有 VPS-B，Smart 和替补都失败时页面就出不来（22:13 两路都慢 2.3%）。v20：只对这类网站（24 小时 ≥ 2 次且 ≥ 25%）由助手在后台直连验证（证书校验防 DNS 污染、2 次都 < 3 秒），通过才改走直连；直连卡住或复查失败即撤回。代替扩展「拿正在打开的页面试直连」的做法。已在 mihomo 1.19.34 上核对：`/connections` 里这类连接 `rule = RuleSet`、`rulePayload = rm-direct`；`/configs` 的 `tun.enable` 可读。

- **用户：v20 替代不了扩展的效果（v21 依据）**：通读 alaxee-Proxy v0.4.1 源码。扩展的智能分流对每个域名先走代理积累 3 个成功样本（按资源类型 + 大小分组），然后进行最长 2 分钟的直连试验（每次试验只用 1 个请求）；同组各 ≥ 3 个样本后，直连「中位数 ≤ 代理 × 0.8 且快 ≥ 100 ms」或「成功率高出 ≥ 20% 且不慢于 3 倍」就保持直连 1 小时；直连一次失败即退回代理并冷却 1 小时；风险选项开启时，代理失败 2 次也可开始试验。即效果主要来自「直连更快」，不是「代理打不开」——v20 只覆盖后者。v21 把直连做成网页竞速的一路（经 Clash 直连出口验证：证书 + 状态码/跳转对照），与 Smart 同时出发、先回应者胜；e2e（mihomo 1.19.34 + listener `proxy: DIRECT`）中 github.com 37 条连接直连先回应 29 条。

## 9. 下一步

1. ~~用户截图 8 个分组~~ → 已完成，隐患基本未命中，保留「使用自动 Smart 规则覆写」。
2. ~~启用 v1~~ → 已启用，但在 edgetunnel 配置下没起作用。
3. 用户确认当前配置是不是特意切到 edgetunnel 的；不是的话切回 Alaxee-Merged-Mihomo（它包含全部节点和那 ~3 个非 Cloudflare 后备）。
4. ~~用 v2 替换~~ → 已生效（但是在 edgetunnel 配置上）。
4b. ~~切到 Alaxee-Merged-Mihomo，用 v3 替换~~ → 已完成，只收到日志最后一屏（第 6 节）。
4c. ~~需要日志上半部分~~ → 已收到（第 7 节），v4 已写好。
5'. 用户：关闭「使用自动 Smart 规则覆写」→ 用 v4 替换「新建 JS」→ 截执行日志 → 正常使用几天，反馈「国内网站快没快、还会不会打不开」。
6'. 之后按价值排序（可选）：① Cloudflare 后台看每日请求数是否接近 10 万（1 分钟，能验证「晚上挂」的猜测）；② 修好 VPS-A（多一个非 CF 节点，CF-SITES 更稳）；③ LightGBM 开/关对比。自训练模型不做（第 8 节）。
5. 之后的方向（按价值排序，暂不展开）：中转地址（PROXYIP）质量 → 每日请求额度 → 修好那台坏掉的 VPS。
7. 当前（2026-11-25）：用户用 v10 替换「新建 JS」→ 双击一次 routemind-helper.exe → 几分钟后看 status.txt 和「测速第1名」分组 → 反馈 IDM / 视频是否变快。出问题要 log.txt 或截图。
