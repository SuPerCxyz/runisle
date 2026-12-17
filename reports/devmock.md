# 开发用 MockProvider 验收

2026-12-14，Go 1.26.8。本项只检验开发模式中的运行时接口、故障路径和生产入口拒绝。没有启动 VM、操作 KVM 或访问宿主命令。真实 Provider 的资源、版本和就绪证据另见 [E2B](e2b-runtime.md)、[Native](native-runtime.md)和[两节点失联与回联](native-two-hosts.md)。

~~~bash
go test -race -count=1 -p 1 -v ./scripts/devmock/...
go run ./scripts/devmock/run --simulate
go list -buildvcs=false -deps ./cmd/runisle
~~~

六个顶层测试通过，模拟器包 1.018 秒，入口包 1.012 秒。独立演练显式输出 `simulation_only=true`、`provider_kind=mock_development`、版本 `simulator/1`。首次创建按计划丢失回执，依据唯一创建键重查得到同一条实例记录。Guest 就绪为 `unverified`，命令能力为 `unsupported`。释放后核实记录不存在。其他断言如下。

| 测试 | 核验行为 |
| --- | --- |
| `TestExplicitDevelopmentBoundary` | 未授权和零值实例不可使用。真实 `platform.Service.ConfigureRuntime` 在任何数据库操作前拒绝该 kind。 |
| `TestCreationReplayAndOwnership` | 同键同输入返回同一实例和原期限，冲突输入拒绝。错误实例、错误归属的连接与释放均拒绝。重复释放幂等。 |
| `TestNoExecutionOrFalseReadiness` | 不支持模板、卷和宿主命令。传入在隔离临时目录创建文件的参数，实际未创建文件。无伪造 Guest 就绪、PID、退出或重连结果。 |
| `TestDeadlinesAndCancellation` | 取消的创建和终止没有副作用，连接不续期，硬截止后无法继续。 |
| `TestConcurrentCreation` | 八个并发调用只形成同一记录，只有一次失回执。 |
| `TestExplicitSimulation` | 空参数、错误参数和额外参数均拒绝。显式开发路径完整执行并输出上述证据。 |

源码包无 Git 元数据，第一次 `go list` 因 VCS 状态检查退出。关闭构建的 VCS 标记后重新执行 `go list -buildvcs=false -deps ./cmd/runisle` 成功，304 项依赖没有引入 `scripts/devmock`。该目录不属于生产镜像的构建输入。
