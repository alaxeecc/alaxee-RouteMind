# 工具说明

用户安装及回退请看[使用说明](../docs/USER_GUIDE.md)，架构、隐私与验证限制请看[仓库梳理](../docs/REPOSITORY_REVIEW.md)。

## 测速助手 `helper/`

Windows 程序在 `helper/release/`；源代码、单元测试及联调工具都在 `helper/`。已发布程序与覆写为 v22；工作区源码与覆写是未发布的 v23，尚未构建发布包。程序会访问内核控制接口、测节点、更新专用分组及规则，产生额外网络请求和流量；不是只读程序。

开发者在 `tools/helper` 下执行：

```sh
go test ./...
go vet ./...
node e2e/rules.test.js  # 离线覆写规则回归（需要 Node.js）
GOOS=windows GOARCH=amd64 go vet ./...
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags '-H windowsgui -s -w' -o release/routemind-helper.exe .
```

发布前须同步更新压缩包、核对内容及哈希；`override.js` 必须与 `overrides/smart-priority.js` 完全一致。`e2e/` 是模拟网络和测试配置生成器，生成配置将 Smart 换成普通 `url-test`，因此不构成对真实 Smart 的完整测试。禁止把真实订阅、凭据或用户流量数据放入测试。

## 只读诊断 `diag_readonly.py`

早期诊断工具读取本地内核和配置，不负责当前选路；它的输出可能包含敏感的节点或环境信息，分享前须审查。其早期对 Smart 节点覆盖率的推断不能当成当前决策依据。日常使用不需要运行。

## VPS 工具 `vps/cf-tunnel-setup.sh`

历史 VPS 端部署工具，包含占位符，需要在服务器执行；不是普通安装流程，也不是只读脚本。需要时先审查脚本和服务器现有配置、备份并征得用户同意。不要提交填入真实连接信息的脚本。
