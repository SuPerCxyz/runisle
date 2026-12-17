# Native Guest 浏览器镜像探测

在本机 x86_64 Linux 7.0.0-42 上验证。Firecracker v1.16.2 与 Linux Guest 6.1.155 使用版本锁和 SHA-256。镜像来源为 `mcr.microsoft.com/playwright:v1.62.0-noble@sha256:baed2032d533817f3dbe6425de795788430ba345e819a1201337009ba17c9d07`，核对 Linux amd64 config 摘要 `50cbb76d250a50002045a95f484c5f40573cde831adbe40c784052c037e36118`。从 npm 官方 registry 取得 Playwright 和 Playwright Core 1.62.0，经锁定 SHA-512 校验后解包。Node 为镜像自带的 24.18.0。 [Playwright 浏览器制品清单](https://github.com/microsoft/playwright/blob/v1.62.0/packages/playwright-core/browsers.json)

~~~bash
bash scripts/test-native-playwright.sh
~~~

测试需要非 root 的 x86_64 Linux Docker Host、可映射的 KVM、Go、curl、Python、GNU tar 与 e2fsprogs，约 10 GiB 临时空盘。可用 `RUNISLE_NATIVE_SMOKE_CACHE` 指定 `firecracker.tgz`、`vmlinux` 与 `kernel.config` 的本地缓存，摘要仍校验。临时根盘由固定 OCI 制品和 Agent 源码生成，执行后清理。通过 Guest stdout 和执行后读取的 PNG 计算摘要。

| 引擎 | 二进制 revision | 实际版本 | PNG SHA-256 |
| --- | --- | --- | --- |
| Chromium Headless Shell | 1234 | 151.0.7922.34 | `597f2c049f2e00039ef2da6c5bcaf98afa3b92e180a29d1043efa3b46b2d9fa7` |
| Playwright Firefox | 1538 | 153.0 | `d6701608a38e5496ec41ce40c6edb92f6dee310945e53287887a764a48772199` |
| WebKit on Linux | 2336 | 26.5 | `ba99b7fcc96ac13518f6f888e25209d9d216ee7042dbfc73e6954e8bc4a8ea16` |

复现脚本最终退出 `0`，真实 Guest 主测试用时 24.17 秒。三种浏览器均通过 Host Agent Unix socket 和 Guest Vsock 执行，运行账户 UID 1000。每个引擎启动一个非持久浏览器实例，加载相同的内嵌 HTML，对按钮点击前后的 DOM 进行断言。Chromium 以显式 sandbox 模式启动。Guest 无网卡，外层测试容器使用 `--network=none`、`--read-only` 与 `cap-drop=ALL`，只映射 KVM 和本次私有制品/状态目录。测试拒绝错误的 Guest Agent 摘要，退出时验证 VMM PID、工作盘和 socket 已回收，容器 `a84ed15651c4b2252c3c200b44464cbdc9223fdbf2597c54d0ad1717a82aaa0b` 自动移除。

默认 Agent 的进程作用域限额为 128 MiB/64 PID。首次对照运行记录到 memory cgroup OOM，Firefox 超时。镜像导出也曾因 tar 递归匹配排除了 WebKit 内部 `sys/lib`，改为从归档根排除系统目录后保留了镜像自带的 libbacktrace 与 libjxl。通过的试验 Agent 使用 `runisle_browser_fixture` build tag，配置 1 GiB Guest、每执行 768 MiB/256 PID、128 MiB Guest `/dev/shm`。本机嵌套 KVM 的两次 Host Agent 检验期间出现 `KVM_EXIT_FAIL_ENTRY`，均清理后复验，最终三引擎均通过。试验 Agent SHA-256 为 `ebd899ef63d05c406d9ca98aac7430743265ace778051ae29cd21dd8fab00ee4`，最终记录使用的根盘 SHA-256 为 `b52664c30b3da8dda0c0a0e30f4fd3feabd3cfea45ac5c15e134dccd64af693c`。ext4 每次生成，摘要随文件系统实例记录。

## 产品 TestRun

独立镜像探测使用默认脚本模式。带 PostgreSQL 和 REST/MCP 的真实 TestRun 路径使用 `bash scripts/test-native-playwright.sh product`。支持边界、使用流程与 kvm2 实测记录见 [Native Playwright 产品 TestRun](native-test-run.md)。
