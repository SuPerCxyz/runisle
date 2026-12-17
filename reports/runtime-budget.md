# 累计运行时限与空闲动作验收

2026-12-12 使用 PostgreSQL、生产 Jailer、Firecracker v1.16.2 和 Chromium 验证迁移 `0032`。REST 与 MCP 共用 Compare-and-Set 和幂等更新。132 项 MCP 原始合同的 SHA-256 为 `bfa5ad2c970aa53d7a0eb082a8dc711b2130bd08d5d76c512a298b8ef536ac52`。

| 路径 | 验证结果 |
| --- | --- |
| PostgreSQL 旧库升级 | 从 `0031` 逐项迁移并重跑。重复 RUNNING 观测只计一次。旧库已关闭区间保留 30 秒，仍运行区间保留原起点。两个已结束区间的暂停沙箱保留 49 秒。UTC 时钟和迁移后的活动起点由数据库确认。 |
| 持久队列 | 用两个扫描器竞争同一空闲期限，只入队一次。新服务接手原 operation，执行租约过期后不再阻挡空闲。较晚到达的累计期限优先于已过期的空闲动作，计算入口返回 `EXPIRED`。 |
| 审查回归 | 上游 timeout 请求失回执后通过同一实例读取得到确认，夹具只写一次。旧 Active Session 仍显示 RUNNING 的阶段，会话复用和就绪已经被耗尽的预算拦截。Native 已获正常退出证据的关机在写回执失败后继续清理。 |
| 真实活动与租约 | 已接受 exec、非空 PTY 输入和成功文件写入更新最近活动。幂等重放、空终端输入、只读健康检查和刷新不推迟空闲。TestRun 当前尝试保活适用的组件，旧尝试不能借用该租约。 |
| REST、MCP 与 OpenAPI | MCP 创建策略，MCP 修改 idle，REST 读取并清除时限。检查不支持的 E2B 正常关机、旧版本拒绝、时钟独立和原定时删除路径。 |
| Native Chromium 实机 | `kvm2` 上真实 Guest 文件经管理台修改。空闲暂停后时钟冻结，恢复原 VMM 后原字节仍可读、硬期限相同、累计时长继续计入。随后空闲正常关机，回执为 `STOPPED`。临时数据库、控制面、Host Agent、cgroup 和目录已清理。Playwright 1 项通过，耗时 21.8 秒。 |
| E2B 操作恢复 | Provider 协议夹具丢失首次 pause 回执，换 worker 后只做所属实例观测一次，验证 `HIBERNATED` 和冻结时钟。真实 Embed v0.32.0 定向测试通过，耗时 10.03 秒。使用固定受保护 build，验证 TTL 放宽、清除、重新限制、空闲 Pause → HIBERNATED、恢复新 incarnation、剩余预算和明确终止。 |

测试选择器

```bash
go test -p 1 -count=1 -v ./internal/platform ./internal/httpapi \
  -run 'TestPostgres(HardExpiry|ScheduledDeletion|RuntimeBudget|OpenAPIWire)'
go test -count=1 -v ./internal/httpapi -run '^TestPostgresLiveE2BIdleRuntimeBudget$'
pnpm --dir frontend test:ui tests/management-console.spec.ts \
  --grep 'apply idle pause and resume the same Native Guest'
```

Go 集成测试需要隔离的 `RUNISLE_TEST_DATABASE_URL`。Native 浏览器用例需要验证了驻留暂停和正常关机的专用 Host，设置 `RUNISLE_UI_TEST_NATIVE_BUDGET_TEMPLATE` 并提供管理台测试凭据私有文件。真实 Embed 入口沿用固定构建和私有 API key 文件。 [生命周期手册](../docs/LIFECYCLE.md) · [Native Host 配置](../docs/NATIVE_RUNTIME.md) · [E2B 固定部署](e2b-runtime.md)

首次真实正常关机使用 Guest `poweroff` 后控制面正确保持 `UNKNOWN`。固定版 Firecracker x86 没有虚拟 ACPI 电源管理。改为先同步再执行 `reboot=k` 对应的 i8042 重置，复验确认 VMM 自身退出。Native 累计预算依赖可用的控制面与接受请求的 Host，节点失联时的物理上限仍由已有硬期限机制负责。提前保存、独立保留期限和自动恢复继续跟踪。 [Firecracker v1.16.2 FAQ](https://github.com/firecracker-microvm/firecracker/blob/v1.16.2/FAQ.md#how-can-i-gracefully-reboot-the-guest-how-can-i-gracefully-poweroff-the-guest)
