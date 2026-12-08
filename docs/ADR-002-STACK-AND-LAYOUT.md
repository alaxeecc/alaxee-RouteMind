# ADR-002 — 实现语言、运行形态与仓库布局

- 状态：Accepted
- 日期：2026-12-08
- 关联：`ARCHITECTURE.md` §8–9、`ROADMAP.md` Phase 1

## 1. 背景

Phase 1 开工前必须确定实现语言、运行形态与仓库布局，否则 SQLite 接入、凭据存储、打包与自启动方案均无法落地。

## 2. 决策

**Python 3.12+（下限 3.12、上限 <3.14），`uv` 管理依赖与虚拟环境，src 布局。**

理由：

- 后续 LightGBM 回归 / Learning-to-Rank（`lightgbm.lambdarank`）、pandas / numpy 统计是 Python 一等公民，与项目 Phase 5 目标直接对齐；
- `httpx` 支持异步、自定义代理（测试入站）与精细计时，是分段计时（隧道 / TLS / TTFB）的实现基础；
- `sqlite3` 标准库 + WAL 满足本地时序存储；`keyring` 直连 Windows 凭据管理器保存 Controller Secret；
- `FastAPI` + `uvicorn` 提供 loopback-only 本地 API，Phase 6 可复用为 Web 面板后端；CLI 用 `typer`；
- 质量链成熟：`pytest`、`ruff`、`mypy`；
- 交付：开发期 venv；交付期 PyInstaller 单目录；开机自启用 Windows 任务计划程序。

## 3. 否决的备选方案

| 方案 | 否决理由 |
|---|---|
| Go | ML / 统计生态弱，LightGBM 需跨语言调用；其单二进制优势可由 PyInstaller 部分弥补 |
| C# / .NET | Windows 原生集成好，但 LightGBM / LTR 生态不如 Python；个人项目开发效率优先 |
| Node / TypeScript | 数值计算与 ML 生态弱，与 Phase 5 目标不匹配 |
| Go 探测核心 + Python ML 双语言 | 个人项目维护成本过高；两语言间数据接口本来就是 SQLite，无净收益 |

## 4. 运行形态

- Windows 11 本地应用，进程内含：Probe Scheduler、探测器、SQLite、本地 API。
- 本地 API 仅监听 `127.0.0.1`；CLI 为主要交互入口；Web 面板留待 Phase 6。
- Controller Secret 存 Windows 凭据管理器（`keyring`），不以明文落配置文件、不进 Git。

## 5. 仓库布局（目标形态，Phase 1 起逐步创建）

```text
alaxee-RouteMind/
├── README.md
├── PROJECT_STATE.md
├── LICENSE                    # 决策后添加
├── .gitignore
├── docs/                      # 方案、ADR、诊断报告（脱敏后）
├── configs/
│   ├── probe_targets.example.yaml
│   └── mihomo-probe-block.example.yaml   # ADR-001 专用测试组片段
├── src/routemind/
│   ├── adapter/               # Mihomo Adapter（读写分离）
│   ├── probe/                 # scheduler / health / https / throughput
│   ├── store/                 # SQLite schema 与迁移
│   ├── features/              # 滚动统计与置信度
│   ├── ranker/                # 场景化规则排名
│   ├── policy/                # 决策与安全控制（Phase 4）
│   └── cli.py
├── tests/
└── scripts/                   # 诊断与维护脚本
```

## 6. 后果

- 第一个实现工作单元（Phase 1）：`pyproject.toml` + uv.lock（提交锁文件）+ SQLite 迁移骨架 + 只读适配器 + L1 delay 探测；届时才创建 `src/`。
- 依赖全部锁定版本；`.gitignore` 已覆盖数据库、模型、日志、凭据等运行时产物。
- 若后续因性能需要引入第二语言，须先更新本 ADR 并说明收益。
