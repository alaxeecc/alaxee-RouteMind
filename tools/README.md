# tools/diag_readonly.py

只回答一个问题：**Smart 现在在用哪些节点，还有多少候选节点它根本没在看。**

故意不做的：不测速、不排名、不改配置、不切节点。它只读内核里已有的记录，所以不产生任何流量，对你上网零影响，可以随便重复运行。

## 关于 secret：你不用管

secret 是客户端给自己的本地控制接口设的一串随机密码，防止别的程序随便改你的代理设置。它藏在 Clash Party 的配置文件里，**本来就不该让用户手动去挖**。

脚本会自己找：

1. 先在 Clash Party 自己的配置目录里翻出 `external-controller` 地址和 `secret`；
2. 找不到就试几个常见的本地端口（9090 等）。

所以正常情况下你只需要两件事：**Clash Party 正在运行**、**电脑里有 Python**。

## 怎么跑

```bat
python tools\diag_readonly.py
```

就这样。不用设环境变量，不用填密码。

只有在自动查找失败时，才需要手动补：

```bat
python tools\diag_readonly.py --url http://127.0.0.1:9090 --secret 你的secret
```

想粘贴给我看结论，加 `--json`，会多输出一段结构化摘要（不含 secret、不含节点凭据）。

## 结果怎么看

只有三个地方重要：

1. **`承载判断`** —— 如果显示「没有组把流量交给 Smart」，那 Smart 一直在空转，此时其它优化全部没有意义。
2. **`Smart 的权重接口`** —— 200 且有权重，说明能读到它自己的评分；404 说明这个版本没暴露，不影响后面。
3. **`数据覆盖`** —— 这是唯一决定"值不值得做"的数字。近 24 小时内没有延迟记录的节点，等于在 Smart 眼里不存在。

## 对应的下一步

| 覆盖情况 | 含义 | 下一步 |
|---|---|---|
| Smart 未承载 | 它在空转 | 先在客户端里选回 Smart Group，其它都别做 |
| 覆盖 ≥ 80% | 它看得已经比较全 | **不做主动探测**。改走"用它自己的参数和模型"这条线 |
| 覆盖 50–80% | 有盲区但不算瞎 | 做一次小范围验证：只补测盲区里的节点 |
| 覆盖 < 50% | 大部分节点它根本没看 | 值得做主动探测，再把结论写回它的策略优先级 |

这张表就是本项目的 Go / No-Go 判据。**如果第一行或第二行命中，我会直接建议你停下来。**

## vps/cf-tunnel-setup.sh（VPS 端，经 Cloudflare 隧道接入）

这个脚本是给国内连不上的 VPS-A 用的：它在 VPS 上单独装一套 Xray 和 cloudflared，让流量走 Cloudflare 隧道进来，不碰 VPS 上原有的设置。仓库里的版本只有占位符（`__HOST__ __UUID__ __WSPATH__ __PORT__`），填好真实值的版本只在对话里给用户，**不入库**。卸载命令写在脚本开头的注释里。2026-11-22 已在真实 VPS 上跑通（见 `docs/ENV_FINDINGS.md` §8.10）。

## helper/（测速助手，Windows）

作用：电脑空闲时，经过每个节点真实下载一小段测试文件、再量一次新连接的延迟。
- 下载（IDM）：下载最快的前三名 → 「测速第1名 / RM-第2名 / RM-第3名」。
- 浏览器：下载速度够用（≥ 8–20 Mbps）、延迟又低的最多 6 个节点 → 「RM-浏览1…6」。覆写 v12 的「浏览优选」（Smart 分组）在这 6 个和 SMART-NEXUS 之间按网站挑。
助手没在运行时，这些分组默认就是 SMART-NEXUS。

需要：Clash Party 已打开，并且已换上覆写 v12（`overrides/smart-priority.js`）。

- 安装：双击 `helper/release/routemind-helper.exe` 一次。它会复制到 `%LOCALAPPDATA%\RouteMind\`，并设为开机自启（注册表 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run` 里的 `RouteMind`）。
- 看状态：`%LOCALAPPDATA%\RouteMind\status.txt`（当前排名），`log.txt`（每轮测速记录）。
- 卸载：再双击一次，选「是」。三个分组会交还给 Smart，自启项和文件夹会删掉。
- 什么时候测：只在你没在用网时（上一分钟平均 < 150 KB/s）。测到一半你开始上网，会在 2 秒内停下，等你空闲了再接着测剩下的节点。
- 流量：完整测速每个节点最多 3 MB（88 个节点约 200 MB，每 12 小时一轮，可以分几次测完）；你用过网后，每小时复测 7 个节点（每个最多 6 MB）。
- 升级：双击新版 exe，会自动替换正在运行的旧版，测速成绩保留。

开发：
```
cd tools/helper
go test ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-H windowsgui -s -w" -o release/routemind-helper.exe .
# 本机联调（Linux）：--once 测一轮就退出；--fast 缩短间隔；--controller/--secret 或 RM_CTL_UNIX 指定内核
go build -o /tmp/rmh . && RM_DATA_DIR=/tmp/rmhdata /tmp/rmh --once --controller http://127.0.0.1:9090 --secret xxx
# 假网络（端口=Mbps/延迟ms）：go run ./e2e/fakenet -file 127.0.0.1:18080 -nodes 21001=3/20,21002=12/300
# 联调时加 --latency-url http://127.0.0.1:18080/204（沙箱访问不了 gstatic）
```

## 覆写 v13（2026-11-22）
浏览器全交给 SMART-NEXUS：去掉 v12 的「浏览优选」/RM-浏览1…6，SMART-NEXUS 放到 PROXY 最前面，测速网址 http→https。
需要在 Clash Party「内核设置」里关掉「使用 1-RTT 延迟测试」（覆写改不了这一项）。下载部分（下载优选 + 测速助手 v4）不变。

## 覆写 v14（2026-12-02）
v13 + YouTube 视频数据（只限 googlevideo.com）→ 视频优选 = fallback [测速第1名, RM-第2名, RM-第3名, SMART-NEXUS]。网页、缩略图仍走 Smart。测速助手不用换（仍是 v4）。

## 测速助手 v5 + 覆写 v15（2026-12-02）
助手新增「大流量网站自动学习」（tools/helper/heavy.go）：某个网站 2 分钟内下载 ≥ 20 MB → 加进规则集 rm-heavy（本机 127.0.0.1:47891 提供）
→ 覆写 v15 的「大流量优选」（测速前三 → SMART-NEXUS）。网页仍由 Smart 选。升级：双击新的 routemind-helper.exe。

## 测速助手 v6 + 覆写 v16（2026-12-02）
按「预计等多久 = 新连接延迟 + 典型大小 ÷ 下载速度」挑节点（tools/helper/tiers.go）：
均衡优选（1 MB，图片类网站，2 分钟内 ≥ 3 MB 自动归入 rm-medium）、大流量优选（16 MB，视频/大文件，≥ 20 MB 归入 rm-heavy）。普通网页仍走 Smart，IDM 仍看吞吐量。

## 测速助手 v7（覆写仍是 v16）
「能连上」优先（tools/helper/guard.go）：走均衡优选 / 大流量优选的网站一卡住（8 秒没回应或没回应就断）就交还 Smart、关掉卡住的连接；
经常卡住的节点 6 小时内不进分档；测速时顺便检查能不能连上托管在 Cloudflare 上的网站，连不上的节点不进分档。
测试参数：`--cf-url URL|none`；fakenet `-blackhole 端口=域名后缀`。

## 覆写 v18（测速助手仍是 v8）

在 v17 基础上只多一件事：Smart 分组设 `policy-priority: 电信优选:0.6`。依据是本机「收集数据」两周的汇总（见 docs/ENV_FINDINGS.md「收集数据分析结果」）：同一网站、同一时段，名字含「电信优选」的节点首包等待约是 IP 优选节点的两倍，晚上约 2.5 倍，却拿到约 31% 的连接。六折只是降低分数，别的节点都不行时仍会用到。撤销：覆写里删掉 `DEMOTE` 那几行，或者回到 v17（提交 67fe6c9）。

## 测速助手 v8 + 覆写 v17（网页竞速）
每条加密网页连接（TCP 443）先走原兜底分组（Smart），超过正常回应时间（第 75 百分位，0.3～1.5 秒）还没回应，
再经过「均衡优选」前两名各发一次 ClientHello，谁先回应用谁（对冲请求）。替补经常赢的网站，之后一开始就同时走。
图片类网站先走均衡第 1 名。status.txt 最前面是「网页体检」：实际等待 vs 只用 Smart 的等待。
端口：47892 / 47896（助手的入口），47893–47895（覆写加的 listener，助手经过它们出去）。调试：环境变量 RM_DEBUG_RACE=1。
