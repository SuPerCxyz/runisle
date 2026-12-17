# 生产 Jailer 暂停、休眠与独立 Worker 验收

适用 3.6 和 Native 单机路径。仅在获准的专属测试宿主执行。与 [双任务 Git 验收](native-agent-git.md) 共用离线资产、摘要校验与单盘预检，全程不接用户工作区和远端仓库。测试使用真实的 Host Agent、Firecracker、Jailer 和 Guest Agent。实例数据仅在本次临时目录有效。

## 复验方法

按双任务验收的前置条件设置 `RUNISLE_NATIVE_SMOKE_CACHE`、`RUNISLE_NATIVE_SMOKE_BUSYBOX`、`RUNISLE_NATIVE_SMOKE_GO_CACHE`、`RUNISLE_NATIVE_SMOKE_GIT_ROOT`。另备至少 2 GiB 本地空间存放独立快照及副本。构建机执行以下命令，并保存两份校验值。

```bash
umask 077
assets="$(mktemp -d)/assets"
GOPROXY=off bash scripts/test-native-agent-git.sh --prepare-power "$assets"
sha256sum "$assets/SHA256SUMS" scripts/test-native-agent-git.sh
```

经可信通道把新建的 `assets` 目录送到测试节点，每轮使用不同的 root 私有目录。以下命令以 root 执行，`manifest_sha` 和 `script_sha` 为构建机已验证的两个摘要。验收客户端由脚本独立降权，开启 `ResidentPause` 和 `FullSnapshot` 的配置文件仅限测试宿主本轮 Host 实例。

```bash
cd -- "$assets"
printf '%s  test-native-agent-git.sh\n' "$script_sha" | sha256sum -c
RUNISLE_AGENT_HOST_CONFIRM=isolated-kvm \
RUNISLE_AGENT_MANIFEST_SHA256="$manifest_sha" \
bash test-native-agent-git.sh --isolated-power "$assets"
```

## 进程与数据边界

- 测试程序通过生产命令 `runisle init-admin` 初始化独占的临时 PostgreSQL。凭据仅在私有 0600 文件、专属进程环境或测试进程内存使用，测试程序截获初次返回并禁止输出。
- API 与 Worker 共用 `RUNISLE_DATABASE_URL_FILE`、`RUNISLE_OBJECT_DIR`、`RUNISLE_NATIVE_SOCKET`、`RUNISLE_NATIVE_TENANT`、`RUNISLE_NATIVE_INSTANCE`、`RUNISLE_NATIVE_TEMPLATE_REVISION` 和 `RUNISLE_NATIVE_GUEST_AGENT_SHA256`。后者从已校验的来宾代理文件读取。运行用户需可写所指定的私有对象目录，并满足 Host Agent 对控制套接字的 UID/GID 限制。
- 以 `RUNISLE_EXTERNAL_WORKER=1` 运行 `runisle serve`。本测试为 `RUNISLE_LISTEN` 设置 `127.0.0.1:0` 并核对真实监听者。先观察请求处于待处理状态，再以同一服务用户启动独立进程 `runisle worker`，校验实例进入运行态、默认禁网、受信镜像和文件写入。重启 API 再查操作回执和相同的来宾文件摘要。经 REST 暂停、恢复、休眠、唤醒并确认新实例身份，删除后核对容量回收。
- 独立的 NativeClient 实验核对实际 VMM 进程、RSS 与 cgroup 内存。仅对已隔离的快照副本分别改动 Release 和 Format，比较原始快照前后摘要，检查不兼容的副本在创建实例前被拒绝。分别验证独立磁盘冷启动和带内存的恢复。重复同一次请求只能获得原回执，内存快照不能再次恢复到另一实例。
- 本流程没有生产 Compose 注册、外部存储或跨节点恢复。输入素材由操作者保管。运行时仅清理本次受控启动的资源，若退出码异常须先核对本轮 cgroup、进程和卷归属。

## 2026-12-14 实测

北京时间 00:43:00 到 00:44:46，`TestNativePowerKVM` 用时 61.02 秒，整轮退出码 0。API 独立启动后，连续四次读取同一创建操作均为待处理。启动独立 Worker 后操作成功。API 重启未丢失来宾文件或原操作回执。REST 暂停、恢复、休眠与唤醒成功，唤醒后实例身份改变，文件摘要一致，最终删除后已用与预留槽位均为零。

另用实际 NativeClient 从宿主核对下列值。宿主通过专属 cgroup 中唯一名为 `firecracker` 的进程、Jailer 根和内存计数采样。双任务验收另行验证磁盘描述符、命名空间及 UID/GID。

| 阶段 | VMM 身份 | 进程 RSS 字节 | cgroup 内存当前字节 |
| --- | --- | ---: | ---: |
| 运行 | 原进程 | 72228864 | 73854976 |
| 暂停 | 原进程 | 72294400 | 73846784 |
| 恢复 | 原进程 | 72298496 | 73854976 |
| 休眠 | 原进程、Jailer 和专属 cgroup 已释放 | 无 | 无 |
| 快照唤醒 | 新进程 | 27684864 | 11104256 |

- Firecracker `v1.16.2`，快照格式 `11.0.0`。内存文件 268435456 字节，工作盘 134217728 字节，状态文件 13002 字节。RSS 与 cgroup 数据仅表示采样时刻的实测值。
- 两种不兼容副本均返回 `SNAPSHOT_INCOMPATIBLE`，未分配新的实例。冷启动子实例只继承磁盘，修改不会影响父快照。完整恢复取回内存标记和原盘内容，旧执行回执无法在新实例复接。同一恢复请求可安全重放，换一个新实例再次消费该内存快照返回 `SNAPSHOT_ALREADY_RESTORED`。
- 本机设备号 2049。独立 CPython 3.11.15 只运行本项前后两次单盘预检，均验证正式 Host 根与资产，均拦截错误内核配置副本。专属容器与卷、来宾、运行目录、cgroup 及传输目录回收成功，运行中的容器数恢复至最初的 3 个。
