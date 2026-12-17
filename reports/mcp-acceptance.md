# MCP 工具验收

2026-12-12。基于迁移 0047 组合，使用锁定的官方 Go SDK、PostgreSQL 17.12 和当前合同。原合同 SHA-256 保持为 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。详见[逐工具表](mcp-matrix.md)和[去重事件](mcp-events.json)。

## 0049 合并回归

合入 0048 仓库身份与 0049 自动保存后再次执行 `bash scripts/test-mcp-matrix.sh`。39 个顶层测试及脚本要求的子场景均通过，脚本退出 0，用时 114 秒。对比 `reports/mcp-events.json`，本轮 1,301 个 PostgreSQL 观测与原表中同类行逐项相同，未新增或缺失。另 27 个观测来自下文两个独立 KVM 场景。用 `python3 scripts/mcp-evidence.py report < reports/mcp-events.json` 再生报表，输出与已存文件字节一致。

## 观察结果

- 独立注册测试逐项校验 132 个处理器、权限和输入输出拒绝。两协议、两传输、两角色共 1,056 次非法调用。无运行时配置的管理员可发现 82 个，另 50 个拒绝为能力未启用。只读用户可发现 43 个，80 个权限拒绝，9 个能力未启用。逐项比较枚举和线上的 schema，并验证响应文本和结构化数据一致。生产枚举随实际能力、配置与授权变化。
- 本机隔离库运行 39 个顶层测试。三个包分别耗时 0.697、101.617 和 0.903 秒。补强推送响应及无授权和已消费授权的错误核验后，单独复测该用例 1.31 秒通过，报表使用最新一轮推送结果。包含真实进程 stdio、HTTP、数据库、受控本机 TLS 仓库、临时文件和模拟 Runtime。116 个工具有有效业务响应。创建项目通过四种传输和协议组合重放，确认数据库仅创建一项。绝大多数有效业务请求使用 HTTP。四种组合的逐项拒绝验证不能证明每项业务已在四种组合分别执行。
- kvm2 实测 `TestNativePTYKVM` 13.97 秒，补齐 16 个工具。包括 Guest 文件变更和校验、列表与目录监视、指标、进程取消、终端收发和调整尺寸、暂停、完整快照和恢复。关闭时重启 worker，确认 EOF、子进程消失和实际 VMM 回收。数据库、网络和测试目录已清理。
- kvm2 实测 `TestNativeMatrixKVM` 204.82 秒，其中 REST 与 MCP 子测试 175.09 秒。执行 Linux Chromium、Firefox 和 WebKit。新 MCP 会话通过 `test_run_get` 与授权资源读回原始预览，锁定原环境，使用 `include_only` 仅复跑失败单元，核对修订与独立的新尝试。实机复跑保留预期断言失败，本机夹具另验失败后成功，初始结果均不被覆写。后续在创建中取消、验证目标修订变更失效，容器、数据库、网络和临时目录全部释放。
- 132 个工具均至少一次收到 `ok` 或 `accepted`。103 个收到过 `ok`，另有 29 个仅收到过 `accepted`。逐工具表保留对应断言。工具受理与实际操作结果分开判断，例如项目删除先进入保留，测试仅推进独立夹具行的时间。镜像构建在此批验证取消和失败，成功路径在[真实构建报告](image-builds.md)单列。受控推送仅使用临时仓库。没有访问用户私有仓库、生产实例或真实外部托管账号。

## 故障和复验

- 首轮索引删除后 REST 重放返回 404。现仅在项目活动且原主体、凭据、权限代次、操作、资源与请求全部匹配时返回既有回执。测试覆盖跨主体、轮换凭据、降权与权限恢复、项目编辑权限删除再授予、同名新索引、项目保留和删除。旧授权不可删除替换对象。
- 首轮失败复跑把夹具的基础设施错误误认成断言失败。现在按实际 failed、error 或 timed_out 找到唯一失败单元，要求来源已清理，并独立核实新结果。未发布的修订返回 needs_sync 和精确修订信息。未上传的 Connector 清单返回 NOT_FOUND，服务端没有从本地代读。
- 报表不保存原始请求、响应、凭据或日志，重复观测按工具、传输、协议、类别和测试名去重。不会从代码中出现的工具名推断成功。

## 复现

先预装锁定的 PostgreSQL 容器镜像、Go、Python 3.10 以上、Git、Docker 和项目测试所需工具。数据库脚本只绑定本机临时端口，使用隔离临时凭据。可在开发机运行以下命令，标准输出只含五列事件。

```bash
set -euo pipefail
bash scripts/test-mcp-matrix.sh > pg.events
```

在已获授权且具备锁定的内核、Firecracker、BusyBox 和 Playwright 测试镜像的独立 Linux KVM 节点上串行运行。入口沿用原 Native 验证脚本的环境与依赖要求，不要将失败的输出用于报表。

```bash
set -euo pipefail
export RUNISLE_TEST_MCP_MATRIX=1
RUNISLE_NATIVE_SMOKE_PTY=1 bash scripts/test-native-kvm.sh | python3 scripts/mcp-evidence.py capture-pty > pty.events
bash scripts/test-native-playwright.sh product | python3 scripts/mcp-evidence.py capture-browser > browser.events
```

将同一轮的三份脱敏事件放在一起。缺少指定用例、协议组合、有效业务响应或后续断言会使对应步骤失败。

```bash
set -euo pipefail
cat pg.events pty.events browser.events | python3 scripts/mcp-evidence.py combine > mcp-events.json
python3 scripts/mcp-evidence.py report < mcp-events.json > mcp-matrix.md
```

仅重建已有表格时，可直接执行以下命令。

```bash
python3 scripts/mcp-evidence.py report < reports/mcp-events.json | cmp - reports/mcp-matrix.md
```
