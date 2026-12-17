# 同镜像双 Go 版本实机验收

2026-12-12 在 `kvm2` 的 x86_64 KVM 上运行 `TestNativeToolchainsKVM`。采用 Firecracker v1.16.2、Linux 6.1.155 Guest 内核、PostgreSQL 17.12 和一次性隔离容器。Go 1.24.0 和 1.25.0 的 Linux amd64 归档均按官方 SHA-256 核验。两台 Guest 使用根镜像 `sha256:150c43c41d1027cfcde9882b7450b92db228b27a698ab705702a4c2531605d78`，分别使用独立工作盘。 [Go 发行包](https://go.dev/dl/)

| 版本 | 固定可执行路径 | PTY PATH | 实测 GOROOT |
| --- | --- | --- | --- |
| Go 1.24.0 | `/usr/local/go/bin/go` | `/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin` | `/usr/local/go` |
| Go 1.25.0 | `/usr/bin/go` | `/usr/bin:/usr/local/bin:/bin` | `/opt/go-1.25.0` |

- 探测前，Session 返回 `needs_revalidation`。真实 Guest 探测报告两个安装，MCP 为两个 AgentTask 固定各自的 profile、可执行路径和相同的根镜像摘要。
- MCP PTY 用 `command -v go`、`go version` 和 `go env GOROOT` 核对版本。直接指定另一安装路径返回 `GUEST_TOOL_MISMATCH`。尚无探测数据的 Go 1.26.0 返回 `incompatible`。
- 两个离线 `go test` 子进程均以 UID 1000 执行并成功退出，执行重叠 **19.02 秒**。测试读取实际 GOROOT、PATH、`GOTOOLCHAIN=local` 及编译后的版本，并写入各自的 `version-proof.json`。
- 两个 checkpoint 均在 generation 1 固化测试证据，并与 Guest 文件的 SHA-256 一致。外租户读取返回 404。关停后两个写租约释放，测试 VMM、容器、数据库、网络与临时目录均已回收。
- 首轮编译超过 Guest 的 64 MiB 临时盘。通过轮将 Go 缓存与临时文件置于各自的 256 MiB 工作盘。最终在 `kvm2` 直接运行交付脚本，使用只读制品挂载和 100 PID 限额，用例通过，耗时 100.28 秒。

```bash
RUNISLE_NATIVE_SMOKE_TOOLCHAINS=1 bash scripts/test-native-kvm.sh
```

工作区源为普通目录，测试确认其中没有 Git 元数据。Git 来源的独立实机证据见 [Git 工作区验收](guest-workspace-checkpoint.md)，后续 [PE-028 复验](native-agent-git.md)已在两台并行运行的真实 Guest 上携带同一 Git 项目。
