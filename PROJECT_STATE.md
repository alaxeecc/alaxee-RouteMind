# PROJECT_STATE

- 项目：ALAXEE RouteMind；阶段：Phase 1 手动测量预览，非正式发布。
- 用户环境：Windows 11、Clash Party **2.0.5**、Mihomo Smart `alpha-smart-6a80483`。
- 目标架构见 ADR-003：先观察、影子比较，再在用户同意及回退条件满足后逐步迁移；每个受控代理组最多一个写入决策者，旧助手不是必须永久保留的终点。

## 已实现与用户环境验证

- 当前版本支持手动单节点测量、同目标 A/B 交替对照（显示每轮顺序和结果，但不保存、不排名）、三个固定目标的交叉检查、可选本地伪名汇总、同目标两节点历史并列（不排名）、一次性连接概况和环境检查。展示的中位数只针对成功请求；HTTP 408/504 不直接归因节点。没有后台测速、自动调度、场景排名或代理组写入。
- 早期版本在用户 Windows 的真实内核上成功读取版本和 37 条代理条目；单次延迟 1506 ms；重复测量 3/3、中位数 1478 ms。另一次保存测量 3/3、中位数 1315 ms，`history` 和 `stats` 正确读取该批记录。
- 以上不代表当前版本在用户环境全部验证：新流量预检、节点复核、其他目标、桌面交互、构建输出、故障处理及锁仍需集中实测；不能据此认定场景效果或长期排名。

## Windows 自动验证

- GitHub Actions 在 Windows 上以 Python 3.12 和 3.13 执行测试、lint 和类型检查；真实跨进程互斥、本地自建命名管道的通信与超时取消均通过。
- 模拟控制器测试验证单次测量到 SQLite 保存/读取，以及忙碌、节点类型变化和中途忙碌时停止并不保存部分结果；测试未连接真实内核或网络。
- CI 用真实 Tk、模拟数据和临时数据库验证部分按钮流程及长结果滚动；以 Python 3.12 构建的 PyInstaller 文件夹产物已在 CI 打开并关闭。未进行视觉、DPI 或用户环境验收；预览工件可由 CI 按需临时生成。
- 预览打包验证：运行 [48178202045](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48178202045) 在双版本测试通过后构建并运行启动/关闭测试，生成来自 `37ab307` 的未签名 Windows 文件夹工件，2026-12-15 22:38 UTC 到期。工件是临时预览，不是正式发布；需保留整个文件夹，尚未在用户环境验证。
- 最近功能验证示例：运行 [48176329193](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48176329193)，测试范围与限制以具体运行内容为准；确认弹窗本身仍用模拟测试。

## 边界与下一步

1. 先完成一次合并的用户 Windows 集成测试，检验真实内核、界面、保护及构建；明确哪些步骤会产生少量流量。不要要求用户逐个小版本反复测试。
2. 动态管道名不能认证对端；连接数据可能含域名、地址和进程信息，仅读入内存处理。流量阈值未针对用户网络校准，可能误停或漏判。
3. 会话内互斥不能控制旧助手、其他程序或其他会话；测试通道隔离与旧助手实际职责仍需核实。暂不切换代理组、不修改 Clash Party 配置或关闭旧助手。
4. 本地数据库中的节点标识只是伪名，数据库本身也包含密钥；不分享数据库、节点名单、订阅 URL、凭据、控制器密钥或原始连接日志。逻辑删除不保证擦除备份或磁盘残留。
5. 保持其他 ALAXEE 仓库不变；对外发布或贡献前确认许可证。

详细功能、隐私、当前局限与开发命令见 `docs/PHASE1-PLAN.md`。

- GitHub Actions run [48179592637](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48179592637) at `c2809c7` passed Windows 3.12/3.13 tests and packaged startup; the same-target historical side-by-side uses independent saved batches, not paired experiments. The earlier temporary preview from `37ab307` does not contain this feature.
- Windows CI run [48180723134](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48180723134) at `347154b` passed after result wording changes; actual environment still needs validation.

- CI run [48180961409](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48180961409) at `2601ac1` failed in the Windows Python 3.13 test step; the failure detail could not be retrieved in this environment, so its cause is unknown. The subsequent run [48182023234](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48182023234) at `5651a39` passed both versions, including high-scaling scroll checks. A later success does not explain the earlier failure; CI now emits bounded failed-test annotations for diagnosis if it recurs.

- Run [48183097099](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48183097099) at `8519d27`: Windows 3.13 passed the normal suite plus four additional consecutive runs; 3.12 suite and packaged startup also passed. The original one-off failure still has no known cause. Further four-pass stress is opt-in to limit CI usage.
- Windows CI run 48198924636 at `22a334b` did not pass the new full GUI/fake-pipe integration: Python 3.13 reported a Tcl `auto.tcl` missing-file error, and the 3.12 test did not complete before the run was cancelled. Cause not yet established; the test is being isolated in a time-limited subprocess for investigation. This failure is not evidence that the user's Clash Party or the released app is at fault, and is distinct from the earlier unexplained CI failure.
- Follow-up run 48199513193 at `702903d` passed the GUI/fake-pipe integration on Windows 3.12 and 3.13 after moving it into a time-limited child process. This reduces cross-test Tcl interference and bounds hangs, but the specific cause of the prior missing-file error and hang has not been proven. Real user environment remains untested.
- Stress run 48199686463 at `7b6c552` reproduced a Tcl/Tk script loading error in a different native Tk test on Windows 3.13. All real-Tk tests are now isolated into separate time-limited child processes; this is a test-harness mitigation, not proof of root cause or product correctness. Further repeated Windows validation is required.
- Stress run [48199984059](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48199984059) at `bc3cc0f` passed Windows 3.12 and 3.13, including four additional 3.13 suite runs after isolating all real-Tk tests; the 3.12 packaged window also passed its startup/close smoke test. This is encouraging but does not establish the cause of the earlier Tcl/Tk failures or validate the real Clash Party environment. The earlier preview artifact predates these changes and should be rebuilt for the consolidated user test.
- Consolidated-test preview: [run 48201579327](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48201579327) passed Windows 3.12/3.13, four additional 3.13 runs, and startup/close of the exact packaged preview built from `628c94a`. Artifact `RouteMind-windows-preview-628c94a15eaa9fb11edf1980884154c223683bf1`, ID 16237535162, SHA-256 of the Actions ZIP `f9d01f484c8d7d2c4b87d34d4addfc5dc93a444eeb90310d659d33f0783fee27`, expires 2026-12-16 01:06:32 UTC. It is unsigned, requires repository Actions access, and has not been tested against the user's real Clash Party or visually accepted.
- User feedback on the consolidated Windows preview test: “试了功能都没问题” (all tested functions worked). This is a broad user report, not a detailed step-by-step log or evidence of long-term stability, isolated measurement traffic, automatic routing effectiveness, or the earlier CI Tcl/Tk root cause. The preview still performs manual measurements only and does not switch proxy groups.
- 后续改进：单节点手动测量在桌面及 CLI 按实际顺序展示每次延迟或 HTTP 408/504；仅本次内存展示，显式保存依然只保存汇总，历史无法还原逐次结果。未改变请求预算，也不自动调度或切换；用户实测反馈针对此前预览，不涵盖此改动。
- 后续改进：多目标手动检查按实际请求顺序显示各目标逐次结果，同时保留各目标汇总；不增加流量，不保存多目标结果，异常或取消不返回部分结果。这项改动尚未经过用户环境实测。
- 修正历史时间：此前延迟点击保存会把保存时间当成测量时间。新单节点测量在完成时捕获系统时间，保存时使用它；清理仍以当前时间为准，未来时间或超过 30 天的结果拒绝保存。旧记录可能是保存时间，无法还原，历史展示已标注；系统时钟不准仍影响结果。详见 ADR-005。此改动尚未经用户实测。
- 结果解释改进：单节点、对照和多目标结果区分控制接口 HTTP 408/504 与目标网站状态，说明内核延迟值不是下载速度或目标网页内容验证；有超时响应时提示中位数排除了这些请求，成功次数不同不宜直接比较。仅增加说明，不改变探测行为或产生排名；用户尚未实测这一改动。
- 新增「每日记录 A」与 CLI `daily-history`：对所选节点和单一目标的已保存完整批次按 UTC 日历分组，明确空白日期并非失败，今天仅到查询时刻；这不是全天可用率或排名，旧记录时间和超时有局限。只读现有本地库，不自动探测，GUI 保留未保存结果确认。该功能尚未经过用户实测，详见 ADR-006。
- 为后续影子对照新增当前选路基线：GUI「查看当前代理组」经确认后只读一次组名与内核上报的当前项，CLI 默认仅显示计数、显式参数才显示名称。不测速、不保存、不刷新或切换；当前项可能是嵌套组，不证明实际流量或控制者。界面/CLI 名称可能敏感，勿分享；尚未在用户实际 Clash Party 环境测试。详见 ADR-007。
- 开始核心判断开发：新增独立纯函数及 CLI 显式 `compare --rounds 4 --advice`，仅对本次同目标四轮完整 A/B 数据执行试验性延迟判断或弃权，不额外探测、不保存、不读取当前组、不执行切换。阈值未经校准，不能代表真实体验或用于自动切换；不是实时智能选路或完整影子试运行。详见 ADR-008，尚未在用户环境实测。
- 核心进展：CLI 手动 `compare --rounds 4 --advice --group` 支持在四轮实验前后只读直接 Selector 基线，并在稳定时将未校准的单目标延迟建议与当前项并列；当前项/成员变化或证据不足则不作建议。没有自动选路、持续监控或切换。双快照不能证明真实流量、排除中途变化或发现实际写入者；尚未在用户环境验证。详见 ADR-009。
- 手动基线对照每次测速前复用既有节点盘点复核组当前项与成员；一旦变化立即停止，不显示部分数据或建议。无新增主动测速，仍不能排除快照间变化后恢复或同名替换，尚未在用户环境验证。
- 新增命令 `shadow <Selector组名>`：从当前直接节点出发，随机抽取同组另一个可测直接候选，自动完成一次有预算的四轮对照，输出试验性建议或弃权；检测到组变化时停止。手动触发，不是自动调度或切换；随机候选不代表最好，不能证明真实用网体验，未在用户环境验证。详见 ADR-010。
- Windows 构建增加独立控制台程序 `cli/RouteMind-cli.exe`，提供无 GUI 的手动影子实验入口；与运行文件同目录分发，CI 应验证帮助启动，尚未在用户真实环境验证。不会后台测速或切换。
- Windows CLI 打包验证曾在 CI `48214018062`、`48214215542`、`48214426553` 失败；定位到重定向输出使用 cp1252，无法输出中文帮助。CLI 入口已配置 UTF-8 输出并补充测试，修复尚待 Windows CI 验证。此前旧 GUI 预览不受此次新增 CLI 打包结果证明影响。
- Follow-up Windows CI [48214633230](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48214633230) at `71161f7` passed 3.12/3.13, including building the independent console executable and checking its `--help` / `shadow --help` output after UTF-8 fix. This smoke test does not connect to real Clash Party or validate the shadow policy's effectiveness.
- 手动 `shadow` 现在锁定本批首次发现的管道名称（每次请求重新发现并核对）并限制整个实验最多 120 秒；遇到管道变化或时间过期/异常停止，不输出建议。管道名称无法认证对端，同名重建与发现/连接竞争仍存在，已发请求不保证立即停止；此改动尚未在用户环境实测。
- Windows 自动化新增影子实验的真实命名管道与模拟控制器联调：验证管道绑定、当前组选候选、八次模拟结果和建议生成，测试跳过实际等待与流量采样，不访问真实网络或 Clash Party；需以对应 CI 结果为准。
- CI [48215358641](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48215358641) failed on Python 3.12 due to a double-close race in the new fake-pipe test cleanup, not a demonstrated product failure. After fixing cleanup, [48215545505](https://github.com/alaxeecc/alaxee-RouteMind/actions/runs/48215545505) at `3b17bd6` passed Windows 3.12/3.13, including the real named-pipe/fake-controller shadow path and packaged GUI/console help smoke checks; real user environment remains unverified.
- 已实现可选保存完整成对影子实验到独立本地库（默认不保存），及按相同当前/候选/目标分组的本地历史和独立清理；原单节点历史清理不清除该库。只存伪名和四轮测量，伪名密钥同库，不可分享；不自动探测、排名或切换。仅从已保存批次观察，存在选择性保存、随机抽样和同名配置变化偏差；详见 ADR-011。尚未在用户真实环境测试。
- 影子实验显式保存后，新增只针对同组、同一有序节点对、目标和方法的近 24 小时跨批次重复性线索；至少三批、时间跨度和新鲜度达门槛且没有相反/弃权，才显示线索。未来时间、异常或超量记录中止，不触发切换；选择性保存、随机候选、系统时钟和同名替换均限制其意义。阈值未校准、真实体验和用户环境未验证，见 ADR-012。
- 增加一次性、前台、限额 `shadow-watch`：最多三批、24 次测速，批间等待 15 分钟，固定候选和管道名称，复核原始组基线；不保存、不切换、无自动重试或系统启动。等待异常/忙碌/组变化等停止。仅供自动观察实验，不等于自动选路；真实用户环境及体验改善未验证，ADR-013。
- 新增完全离线的虚拟切换/回退状态机和竞争注入测试；模型刻意假设未证实的版本化原子条件写，不连控制器、不处理真实建议，不能用于实际切换。覆盖证据过期、冷却、时钟倒退、ABA、外部写入和写结果不明，见 ADR-014。
- 前台自动影子观察支持显式 `--multi-target`，以原有 24 次预算在三个分时批次中比较同一随机候选与当前项；两项为同一服务的不同协议，各目标仅一次，输出跨目标线索而非重复证据，不保存、不切换。尚未在真实环境测试，见 ADR-015。
