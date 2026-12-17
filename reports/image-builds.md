# 受限模板构建验收

2026-12-12，迁移 0043 隔离候选。实测固定的 Native Firecracker 最小模板和 E2B Embed 工作区模板。构建成功后只生成隔离修订。两种模板都验证了发布前拒绝、显式发布、按结果修订创建实际沙箱、退役后不再允许新分配。

## 实际兼容组合

| 项目 | Native | E2B Embed |
| --- | --- | --- |
| 制作方法 | 固定内核、Jailer、VMM、静态 BusyBox、Guest Agent 组装 ext4 | 固定基础 build、锁定 SDK 2.46.0、Workspace helper 创建新模板及不可变 build |
| 实际启动 | Linux amd64，Firecracker v1.16.2，内核 6.1.155+，runisle-guest/1 | Linux amd64，envd 0.10.0，非特权用户，SDK 和控制面分别启动验证 |
| 配方许可声明 | GPL-2.0-only | Apache-2.0 |
| 实测工具 | BusyBox 1.37.0，`/bin/busybox` 为默认 | BusyBox 1.36.1 默认，Python 3.11.6 `/usr/local/bin/python3` 默认，Python 3.11.2 `/usr/bin/python3` 同时安装 |
| 复验证据 | [桌面](assets/image-builds/template-verification-desktop.png) · [390 像素](assets/image-builds/template-verification-mobile.png) | `TestPostgresLiveImageBuild` 通过两代 MCP 及 REST 跨协议复用受理记录 |

探针先按绝对路径执行版本查询，再比较来宾 PATH 的真实解析结果。默认路径仅代表该用户的当前选择。安装版本、默认激活和 `runisle/image-smoke/1` 验证范围分别记录。任务固定另一版本时走环境计划中选定的绝对路径和执行前版本核验。未测试所有语言组合，也未从标签推定浏览器、调试器或运行库能力。

| SHA-256 | Native | E2B |
| --- | --- | --- |
| 配方 | `db137be6f1d0a567b280f031954b61a4840ef143042c5e0f81b3f8692eb7a81f` | `b5738074f2d12a7c24c700aff8a1f0245498f24b2fdc730a60c356a2e3ea2727` |
| 构建标记 | `eab6baeec39f986ef7766d92e097b2a37486f1e0ad87669ecd93193c60a71d5b` | `40e4c3fcf4a8c3953517089fc51227a3952c43874db8e72b8d04fd8d17b7d7f6` |
| 验证证据 | `b85dd2a48644597ca1f1e8d5dc741f2d67e573f4293831a638c942ac59886d0d` | `b2c73565e20cf1274b2e0ec6501fc4004a64fc7cdb191f845c63691a53cdba89` |
| 固定产物 | Native build 本身的摘要 `8b6f6a3732f3fc92a911d5dd68b1dc99b8d6bb232993d12900a099c064412780` | 对完整 E2B build 引用取摘要 `9fdde3044422befe170f5f622ed54d0577222f548e44685bbde5f431de399f0f` |

本次 Native 使用生产 Jailer 路径和独立 cgroup。Chromium 验证空清单租户、三类目录制品、构建受理、日志、证据、工具默认路径、隔离、发布、实际沙箱、退役和页面窄屏宽度，3 项通过，用时 13.2 秒。沙箱清理完成后关闭测试专用进程，已核对目录、cgroup 和专用部署释放。

E2B 首轮完整构建测试耗时 33.51 秒。加强默认路径断言后，新部署槽首次生成制品，探针仅捕获两个安装版本，默认判断未通过。检查发现合并的 `/usr` 路径和 `/usr/local/bin/python3` 未涵盖。补充候选路径、Guest 端 BusyBox 查询以及 `readlink -f` 一致性校验。保留同一上游新产物，以独立空数据库对该固定回执重新验收，4.92 秒通过，此数字不含上游重新编译。退役后运行中的现有沙箱仍返回原修订、运行中状态和有效构建标记，继续启动同修订返回冲突。终止后再对账到 `KILLED`。实验环境最终沙箱和容器数量均为零，QEMU 进程、PID 文件和三个局部端口全部释放。上游不可变模板版本及未核销引用保留，未运行无条件上游删除。

## 边界和复验入口

- 在隔离 Linux 环境运行 `python3 -I -B scripts/test-image-builder.py -v`。七个离线构建器测试均通过，覆盖 Host 暂未就绪、撤销目标校验、忙碌、编译超时、日志写入中断、未知上游回执和未授权字段。进程故障由受控测试子进程和本地日志模拟。
- 用隔离 PostgreSQL 17.12、`RUNISLE_TEST_DATABASE_URL` 和 `RUNISLE_TEST_BINARY` 指向同版临时构建，运行下方命令。10 个 PostgreSQL 顶层测试及 1 个 PATH 顶层测试通过，包含 HTTP/stdio 两代 MCP、OpenAPI、环境撤权、租户隔离、幂等冲突、错误收敛、多节点认领、运行中取消与新请求重试、过期证据、未确认回收拒绝和四种 PATH 夹具。模拟故障不等同于中断真实生产提供方。
- `pnpm --dir frontend typecheck` 和 `pnpm --dir frontend build` 通过。构建仍提示入口包超过 500 KiB 和共享组件同时被静态及动态导入。
- 按[部署文档](../docs/IMAGE_BUILDS.md) 新建隔离 Native 槽或 E2B 槽。Native 以独立 API、测试管理员和外部租户凭证文件、同源预览及 `RUNISLE_UI_TEST_BUILD_RECIPE` 运行 `pnpm --dir frontend test:ui tests/image-builds.spec.ts tests/image-artifacts.spec.ts --workers=1`。E2B 令 `RUNISLE_TEST_IMAGE_BUILDERS_FILE` 指向一个未使用的部署槽，使用测试库、配套 `RUNISLE_TEST_E2B_*` 环境和私有凭证文件执行 `go test -timeout 18m -count=1 -v -run '^TestPostgresLiveImageBuild$' ./internal/httpapi`。所有入口仅可使用专用可回收测试实例。

```bash
go test -race -count=1 -v -timeout 120s -p 1 ./internal/platform ./internal/httpapi \
  -run '^TestImageDefaultsMergedUsrAndMultipleInstallations$|^TestPostgres(ImageBuild.*|OpenAPIWire|MCPSharedOperations|MCPTransports|EnvironmentDirectoryExecutionAndRevocation)$'
```

