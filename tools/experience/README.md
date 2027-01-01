# 代理下载续传复测

开发者可用 Node.js 22 以上版本离线检查回环端口校验、区间响应、续传和文件完整性。

```powershell
npm test --prefix tools/experience
```

## 公开样本

手动复测需要 curl 和可用的本地 HTTP 代理。仅在当前测试窗口指定端口，脚本通过该入口请求固定的公开样本。

```powershell
$env:LAB_D = Read-Host '日常代理端口'
```

续传实验默认先取 4 MiB，再从偏移处取剩余数据。检查两次 HTTP 206 的区间、长度及拼接摘要。`interrupt` 以每秒 1 MiB 为上限发起整文件请求，6 秒时中断，读取实际文件长度后续传。两种模式都要求强 ETag 或有效的 Last-Modified 作为 If-Range。若首次请求没有收到有效数据，实验失败。实验只验证 curl 和公开源，无法覆盖 IDM 队列或崩溃恢复。

```powershell
node tools/experience/resume.cjs
```

```powershell
node tools/experience/resume.cjs interrupt
```

### 同一大文件的两个来源

续传实验的第二个参数可选 `google`、`aliyun`，省略时仍用 Python 样本。`resumeMs` 从发起续传计至拼接校验完成，包含磁盘读写。每次成功约 76 MB。

```powershell
node tools/experience/resume.cjs interrupt google
```

```powershell
node tools/experience/resume.cjs interrupt aliyun
```

`range` 模式固定从 4 MiB 处续传，适合比较请求数。第三个参数默认 `single`，只请求剩余区间一次。显式选择 `split` 才将剩余数据分成最多四段并行请求。每个请求限时 55 秒，不重试，沿用首段的 `If-Range`。所有区间都通过校验后按偏移拼接，再校验整包。任一请求失败都计为本次失败。失败时 `received` 和 `http` 对应按偏移排序的首个 curl 错误。测试结束删除临时文件，不修改 IDM、浏览器或面板设置。

```powershell
node tools/experience/resume.cjs range aliyun single
```

```powershell
node tools/experience/resume.cjs range aliyun split
```

### IDM 单任务复核

仅在 Windows 上获准新增下载记录时操作。使用 `fixture('google')` 和 `fixture('aliyun')` 对应的两个固定公开地址，一次一个任务。每次新建独立空目录，使用随机文件名。不要读取原队列、改代理或连接数，也不要用全局队列开关模拟断线。

1. [命令行](https://www.internetdownloadmanager.com/support/command_line.html)启动成功不代表开始下载。需要明确提交反馈时，用 [IDM COM 接口](https://www.internetdownloadmanager.com/support/idm_api.html)的 `IDMan.CIDMLinkTransmitter`，调用 `SendLinkToIDM(URL, null, null, null, null, null, 目录, 文件名, 1)`。`S_OK` 仅记录为提交成功，不作为下载完成证据。
2. 从启动提交程序开始计时。只定位文件名完全匹配或带进度百分比前缀的本次独立窗口，核对所属程序。90 秒时分别记录文件是否可校验、是否有进度、进度是否增长。若未完成，继续观察同一任务至 180 秒，**不要重复提交**。保留 90 秒超时记录，另列迟到结果。未见窗口和文件时标记为原因未明，不能直接判断网络超时。
3. 只有在同一测试窗口确认文件、大小、下载中状态和支持续传后，才可对该测试任务单独暂停。待界面明确显示已暂停且开始按钮可用，再恢复，记录前后进度。无法唯一定位时跳过。暂停试验与整包用时分开统计。
4. 仅当指定文件可读、大小和官方 SHA-256 均匹配时计为成功。不要运行或解压。只清理本次已完成且通过校验的文件和空目录。
