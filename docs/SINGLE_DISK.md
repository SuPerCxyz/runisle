# 一期部署 · 单节点单盘

把 RunIsle 的控制面和持久数据放在同一台 Linux 主机上的一块本地盘。最简单的布局是一个可写 ext4 或 XFS 文件系统。控制面使用 Docker 本地卷保存 PostgreSQL，用私有目录保存对象、部署信息和运行凭据。API 和 worker 读取同一份对象。运行时有独立的存储与身份，需要在首次登记时选择检查范围。

**一块盘损坏时，数据库、代码和同盘备份都可能一起丢失。** 把已核验的备份和恢复所需凭据分开保存在独立介质上。磁盘检查不修改挂载，不格式化，不改 Docker 或 containerd 配置，也不移动数据。盘不合适时，先停止安装并重新规划主机布局。

## 1. 安装并核对

进入解压后的 `microvm-studio-v3`。需要 Linux、Docker Engine、支持合并文件的 Docker Compose、Python 3.12+、`findmnt`、`flock`、`sha256sum`，以及可读取本机挂载表和块设备信息的部署账号。账号需能操作本机 Docker，等同于可以读取部署的全部数据。下例假定 Docker 数据、状态和对象都落在根文件系统所在的同一盘，`../runisle-state` 尚不存在。若使用独立已挂载的数据盘，将 `/` 改为该挂载点，并选择同盘的状态路径。

~~~bash
set -euo pipefail
umask 077
export RUNISLE_DISK_ANCHOR=/
state="$(realpath -m ../runisle-state)"
bash scripts/check-environment.sh
bash scripts/check-environment.sh --single-disk "$state"
bash scripts/control-plane.sh up "$state" 8080
bash scripts/control-plane.sh check-disk "$state"
bash scripts/control-plane.sh init-admin "$state" demo 'Demo' 'Administrator'
bash scripts/control-plane.sh compose "$state" ps
~~~

第一次检查返回 `scope=before-install`，只验证父目录和当时可见的宿主存储。启动时先查看实际数据库卷和容器挂载，再启动 PostgreSQL，核对容器内 PGDATA 的设备和集群身份。数据库、对象、API 和 worker 校验通过后才可以使用。第二次检查要求 `status=verified`、`scope=bound`。记录 `parent_disk`、`filesystems` 中每个挂载点的 UUID、剩余字节和 inode，以及 `locations`。这些记录包含本地路径，应保存在私有位置。确认 `http://127.0.0.1:8080/readyz` 就绪后，在同机访问 `http://127.0.0.1:8080`，读取初始化命令所指的私有文件完成登录。不要把该文件、令牌或数据库凭据粘贴到日志中。

本例启动控制面。未配置并核实 Provider 时不能创建真实 Guest。安装时若需要把同机运行时也纳入磁盘检查，请先完成第 3 节的准备，再从上述第一步执行。运行时凭据在首次成功登记后另行启用。

## 2. 预检项目和容量

| 范围 | 如何确认 | 失败时怎么办 |
| --- | --- | --- |
| 主机和磁盘 | 核对本机 Docker 套接字、进程、系统和内核，逐路径核对进程挂载表、文件系统 UUID、目录位置和 sysfs 块设备拓扑 | 使用本机默认 Docker 套接字，恢复原挂载，停止使用远端 context、转发端口和代理 |
| 分区和逻辑卷 | 同一父盘的多个可核实分区分别检查容量。只接受能沿单一依赖链回溯到一块本地盘的 LVM | 多底盘、未知设备、网络盘、loop、只读或无法识别的文件系统不登记 |
| 私有状态 | `settings`、`single-disk.json`、`local-storage.json`、`objects/`、`secrets/`，核对原路径、目录身份、属主、权限和策略摘要 | 检查是否缺盘或目录被替换。禁止手改标识、复制同名空目录或重新生成凭据 |
| PostgreSQL | 独立的 `<项目>_database` 卷。核对本地驱动、无额外参数、项目及路径标签、创建时间、实际挂载、认证和 `system_identifier` | 找回原卷和原状态，无法证明二者都正确时从备份另建恢复栈 |
| 容器镜像与日志 | 核对 Docker 的数据根、容器及镜像目录所在挂载，检查 PostgreSQL 卷和 API/worker 对象挂载。使用独立 containerd 镜像存储时要求能验证本机实例及其数据根 | 仅接受脚本能核实的 overlay2 或 overlayfs。拒绝不明的快照后端或配置。宿主自己的日志、外部日志收集和独立反代另行管理 |
| 可选运行时 | 输出的 `native_checked`、`embed_checked` 分别说明是否纳入。检查覆盖配置的存储和制品 | 运行时未登记时相应值为 `false`，不得据此宣称该运行时也已同盘验收 |

普通 Docker 组用户可能无法遍历守护进程的私有子目录。此时依据守护进程挂载表、卷元数据、容器挂载与实际数据库设备判定。以 root 操作时额外检查可见的数据子目录和卷的路径及设备。检查不递归扫描镜像层和每个日志文件，不能保证管理员绕过脚本作出的更改。安装和复核使用同一管理账号。来宾内看到的单块虚拟磁盘仅证明该系统内的磁盘布局。

每个参与的文件系统至少保留 2048 MiB 可用空间和 16384 个可用 inode。通过正整数 `RUNISLE_DISK_MIN_FREE_MIB`、`RUNISLE_DISK_MIN_INODES` 提高门槛。首次登记的下限会保存，后续环境变量只能临时提高下限。规划时另计数据库增长、镜像层、日志、工作盘、并发 Guest、检查点、测试产物、构建缓存、升级与恢复暂存空间。Embed 的独立预检和 Native 容量限制仍须通过。检查不预占未来业务写入，需监控每个分区的水位。

## 3. 纳入同机运行时

以下配置在首次安装或旧版登记前设置。只指定计划使用的运行时，保留全部相应原始目录。运行时和控制面互不认领对方的数据库及磁盘。

- **Native** 按[主机安装](NATIVE_RUNTIME.md)先初始化专用 Host。将 `RUNISLE_DISK_NATIVE_CONFIG` 设为本机私有配置的绝对路径。需要能读取 root 所有的私有 Host 根、身份文件和配置。核对 `j`、`claims`、`vms`、`recovery`、启用的卷与快照目录，以及 Kernel、RootFS、Scratch、Jailer、Firecracker 的路径和摘要。若设置 `RUNISLE_NATIVE_SOCKET`，必须与此配置一致。存储检查只验证本机资产，实际服务的连接、版本、资源归属和就绪状态仍由 Host Agent、授权探测和真实 Guest 验证。控制面 Compose 不自动挂载或启动 Native Host。
- **Embed** 先按[固定构建安装](DEPLOYMENT.md#暂存和启动-e2b-embed)和[本机受控连接手册](SINGLE_NODE_EMBED.md)在同机运行已锁定的实例。将 `RUNISLE_DISK_EMBED_DIR` 设为该部署暂存根的绝对路径。检查 `/var/lib/e2b`、`/orchestrator`、`/fc-*` 的必要目录、模板和构建缓存、四个持久卷，以及主要容器的归属、镜像和健康。首次 `up` 不设置运行时 Origin。磁盘绑定成功后，才启用同机私有连接及凭据。受限模式只接受桥内的 `http://embed-test:31000` 和 `http://embed-test:31002`，应使用专用桥，禁止将管理口映射到公网。已登记的 Embed 需在后续验盘前启动并就绪。

启用范围随首次登记固定。要把一个仅含控制面的实例改为同时核验其他运行时，先备份并在全新目录按新范围隔离恢复。不要编辑原始策略或在已启动的容器中替换卷。

## 4. 停机、开机和卸载保留

单盘模式关闭平台容器的自动重启。日常检查使用 `check-disk`，卸载容器和网络使用不带额外参数的 `down`，保留原数据库卷、状态目录及对象。开始前先停止外部流量和写入者，确认已保存工作区并收尾运行任务。

~~~bash
bash scripts/control-plane.sh compose "$state" down
~~~

开机先恢复磁盘和原挂载，再启动 Docker 和登记过的本机运行时，准备原离线清单及受控连接，最后使用下面的命令。可由本机运维系统在所有依赖就绪后按相同顺序执行。应用启停由同一部署账号管理，禁止通过裸 Compose 或 Docker 绕过检查。

~~~bash
set -euo pipefail
test -f "$state/settings"
test -f "$state/single-disk.json"
bash scripts/control-plane.sh check-disk "$state" |
    python3 -c 'import json,sys; d=json.load(sys.stdin); sys.exit(0 if d.get("scope")=="bound" and d.get("status")=="verified" else 1)'
bash scripts/control-plane.sh up "$state"
bash scripts/control-plane.sh compose "$state" ps
~~~

以上步骤适用于仅控制面或已有经验证连接的服务。[同机 Embed](SINGLE_NODE_EMBED.md#停机重启和恢复)使用单独的停启顺序，先以无 Provider 模式启动控制面并建立私网，再连接运行时。启动、备份和单独重启 API 时必须匹配实际的运行时配置。使用 `compose "$state" restart api` 仅重启 API，数据库和 worker 重新启动须通过 `up` 复核。原始磁盘政策在未重传锚点时继续生效。若磁盘和 Docker 数据同时完全丢失，新主机无法自行得知这里曾有安装，务必将既有服务启动和首次安装分开。

## 5. 旧部署升级、登记和回退

从不同版本的 ZIP 构建时，先[核对 Docker 实际复制的字节](DEPLOYMENT.md#离线源码包与-docker-构建输入)。未选择单盘的原 v3 安装保持原入口。在原版本维护窗口停写、备份、核验恢复，保留同版源码、凭据、状态、卷和运行时资产。旧版执行 `down` 后，**不设置** `RUNISLE_DISK_*`，在新源码目录以原账户对原状态执行 `up`。确认原库、对象、迁移和业务读取成功，再考虑选择单盘。检查 `wc -l < "$state/settings"`，不要打印或修改文件内容。

- 四行的早期 v3 未记录数据库卷路径摘要。首次新版 `up` 核实原库认证和内容，成功才写入本地绑定、迁移。可继续原模式。不能直接 `enroll-disk`。要启用单盘时使用该实例的新备份，在不同的私有目录按第 6 节隔离恢复。丢失旧目录时不能按卷名或路径认领。
- 五行且数据库卷带原路径标签的 v3 可原地登记。预检应显示 `existing-unbound`。停止业务流量和写入者，完成备份并确认回退方案。以下示例不带其他运行时，单次环境变量只应用于指定命令。

~~~bash
RUNISLE_DISK_ANCHOR=/ bash scripts/control-plane.sh check-disk "$state"
bash scripts/control-plane.sh compose "$state" down
RUNISLE_DISK_ANCHOR=/ bash scripts/control-plane.sh enroll-disk "$state"
bash scripts/control-plane.sh check-disk "$state"
bash scripts/control-plane.sh up "$state"
~~~

- 六行已登记，重复使用 `up`。每次启动核对原始文件系统 UUID、路径、inode、Docker 身份和集群，不把内核临时设备号当作永久标识。核验条件不全时保持停机。
- 登记中断、登记后要回退，或换盘重建时，不要移除第六行或删除绑定文件。优先重新挂回完整原盘并复核。若原绑定无法证明，在新目录用**升级前版本及其匹配备份**恢复。禁止旧二进制接管已由新版本迁移的数据库。切换前复核授权，原部署和恢复部署不得同时控制同一个运行节点。

## 6. 备份、整盘损坏和恢复

选择已有的独立可信介质，确认备份盘已挂载，目标目录还不存在，空间足够。独立介质可位于本机另一块盘。先关闭入口、停写、确认工作区最后保存点并处理所有未知状态。同机 Embed 先按[停机和恢复顺序](SINGLE_NODE_EMBED.md#停机重启和恢复)关闭桥，并在无 Provider 连接下执行备份，保留原磁盘登记与离线镜像配置。

~~~bash
backup=/mnt/backup/runisle-before-upgrade
mountpoint -q /mnt/backup
bash scripts/control-plane.sh backup "$state" "$backup"
sha256sum "$backup/backup.json"
~~~

在可信独立渠道记录摘要和备份时刻。备份结束时重新核对盘、集群和挂载，再尝试恢复原来运行的 API 和 worker。失败时确认是否仍停机，排查后按开机步骤恢复。切换到新版本前再次停写并关闭原栈。控制面备份包含同一快照的数据库、对象和检查点清单。另存运行时配置、模板、[Native 独立工作盘备份](LOCAL_VOLUMES.md)和有权限使用的凭据。控制面备份不能恢复旧 VM 的内存、外部运行时数据、Secret 明文或原始密钥。

整盘丢失时先确认原节点隔离并停止调度，重新准备本机磁盘与 Docker、所需运行时及对应版本。使用全新目录、已核对独立摘要的备份和显式磁盘配置。

~~~bash
export RUNISLE_DISK_ANCHOR=/
fresh="$(realpath -m ../runisle-recovery)"
bash scripts/control-plane.sh check-disk "$fresh"
bash scripts/control-plane.sh restore "$fresh" "$backup" 0 --isolated
bash scripts/control-plane.sh check-disk "$fresh"
bash scripts/control-plane.sh review "$fresh"
~~~

**备份后的撤权必须重施。** 逐租户核对管理员、密钥、项目角色、签发者、提供方凭据、Secret 引用、审批和旧队列，使用[隔离复核、撤权与显式放行](ISOLATED_RESTORE.md)的命令处理。通过后才能执行 `release` 和 `up`。恢复演练要比较检查点、内容、授权和实际业务结果。只有已验证的最新备份及最后确认的检查点可用于估算损失窗口，停机时间包含人工复核。盘内成功保存仍显示 `saved_local`，不据此声明异地容灾。

## 7. 离线安装

受信的 Linux amd64 构建机预置锁定的 PostgreSQL 镜像及构建依赖，在同一份校验过的源码根执行。选择一个尚不存在的私有输出目录。

~~~bash
python3 -B scripts/offline-images.py prepare /private/runisle-images
~~~

单独保管输出的清单 SHA-256。将完整的离线目录和匹配的源码包通过受保护渠道交付到目标机。清单目录须为当前账号独占，`images.json`、`images.tar` 需为 0600 的普通单链接文件。导入要预留最多两份归档的额外暂存空间。由接收方从可信渠道填入 `MANIFEST_SHA256`，再执行下列命令。

~~~bash
python3 -B scripts/offline-images.py load /private/runisle-images --manifest-sha256 "$MANIFEST_SHA256"
export RUNISLE_OFFLINE_IMAGES_FILE=/private/runisle-images/images.json
python3 -B scripts/offline-images.py verify "$RUNISLE_OFFLINE_IMAGES_FILE"
~~~

随后按第 1 节安装。校验锁定的 PostgreSQL 镜像 ID、API 源码构建输入摘要、镜像元数据及归档 SHA-256，按镜像 ID 启动且不拉取镜像。离线登记后，再次启动、复核、备份和恢复时保留该变量。升级需匹配新版源码的受信离线镜像，不能把旧清单移用于新输入。离线目录不包含额外的运行时、Guest、浏览器、反代镜像或密钥。


构建机导出的是 Linux amd64 的 Docker 本地镜像，使用无标签、非压缩 OCI 层。接收方同时核对原始归档、每个镜像的配置与层摘要。传统镜像存储按配置 ID 识别，containerd 镜像存储可按经校验的 OCI manifest ID 识别。若传统 Docker 仅将两个镜像之一写入 OCI 索引，加载器要求归档内完整存在两份受信配置、两份 manifest 和对应层，才会在私有临时副本补全索引并再次校验。校验失败、架构不符或镜像无法对应均拒绝。控制面本机的 `verify` 在使用 manifest ID 时仍需读取原归档，请连同清单保留。可运行 `python3 -B scripts/test-offline-images.py` 离线检查校验逻辑。
