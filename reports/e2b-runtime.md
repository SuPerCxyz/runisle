# E2B Embed 部署验证

2026-12-10 本机使用 Docker Engine 29.6.1、Compose 5.3.1 验证独立 Embed 部署入口。上游固定提交 `08b89af151af03fd58f215de5f776412a35684e8`，Embed `v0.32.0`、envd `v0.10.0`。

| 验证 | 结果 |
| --- | --- |
| 供应链 | 下载并核对上游 Compose、`.env`、预检脚本的 SHA-256。逐项检查 13 个公开镜像的 OCI digest 和 linux/amd64 manifest。 |
| 本机阶段 | `stage`、`check`、`preflight` 退出码均为 0。合并后 Compose 解析通过。预检观测到内核 7.0.0、4 KiB 页、glibc 2.43 和 107 GiB 可用根盘。 |
| 配置边界 | 修改暂存 `.env` 后校验拒绝继续，未声明 `--isolated-host` 的启动请求退出。控制面基础和 E2B 两种 Compose 配置均通过解析，API、worker 使用相同凭证挂载。 |
| 凭证 | `TestE2BRejectsUnsafeCredentialFiles` 通过。控制面从文件描述符检查权限和所有者，拒绝软链接、FIFO、共享权限、超长及缺失文件。回环 HTTP 夹具验证团队指标探测使用秒级时间戳，拒绝重定向和不安全文件。 |
| 首轮实机 | 宿主 `kvm2` 的 5.14 内核低于固定版 AMD64 的 6.8 要求。2026-12-11 使用独立来宾满足该要求，结果见下方。 |

## 2026-12-11 嵌套 KVM 实机

在 `kvm2` 上运行独立 Ubuntu 24.04.5 来宾。QEMU 10.1 使用 3 vCPU、8 GiB RAM 和 45 GiB qcow2 覆盖盘。宿主 SSH 转发绑定回环地址。Canonical 签名及云镜像 SHA-256 `04e8f2461a16a44e78a370284471f29616cdd9baf1893df25807b71f985b6c94` 校验通过。来宾 Linux `6.8.0-147-generic`，4 KiB 页，glibc 2.39，Docker 29.10.2，Compose 5.8.1。来宾内实际调用 KVM API 12，成功创建并关闭 VM 句柄。 [Ubuntu 镜像校验](https://ubuntu.com/docs/public-images/public-images-how-to/verify-image-checksum/) · [固定 Compose 上游文档](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/embed/compose/README.md)

| 验证 | 结果 |
| --- | --- |
| 部署 | `stage`、`preflight`、`start --isolated-host` 均退出 0。官方 Compose 的基础模板构建耗时 197 秒，API、代理、数据服务和就绪容器健康。 |
| 官方冒烟 | Compose `--profile test run --rm smoke` 退出 0。真实 Firecracker Sandbox 执行命令，代理连通 Guest 8080，测试结束后终止实例。 |
| 团队身份 | `scripts/e2b-embed.py probe` 使用正确团队凭证返回 200，无效凭证返回 401，将有效 key 用于另一个团队返回 403。 |
| 固定构建 | Python SDK 2.46.0 构建同一模板的两版制品。目录显示 B 为当前版后，按 A、B 两个 build UUID 分别启动并读回各自标记。非 root 命令、文件写入和读回、内存 Pause、Connect 恢复后读回及终止通过。 |
| 产品 REST/MCP | `TestPostgresLiveE2BEmbed` 通过。真实 PostgreSQL 与 Embed 下由 MCP 建项目、REST 创建 Sandbox、校验 envd 0.10.0 和固定 marker，通过 MCP 执行 Guest argv 写入及读回文件。非本租户查询返回 404。终止回执持久化，独立查询确认对应运行资源已不可见。 |
| 保护构建 | `scripts/e2b-embed.py build-template` 真实构建 `3mf0hsl2pjyfk3qzarhs:a31d2d87-c198-4686-b5db-a637b5c0c109`，以 Guest 用户核验 `/opt/runisle` 目录不可写、标记和 helper 内容的版本摘要，随后终止验证 Sandbox。 |

固定版本的构建收尾会对 `/usr/local` 递归设置权限。A/B 测试使用早期标记位置，供固定 ID 行为验收。新模板的标记使用 `/opt/runisle/share/build`，Workspace helper 使用 `/opt/runisle/bin/runisle-workspace`。构建脚本要求本机 Embed API，因为固定版文件构建上传的 URL 指向该实例的内部回环端口。在开发机只转发 API 和代理端口时，首次构建在该文件上传步骤失败。移到 Embed 来宾后完成验证。 [上游模板配置脚本](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/orchestrator/pkg/template/build/phases/finalize/configure.sh)

## Workspace、暂停与恢复产品链路

主目录迁移至 `0018` 后，以受保护 build 运行 `bash scripts/test-control-plane.sh`，退出码 0。`TestPostgresLiveE2BWorkspaceLifecycle` 在 5.42 秒内通过真实 PostgreSQL 和同一专用 Embed 验证 checkpoint 物化、MCP 读取范围及整文件摘要、REST CAS 文件写入和旧摘要拒绝。测试通过 MCP 缩短上游运行期限、设置 3,600 秒暂停保留，经 MCP 暂停后确认状态 `HIBERNATED`、原硬期限不变、Provider 保留到期独立且运行截止时间清空。REST 恢复后 incarnation 变化，Guest tmpfs 和 Workspace 文件均可读。导出 2,048 字节的实际归档，SHA-256 为 `220e56925a76b42524dad0ad5ccf31de9e035aabf6a2c4859dff647d1dc8b109`。最后结束 Sandbox 并读取原工作区。`TestPostgresLiveE2BEmbed` 在同一轮用保护路径再次通过，耗时 2.34 秒。

`TestE2BLifecycleReclaimObservesWithoutDispatchingAgain` 在同一轮注入暂停及恢复回执丢失，验证 PostgreSQL 操作租约更替、旧 worker 拒绝与观察收敛。每次切换只有一次 Provider 写动作。该故障注入使用本机夹具。生产 PTY、预览令牌、持续监控、文件式快照、fork、E2B Volume 与从导出自动发布新业务 checkpoint 仍在 OpenSpec 跟踪。 [复验步骤](../docs/DEPLOYMENT.md)

本轮结束时，Provider 列表确认运行和暂停 Sandbox 均为 0。`docker compose down` 后确认 Embed 容器数为 0。测试来宾正常关机，QEMU 退出 0，宿主回环 SSH 转发关闭。独立 qcow2 测试资产保留供复验。

## 固定资源与终止对账

相同的固定 build 在专用 Embed 上使用显式 `cpuCount=1,memoryMB=512` 时返回 HTTP 400，Provider 报告该 build 固定使用 2 vCPU。控制面现在使用由默认启动且验证通过的 Guest 探测记录选择 E2B 资源，计划启动沿用固定 build 默认，并比对实际 vCPU、内存与已持久化的计划。请求与证据不兼容时在解析阶段返回，未创建 Sandbox。

真实 PostgreSQL、REST 与 Provider 协议夹具验证了固定规格选择、仍可见、503、错误所有权、团队授权失败及已确认消失。终止回执后的已认证 404 收敛到 `KILLED` 或 `DELETED`，同事务释放本 Sandbox 的工作区租约并保留 checkpoint。真实 Embed 上 `TestPostgresLiveE2BEmbed` 和 `TestPostgresLiveE2BWorkspaceLifecycle` 分别用时 3.08 秒和 8.38 秒，均通过。Provider 列表无剩余实例，Embed 容器已清理，来宾已正常关机。 [固定版删除与所有权实现](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/internal/handlers/sandbox_kill.go)

## 管理台生命周期实测

2026-12-11，使用同一专用 Embed 和受保护固定 build，运行 `RUNISLE_UI_TEST_E2B=1 bash scripts/test-console.sh --grep 'control an E2B Guest'`。真实 Chromium 从管理台创建沙箱，使用 Guest argv 复制固定标记，读取文件并核对摘要，随后经界面休眠、恢复和终止。耗时 6.4 秒，退出 `0`。终止通过 REST 查到 Provider 收件时间。

前两轮发现 Guest 执行后或恢复后立即提交下一个动作会使用旧 Sandbox 版本。控制台现在会在提交执行和生命周期操作确认后刷新版本与相关就绪信息，复验未遇 `STALE_VERSION`。一个较早失败用例遗留的暂停 Sandbox 按本次测试的资源 ID 和创建标记对账，公共 API 确认删除返回 204。最终 Embed Sandbox 和 Compose 容器数量均为 0，来宾已正常关机。

主目录再用真实 Embed 验证会话直达 Guest 和检查点保存。控制台先读取 204 终止回执，再通过核验动作确认 `KILLED` 和资源回收。真实 Chromium 联合复验两项通过，耗时 17.6 秒。 [会话与测试命令](sessions.md) · [检查点和模板构建](guest-workspace-checkpoint.md)
