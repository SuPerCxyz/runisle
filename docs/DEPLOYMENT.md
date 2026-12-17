> **V4 单机 0066.3** 请先读[快速上手](V4_QUICKSTART.md)、[全新安装与单机运维](V4_SINGLE_NODE.md)和[HTTPS 启用、升级与恢复](V4_WEB_LOGIN.md)。下方 V3 记录不适用于本次试用环境。不要按旧步骤配置预览域、Guest 入站端口或多机网络。


# 部署、升级与持久化运维 v3

## 控制面 Compose 部署

一期推荐[单节点单盘部署](SINGLE_DISK.md)。以下首次安装假设 Docker 数据、PostgreSQL 卷和项目对象都在根文件系统所在的同一块盘。若计划启用同机运行时，请先登记核验目录并准备已初始化的运行时。旧安装正常升级时保持原 `up` 入口且不传 `RUNISLE_DISK_*`，之后再按[升级和回退](SINGLE_DISK.md#5-旧部署升级登记和回退)选择是否登记。不要对已有目录执行首次安装。

使用 Linux、Docker Engine、Compose v2 或兼容版本、Python 3.12+ 和 `flock`。构建使用 [版本锁](../versions.lock.json) 中的 Go、Node、pnpm、Alpine 和 PostgreSQL。API 和 worker 共享对象目录，API 同时提供 Web、REST 和 Streamable HTTP MCP。PostgreSQL 使用独立容器和数据卷，只有 API 端口发布到宿主机回环地址。

~~~bash
bash scripts/check-environment.sh
export RUNISLE_DISK_ANCHOR=/
bash scripts/check-environment.sh --single-disk ../runisle-state
bash scripts/control-plane.sh up ../runisle-state 8080
bash scripts/control-plane.sh check-disk ../runisle-state
bash scripts/control-plane.sh init-admin ../runisle-state demo 'Demo' 'Administrator'
bash scripts/control-plane.sh compose ../runisle-state ps
~~~

首次检查应返回 `before-install`，再次检查要求 `bound`。单盘模式关闭自动重启，主机重启后按[开机步骤](SINGLE_DISK.md#4-停机开机和卸载保留)检查原始卷、对象、容量与集群。请将受保护的备份放到独立介质并定期验证恢复。整盘损坏可能同时丢失所有同盘数据。

首次安装创建私有状态目录、独立 PostgreSQL 应用登录和随机凭据。后续 `up` 使用原数据和凭据。管理台地址为 `http://127.0.0.1:8080`，REST 入口是 `/api/v1`，MCP 入口是 `/mcp`。首次凭证只写入状态目录下的 `secrets/admin-demo.json`，命令打印文件路径。将 token 保存在独立的受控凭据库中，使用它登录 Web，或通过 Bearer 头调用 REST 和 MCP。

API 和 worker 以非 root UID 运行。对象文件及元数据分别保存在状态目录的 `objects` 和 Compose 的 PostgreSQL 数据卷内。API/worker 的 DSN 由 `RUNISLE_DATABASE_URL_FILE` 读取，密码文件只允许拥有者读取。Docker 操作账户和主机管理员仍能访问该部署的完整数据。

默认 Compose 配置运行控制面。单盘部署仅允许已核实的本机 Embed 与私有桥接，不能在首次 `up` 时传入运行时 Origin。[同机 Embed 连接和重新启动](SINGLE_NODE_EMBED.md)须分别核对运行时、私网桥、密钥和控制面。以下为已有的独立运行时部署方式。设置 `RUNISLE_E2B_API_ORIGIN` 后，部署脚本加载 E2B 覆盖文件，给 API 和 worker 配置相同的 Runtime 和只读凭证文件。凭证源文件仅由服务 UID 读取，传入 Compose 的变量是文件路径。 [Runtime 配置](CONTROL_PLANE_USAGE.md)

### HTTPS 与日常操作

远程访问在同一宿主机的 HTTPS 反向代理上启用。将受控域名及 TLS 证书填入 [Nginx 配置示例](../deploy/runisle.nginx.conf.example)，保留平台回环监听。代理将原请求路径、Authorization 和 Origin 传给控制面。对会发送 Origin 的 MCP 客户端，启动前把精确的 HTTPS origin 写入环境变量 `RUNISLE_MCP_ALLOWED_ORIGINS`，逗号分隔。Web 使用当前域名请求 API。

~~~bash
bash scripts/control-plane.sh compose ../runisle-state logs --tail=40 api worker db
bash scripts/control-plane.sh compose ../runisle-state stop
bash scripts/control-plane.sh up ../runisle-state
~~~

卸下控制面容器和网络时，运行 `bash scripts/control-plane.sh compose ../runisle-state down`。该命令保留状态目录和 PostgreSQL 数据卷。日后用相同状态目录运行 `up` 可恢复部署。业务数据清除使用独立授权的运维操作。

管理员凭据到期前，用仍有效的管理员凭据签发新 key，验证新 key 后撤销旧 key。备份数据库只能恢复 key 哈希，应独立保有有效凭据。所有管理员凭据丢失时，当前 CLI 无法重发已有租户的初始凭据。

`/healthz` 用于检查 API 进程响应，`/readyz` 检查数据库就绪。监控系统可通过 `GET /metrics` 读取 `runisle_operations{state="..."}`，使用对应租户的管理员 Bearer 凭据及部署的受信地址。指标按状态统计该租户的持久操作。Compose 的日志轮换为每容器 3 个 10 MiB 文件，可用上面的 `logs` 命令读取。

### 离线备份与恢复演练

**恢复会使备份后已撤销的授权重新生效，也可能恢复待执行任务。** 先隔离并逐项重施撤权。关闭反代，断开额外 worker、stdio、外部凭据和运行节点，核对未决操作与原始盘归属。在独占可信主机按[单机恢复和审批步骤](ISOLATED_RESTORE.md)完成以下操作。备份完成后脚本会恢复该部署原来运行的服务，切换前需再次停写。

~~~bash
bash scripts/control-plane.sh backup ../runisle-state ../runisle-backup
bash scripts/control-plane.sh restore ../fresh ../runisle-backup 0 --isolated
bash scripts/control-plane.sh review ../fresh
~~~

维护窗口下导出同一数据库快照的 `database.dump` 和逐项校验的 `checkpoint-inventory.jsonl`，与内容包 `objects.tar` 及摘要文件 `backup.json` 一起独立保存。恢复先在新路径的私有暂存目录校验，另建数据库与凭据。预留暂存备份、解包对象及数据库的空间。旧版备份没有清单，只能在目标端重算。隔离期间不发布端口，管理经容器内回环，禁止启动 worker。使用 `reconcile` 和原来仍获授权的管理员凭据重施撤权、取消未审操作并复核最新清单，按[显式放行](ISOLATED_RESTORE.md#4-显式放行和重新启动)离线解除隔离。启动后核验授权、业务记录和检查点，方可重新接入外部服务。省略 `--isolated` 的历史恢复命令会直接启动 API 和 worker，仅适用于历史权限及旧任务已获核准的封闭环境。

若恢复失败，`restore-pending` 禁止启动服务。先检查数据库、卷、私有对象目录和磁盘空间，修正故障后选择新的状态目录重试。系统在原地重启前核对状态、数据库卷、集群标识及对象目录，缺失或替换不会自动认领。已有四行设置的 v3 部署先按[原目录升级步骤](ISOLATED_RESTORE.md#5-正常重启和旧版状态目录)留存旧备份，再由新版 `up` 只读校验并绑定原库。控制面备份不覆盖 Native 物理工作盘、外部 Provider 或 Secret 原文。参见[独立卷备份](LOCAL_VOLUMES.md)和[旧授权重施与字节实测](../reports/business-recovery.md)。

升级至 `0033` 前，停止旧版 API、worker、独立 MCP stdio 和使用同一数据库的其他写入进程。备份命令结束会恢复它此前暂停的服务，所以备份完成后需再次确认这些写入进程已停止，再启动新版迁移和全部新版服务。若迁移报告 TestRun 工作区归属冲突，先使用维护窗口的备份核对运行、操作所有者及派生计划记录。确认数据修复后重跑迁移。 [迁移和在途恢复验收](../reports/test-run-allocation.md)

隔离部署验收运行 `python3 scripts/test-deployment.py`。普通成员 Git、权限重施和测试产物的独立恢复回归使用 `python3 -B scripts/test-deployment.py --business-data`。安装了项目 UI 测试依赖和锁定版 Chromium 时可传 `--browser`，通过 Compose 入口运行管理台流程。传 `--tls` 可验证 Nginx HTTPS、REST 和 MCP Origin。测试使用临时 Compose 项目与卷。

使用 `python3 scripts/test-deployment.py --upgrade-from /path/to/older-runisle-v3` 验证已知 v3 版本之间的备份升级和回退。旧版目录须是可信源码并保留原版本锁。默认创建三套临时 Compose 部署，使用旧版生成项目备份，分别用当前和旧版源码恢复，核对迁移、API Key、旧 MCP 握手和检查点字节。

在专用 Linux 测试主机上，如果 Docker 数据、根分区和临时目录在同一块可核验磁盘上，可追加 `--check-disk-upgrade`。该选项只操作本次新建的测试项目。使用保留路径标签的五行旧状态时，检查停机登记后仍为原集群，原检查点可读。使用无标签的四行旧状态时，检查直接登记被拒且原状态未改，再以升级后的新备份在第四个临时目录隔离恢复。启动新实例前先关闭原实例，核对新旧卷和数据库标识、恢复清单和导出字节。最后停止恢复实例，重新打开原实例核对原始内容。实际升级按[单盘登记和回退](SINGLE_DISK.md#5-旧部署升级登记和回退)处理，不要将业务数据目录传给测试脚本。

跨节点复验可在源节点运行 `python3 scripts/test-cross-node.py prepare /private/new-fixture`。将新目录中的 `backup/` 与 `fixture.json` 传到目标节点的私有目录，保留 `fixture.json` 的 `0600` 权限。目标从同一版本源码运行 `python3 scripts/test-cross-node.py verify /private/copied-fixture /private/new-destination`。复验使用合成凭据和测试数据，比较传输摘要、权限、检查点字节、MCP 握手和迁移记录，结束时清理临时 Compose 栈。 [Rocky 实测](../reports/rocky-cross-node.md)

### 离线源码包与 Docker 构建输入

从独立的可信渠道核对发布的 ZIP 摘要，再检查解压目录下的 `DELIVERY_SHA256SUMS`。源码归档保留可执行权限。从 0060 起，打包器按文件内容生成 1982 至 2023 年间的偶数秒时间戳，便于重复生成和区分内容不同、长度相同的文件。文件时间不能说明提交或发布时间，也不能代替摘要。

同一 BuildKit 构建器切换版本，或者解压工具会重置文件时间时，在 **新建的私有解压目录** 执行以下检查。必须使用本机专属的默认 Docker 套接字，按正常构建要求核实用户、挂载和磁盘空间。脚本会在临时目录保存一份项目构建源码用于对照。不要在有额外工作文件、凭据或运行状态的目录执行。受信基线是完整的 ZIP，不是由被检查的目录临时生成的清单。

~~~bash
set -euo pipefail
umask 077
sha256sum --quiet -c DELIVERY_SHA256SUMS
proof=$(mktemp -d)
awk '$2 ~ /^(go\.(mod|sum)$|(frontend|internal|contracts|cmd)\/)/' DELIVERY_SHA256SUMS >"$proof/expected"
docker buildx build --progress=plain -f - --output="type=local,dest=$proof/context" . <<'BUILD'
FROM scratch
COPY go.mod go.sum ./
COPY cmd/ cmd/
COPY contracts/ contracts/
COPY internal/ internal/
COPY frontend/ frontend/
BUILD
(cd "$proof/context" && sha256sum --quiet -c "$proof/expected")
find "$proof/context" -type f -printf '%P\n' | LC_ALL=C sort > "$proof/actual"
awk '{print $2}' "$proof/expected" | LC_ALL=C sort | cmp "$proof/actual" -
find go.mod go.sum cmd contracts internal frontend -type f -printf '%p %m\n' | LC_ALL=C sort >"$proof/source-modes"
(cd "$proof/context" && find go.mod go.sum cmd contracts internal frontend -type f -printf '%p %m\n' | LC_ALL=C sort) | cmp "$proof/source-modes" -
printf 'Docker COPY verified %s files\n' "$(wc -l < "$proof/actual")"
~~~

检查通过后从 **同一解压目录** 继续执行部署命令。演练完成后按本机源码保留规则处理本次专用的 `$proof` 目录。若检查不符，或者升级时遇到旧版本不存在的标识符，停止部署，核对 ZIP 和文件清单，避免对服务、数据库或主机缓存做清理操作。

按下方命令逐项核对受信 ZIP、解压文件字节和权限，包含脚本的执行位。历史 ZIP 可能把所有文件时间都固定为 1980 年。将 `release` 设为已核验的交付目录绝对路径，使用 Info-ZIP 的 `-DD` 在另一个空目录解压，原源码和数据目录不动。该选项对所有条目使用解压时间。按上一步重新执行 Docker 输入检查，只有 SHA、数量、文件清单和权限符合原包才允许使用该副本。不同版本分开解压、校验、部署和回退，避免同时复用同一个构建器。仍不一致时保持停机，使用已验证的同版本离线镜像或独立构建环境。

~~~bash
set -euo pipefail
umask 077
cd "$release"
sha256sum -c RunIsle-v3-source.zip.sha256
fresh=$(mktemp -d)
unzip -q -DD RunIsle-v3-source.zip -d "$fresh"
python3 -B - "$fresh" <<'PYTHON'
from pathlib import Path
import hashlib, stat, sys, zipfile

base = Path(sys.argv[1])
with zipfile.ZipFile("RunIsle-v3-source.zip") as archive:
    for item in archive.infolist():
        path = base / item.filename
        expected = item.external_attr >> 16
        if (not stat.S_ISREG(expected) or not path.is_file() or path.resolve() != path
                or stat.S_IMODE(expected) != stat.S_IMODE(path.stat().st_mode)
                or hashlib.sha256(path.read_bytes()).digest() != hashlib.sha256(archive.read(item)).digest()):
            raise SystemExit(f"Archive content or permissions differ for {item.filename}")
    print(f"Verified {len(archive.infolist())} source files including executable permissions")
PYTHON
cd "$fresh/microvm-studio-v3"
sha256sum --quiet -c DELIVERY_SHA256SUMS
pwd
~~~


## 1. 默认拓扑与备选后端

一期单机中，控制面 Compose 和 E2B Runtime Embed 在同一宿主机独立部署，分别管理自己的数据库、凭据和运行时数据。原先通过独立运行节点接入的方式继续保留。NativeFirecrackerProvider 使用独立的 Host Agent/systemd 与 Guest Agent/Vsock。每个运行实例固定一个后端，对它的 VM、盘和网络独立负责。 [E2B Embed](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/embed/README.md)

Native 无网基线的配置和本机 KVM 验证见 [Native Firecracker](NATIVE_RUNTIME.md)。

| 位置 | 内容 |
| --- | --- |
| 平台控制面 | Web、API、MCP、project/environment/test/operation/lifecycle workers、PostgreSQL、存储与监控 |
| E2B Runtime 实例 | 固定版本的官方部署组件、API、orchestrator、envd、模板构建和代理；按官方依赖清单验收 |
| Native Host | Linux KVM、Host Agent、Firecracker/Jailer、独立存储/网络；不处理E2B资源 |
| Workspace 存储 | 内容对象、manifest、业务checkpoint、备份；可选已验证provider Volume/native盘 |
| 浏览器 | 本地Linux Playwright模板；独立受控Remote WebDriver/Grid endpoint提供所需远端OS/品牌 |
| 用户端 | Local Connector或stdio adapter，仅访问已授权目录 |

### 暂存和启动 E2B Embed

暂存可在开发机执行。目标目录由脚本创建，需保存在受信用户管理的父目录下。Compose 文件和 `.env` 保留上游原样，覆盖文件为各服务固定镜像摘要，并关闭会输出完整团队 API key 的 `ready` 服务日志。 [锁定版本](../versions.lock.json) · [官方 Compose 要求](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/embed/compose/README.md)

~~~bash
python3 scripts/e2b-embed.py stage ../e2b-embed
python3 scripts/e2b-embed.py check ../e2b-embed
python3 scripts/e2b-embed.py preflight ../e2b-embed
~~~

`preflight` 检查锁定版上游宿主预检、Docker 版本和默认 hugepage 池最低余量。x86_64 需 6.8+ 内核、4 KiB 页、KVM 和 cgroup v2。上游推荐 12 GiB RAM 和 20 GiB 空盘，默认预留 4 GiB hugepages。已在 `kvm2` 的 Ubuntu 24.04.5 独立来宾完成固定版部署。 [实机配置及结果](../reports/e2b-runtime.md)

在已获授权的专用 Host 或 VM 上预先限制访问。对外控制面只通过 SSH 转发或带 TLS 的受信代理访问 Embed 3000（API）和 3002（client proxy）。运维客户端按需走私有通道访问 3001（Embed dashboard）。内部端口按上游端口表限制在宿主侧，尤其是无认证的 5008。`start` 会执行上游 host-setup，涉及模块、udev、sysctl、hugepages、iptables 和运行目录。 [端口表](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/embed/docs/REFERENCE.md#ports-on-the-host-network)

~~~bash
python3 scripts/e2b-embed.py start ../e2b-embed --isolated-host
~~~

启动通过后，由该 Embed 的管理员从 `ready` 服务的 `/run/e2b/team-api-key` 读取团队凭证并转存到控制面服务 UID 独占的 `0600` 文件。例如在受控终端执行 `cd ../e2b-embed` 后，运行如下命令创建新文件。复制到控制面节点时继续使用私有通道与受控目录。

~~~bash
(umask 077; set -o noclobber; docker compose -f compose.yaml -f runisle.pins.json exec -T ready cat /run/e2b/team-api-key > /private/path/e2b-api-key)
~~~

Embed 默认 seed 使用 team ID `0b8a3ded-4489-4722-afd1-1d82e64ec2d5`。自行管理的 E2B 实例使用其实际团队 UUID。控制面配置使用团队凭证及实际模板 build UUID，切换代理地址后再验证 runtime 生命周期。 [Seed 实现](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/api/cmd/seed-local/main.go) · [接入步骤](CONTROL_PLANE_USAGE.md)

### 构建并验证 RunIsle 模板

在 Embed 主机的独立 Python 虚拟环境安装版本锁中的 `e2b==2.46.0`。通过获授权的 Embed 模板目录获取基础模板 ID 和 build ID。使用固定基础版本构建需要的 Go helper。可在开发机编译后通过私有通道提供给 Embed 主机，helper 的 CPU 架构须与该实例匹配。

~~~bash
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o /private/path/runisle-workspace ./cmd/runisle-workspace
python3 -m venv /private/path/e2b-build-venv
/private/path/e2b-build-venv/bin/python -m pip install 'e2b==2.46.0'
/private/path/e2b-build-venv/bin/python scripts/e2b-embed.py build-template \
    "$BASE_BUILD_REF" runisle-v3 /private/path/runisle-workspace /private/path/e2b-api-key
~~~

命令通过本机回环 API 提交构建，逐行将构建输出写到 stderr。stdout 返回 `build_ref`、`marker_sha256`、`workspace_helper_sha256` 和 `guest_user`。脚本用实际 Sandbox 验证标记和 helper，随后终止验证实例。将固定 build、标记摘要、helper 摘要与 Guest 用户交给控制面配置。保护路径分别是 `/opt/runisle/share/build` 和 `/opt/runisle/bin/runisle-workspace`。模板文件上传由同主机 Embed 的回环服务处理。 [固定 SDK](../versions.lock.json) · [控制面配置](CONTROL_PLANE_USAGE.md) · [上游构建收尾](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/packages/orchestrator/pkg/template/build/phases/finalize/configure.sh)

0041 控制面升级时，先保留旧模板、固定构建信息及升级前备份。重新构建本版 helper，创建独立模板，不复用或替换现有固定 build。旧版可能支持 `directory` 或检查点，普通文件读写与上传下载仍需 `read-safe`、`write-safe`；缺少相应动词的调用会返回 `UNSUPPORTED_CAPABILITY`。模板标记和摘要正确只保证版本匹配。先在验收环境设置 `RUNISLE_TEST_E2B_TRANSFER=1` 和 `RUNISLE_TEST_E2B_DIRECTORY=1` 运行下方工作副本测试，确认文件往返 SHA-256 和授权拒绝。再按该模板返回值更新新运行实例的 `RUNISLE_E2B_BUILD_REF`、`RUNISLE_E2B_BUILD_MARKER_SHA256`、`RUNISLE_E2B_WORKSPACE_HELPER_SHA256`、`RUNISLE_E2B_GUEST_USER`，同步 API 与 worker。不能给旧实例冒用新版摘要。旧计划仍关联原固定模板，应先保存工作区，再从新模板选择环境和启动新实例。详见[文件传输验收](../reports/guest-transfers.md)。

0052 升级后，E2B 终端和可核验取消需要单独构建支持 `supervise-v2` 的固定 helper。旧构建仍按既有能力工作。请参阅[E2B 终端与命令取消](E2B_TERMINAL.md)及[定向验收方法](../reports/e2b-terminal.md)。

已有专用 Postgres 和 Embed 时，可从控制面节点运行定向产品测试。数据库使用临时验收实例，团队凭证用独立文件提供。回环地址可经 SSH 转发指向对应 Embed 端口。

~~~bash
export RUNISLE_TEST_DATABASE_URL="$TEST_DATABASE_URL"
export RUNISLE_TEST_E2B_API_ORIGIN=http://127.0.0.1:3000
export RUNISLE_TEST_E2B_PROXY_ORIGIN=http://127.0.0.1:3002
export RUNISLE_TEST_E2B_TEAM_ID=0b8a3ded-4489-4722-afd1-1d82e64ec2d5
export RUNISLE_TEST_E2B_API_KEY_FILE=/private/path/e2b-api-key
export RUNISLE_TEST_E2B_GUEST_USER=runisle
export RUNISLE_TEST_E2B_BUILD_REF="$BUILD_REF"
export RUNISLE_TEST_E2B_MARKER_SHA="$BUILD_MARKER_SHA256"
export RUNISLE_TEST_E2B_HELPER_SHA="$WORKSPACE_HELPER_SHA256"
go test -count=1 -timeout 5m -run '^TestPostgresLiveE2B(Embed|WorkspaceLifecycle)$' -v ./internal/httpapi
~~~

## 2. 固定版本与供应链

versions.lock.json 包含 Go/Node/包管理器、前端lock、MCP SDK/protocol、Runtime repo commit/release、组件镜像digest、E2B SDK/API配置版本、Firecracker/Jailer/kernel/envd或Native Guest Agent、镜像recipe/基础镜像digest、Playwright package/browser binaries、WebDriver/browser版本、校验和与许可。

不独立替换 E2B 内部 Firecracker/kernel 为任意 latest；遵守其协调版本。模板属性必须指向实际产物；标签可移动但已发布 plan 的 build不可漂移。官方 Playwright Docker 带浏览器与系统依赖，npm package 仍需安装，且版本应匹配；见 [Docker 文档](https://playwright.dev/docs/docker)。

## 3. 必须实现的部署交付

- check-environment：OS/arch/内核页大小、KVM实际访问、cgroup v2、磁盘/内存、网络、端口、存储能力；按provider分开报告。
- install-control-plane：幂等目录、配置、数据库migration、初始账户、TLS/认证和持久存储。
- install-e2b-runtime：固定官方版本，按release部署指南准备依赖与模板；导入实例credential refs，确认API/代理可达。
- probe-runtime：执行 create/exec/file/checkpoint/pause/resume/terminate 与支持能力；检查admin边界和实际build；结果入provider capability表。
- install-native-host / build-native-guest / setup-native-network：完整原生后端脚本，仅作用于其自有资源。
- build-environment：受限builder、语言多版本、浏览器依赖、实际版本探测、profile verification与目录发布。
- configure-browser-provider：local Playwright和通用Remote WebDriver配置/探测；缺外部endpoint明确blocked。
- install-connector：本地目录授权、增量上传和stdio适配，不扫描全Home。
- backup / restore / upgrade / cleanup-orphans / uninstall：可审阅、幂等、保留用户项目；purge独立授权。

Compose、systemd、env示例、反向代理、健康检查、日志轮换、监控、迁移、故障演练脚本和操作手册均交付。云资源采用Terraform时固定provider版本/state隔离和backend，不把凭证写进tfvars仓库；本地KVM路径不强制采购云资源。

## 4. 私有化接口边界

平台网关只开放已授权 Web/API/MCP。E2B admin 凭证保存在服务端，内部 orchestrator 控制端口仅供 Embed 使用。API 和代理地址按固定版 Reference 配置。 [固定版 Embed Reference](https://github.com/e2b-dev/runtime/blob/08b89af151af03fd58f215de5f776412a35684e8/embed/docs/REFERENCE.md)

持久Volume数据面需要独立确认。出现/volumes路由不等于内容服务belt已部署；probe创建、挂载、独立读取和重建Sandbox后的持久性，并核实锁/挂载/权限限制。未验证不启用persistent_volumes，仍可运行已实现的业务checkpoint materialization基线。

## 5. 数据目录和备份

**开启独立 Native Host 之前须安排单独的盘备份。** 控制面归档只有数据库和对象目录，不能独自恢复 Host 端工作盘、卷、删除墓碑和 Host 身份。升级至 0045 前排空旧 worker，按同一冻结窗口保存控制面与 Host 状态，再用同版服务迁移。参阅[卷的离线复制和同机恢复](LOCAL_VOLUMES.md)、[镜像构建器独立部署](IMAGE_BUILDS.md)及[保留策略和旧备份恢复](PROJECT_RETENTION.md)。

配置state/artifact/workspace/snapshot/runtime roots；源码和档案不留在容器临时写层。备份数据库与全部已发布manifest对象、profile/target/testplan revisions、镜像构建引用、suite/assets、checkpoint、审计与受保留测试产物。密钥管理按独立备份恢复策略。

元数据备份不等于代码备份；VM snapshot不等于业务checkpoint。host_local不标replicated；业务durable要有对象/副本验证。缓存可丢且可重建，恢复测试不能依赖缓存碰巧尚在。计量客户端上传与后端materialize分别展示。

## 6. 首次真实验收的三条路径

1. Git路径：导入Go工作副本（含staged/unstaged/untracked/delete）→选环境→Web/MCP执行→checkpoint→删Sandbox→新会话恢复→比对字节/index/无重复全量上传。
2. 多环境路径：同项目backend调试、frontend构建和E2E绑定不同profile→换会话按任务选对环境→临时override不污染默认→依赖锁变化触发复核。
3. 非Git E2E路径：建target_only项目→保存suite/测试资产→配置staging与三引擎矩阵→preview→运行→保存截图/trace/结果→销毁计算→新会话按项目恢复并重跑失败组合。真实Safari仅在已配置macOS/WebDriver环境验收，否则准确列blocked。

再运行并行隔离、组件DAG、TTL/worker重启、provider离线、权限拒绝、矩阵超限、产物过期和restore drill。每条留命令、版本、日志、截图、结果，不以本资料包schema校验替代。

## 7. 故障与硬期限

硬期限前主动checkpoint；到期不能无限运行。Native保存失败可保留自有盘为recovery asset；E2B kill后不承诺内部盘可恢复，基于最后确认checkpoint或provider已保留artifact报告RPO。最新dirty未保存时明确风险窗口，不显示全部保存。

Host/Runtime失联显示UNKNOWN并对账；同Workspace第二写者需要排他/fencing。多节点与跨Host恢复需完整数据传输校验，不承诺本地盘零RPO。重试/恢复固定plan，目标和凭证再验证。

## 8. 无KVM、缺浏览器节点时

继续完成全部源码、前后端、数据库、API/MCP、Provider实现、部署脚本、schema与状态机测试。Mock仅显式开发模式；KVM、真实E2B Runtime、Guest、Safari/Windows远端实测标environment-blocked。缺凭证/硬件不允许写虚假运行成功，但也不成为只交计划不实现的理由。

## 9. 升级 v2

迁移新增身份/多环境/历史/测试矩阵表；既有template_id保留历史，明确配置才迁为profile，不推断所有last_used都是默认。旧source/workspace/TTL不级联删除。旧MCP请求路径保留，template_id与新environment_request互斥；部署SDK/API按兼容矩阵验证。备份可恢复后再升级，说明回滚的数据库与artifact范围。

### 对象目录的上级权限

0041 之后的版本允许服务账号仅穿越对象根目录的父级，无需列目录。之前的 0041 包会尝试读取父级，搜索权限足够但没有读取权限时可能在启动时报 permission denied。升级到修正版本即可保留受限的上级权限。对象根本身仍必须属于运行服务账号并设为 0700，所有路径分量都禁止软链。API 和 worker 需在同一身份和相同私有目录下运行。检查通过后再执行工作副本恢复。见[非 root 实测](../reports/workspace-attachments.md)。

## 0049 的工作区检查点周期

Compose 会把 `RUNISLE_CHECKPOINT_INTERVAL_SECONDS` 传给 API 与 worker。默认 300 秒，允许 30 至 86400 的十进制整数。按[自动保存说明](LIFECYCLE.md#工作区自动保存与恢复窗口)选择值，运行管理脚本前将变量放入环境，并在重建容器时沿用同一值。管理脚本以 `--env-file /dev/null` 运行，不能依赖当前目录的 `.env`。独立运行二进制时同样配置 API 与所有 worker。API 和实际负责调度的 worker 配置不一致会使页面显示的周期不准确。将取值、工作区业务量和对象盘 I/O 一并纳入容量评估。

## 自动选择与固定环境

控制台进入“沙箱 → 新建沙箱”，选择项目和已验证的模板修订，或在同一选择器中选择“自动匹配已验证环境”。填写固定环境计划 ID 会暂时禁用模板选择。提交后查看实际沙箱、运行节点、环境计划和运行预算。未就绪或返回拒绝时，按提示核对镜像探针、项目修订、工作区租约和节点容量。处于排空或维护中的节点拒绝新分配，失联节点保留原实例、盘及写租约。恢复管理连接后先探测原节点，再核对持有者和回收状态。

REST 的 `POST /api/v1/sandboxes` 要求 `Idempotency-Key`。MCP 工具 `sandbox_create` 在请求体中使用 `idempotency_key`。请求包含可写项目的 `project_id`，下列三项只能指定一项。

| 字段 | 用法与约束 |
|---|---|
| `template_id` | 指定模板修订。节点必须与模板和构建一致。 |
| `plan_id` | 使用已有不可变环境计划，要求源修订、工作区代次、运行时归属和探测证据仍有效。 |
| `environment_request` | `mode` 仅接受 `auto`、`profile` 或 `locked_plan`。需要指定的任务及来源范围放在独立的 `environment_context` 字段。 |

按需启动可以使用 `mode=auto`。合同没有名为 `demand` 的模式。显式 `profile` 需要 `profile_id`，可以附 `profile_revision_id`。省略修订时读取当前获准版本后立即固定。显式 `locked_plan` 需要请求内的 `plan_id`，按来源与工作区约束重新验证并保留原计划来源。已绑定测试目标的计划请通过对应的测试运行入口执行。资源要求不匹配时不得借自动匹配降级。以目标节点的可用规格为准，下方示例在已有模板通过 `image-probe` 的环境中使用。

```json
{
  "project_id": "project-example",
  "environment_context": {
    "scope": { "kind": "project" },
    "task_kind": "develop",
    "role": "workspace"
  },
  "environment_request": { "mode": "auto" },
  "vcpu": 1,
  "memory_mb": 192,
  "lifecycle_policy": { "max_runtime_seconds": 120 }
}
```

请求发出后若失去响应，请用原输入和幂等键恢复操作回执，不要改用新键重复创建。已接受的计划不会被切换到另一节点，失效的旧证据须重新解析。分配前须核实授权、构建、Host 所有者和容量。多个不同构建不能消除歧义时，请手选或固定计划。详见[Native 节点管理](NATIVE_RUNTIME.md)和[双节点实测](../reports/native-two-hosts.md)。

### 选择项目副本与存储位置

- 临时工作使用沙箱自身的工作盘。需保留文件时，在创建前保存项目修订，并在创建时填写工作副本 ID，或在平台上从确认的检查点恢复到独立工作副本。查看工作区的存储状态，调用复核操作确认内容完整。当前 `host_local` 指中央控制面所在机器的私有项目对象目录。运行节点通过控制面读取已授权内容。
- 使用 Native 独占本地卷时，从“持久卷”选择有资格的存储节点。先保存原盘并受控停止独立沙箱，确认与卷在同一 Host，挂载路径选择 `.`。挂载动作会启动 Guest 并计入运行预算。具体步骤和独立备份见[本地卷](LOCAL_VOLUMES.md)。单独复制控制面数据库不能恢复工作盘和 Host 的认领记录。
- 不在多个节点同时挂载同一可写本地卷。节点失联时原写入者可能仍在运行，单靠租约到期不能证明释放。紧急恢复应使用独立的已验证副本。实测仅覆盖单控制面加多个运行节点，不涉及共享外置对象存储、多控制面写入或物理隔离。
