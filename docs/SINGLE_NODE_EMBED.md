# 单机单盘上的本地 Embed

本入口面向一台专用 Linux/amd64 主机。示例把控制面、Compose 的 PostgreSQL、对象目录、Docker 数据和固定版 E2B Embed 放在同一块本地系统盘。演练使用同盘备份。正式备份可写到其他可信介质。恢复等级为 `host_local`。盘损坏时同盘备份也可能丢失。请按组织的灾备策略另存已加密、校验过的离线备份。

## 适用范围

- 按[部署说明](DEPLOYMENT.md)预先准备受信的独立主机、Docker、Python、KVM、hugepages 和官方 Compose。先为该主机设置管理员登录保护，隔离 Embed 的宿主网络。只准本地管理员使用主机管理端口。不要将 3000、3001、3002、5008、数据库或内网转发端口公布给用户。该桥不会防御宿主 root、Docker 管理员或已接管管理网络的进程。
- 在系统盘挂载于 `/`、`/run` 为 tmpfs、默认本地 Docker socket、没有自定义用户映射的主机上，用 root 运行管理命令。为控制面服务保留 UID 和 GID 10001。官方 Embed、单机部署脚本和前台桥接命令在同一主机运行。应用容器和桥接容器均不挂载 Docker socket。对 Docker 管理接口的只读身份核验由主机管理员启动的进程完成。
- 需有已校验的 `versions.lock.json`、官方 Embed 目录、专属团队凭据、不可变模板 build 和可物化工作区的 helper。RunIsle 租户在启动不带运行时的控制面后创建。依照[模板构建](DEPLOYMENT.md#构建并验证-runisle-模板)取得包含 `build_ref`、`guest_user`、`marker_sha256`、`workspace_helper_sha256` 的结果文件。不要用可变别名。不要与其他未授权的试验团队共用。
- 应用通过同一项目的私有 Compose 网络接入。只支持一个受信任 API 和一个 worker。该入口只转发本地 Embed API 及 client proxy，不能转发 dashboard、内部 gRPC、任意上游或任意代理请求。访问控制台、外部预览、TLS 和证书按[部署与鉴权](DEPLOYMENT.md)另行配置。原来的非单盘部署无需启用本入口。

## 准备镜像和验证目录

使用专用部署终端，所有命令从源码根目录执行。示例假定 `/private` 已存在、由 root 独占且模式为 0700，以下新目录和输出文件尚不存在。构建机需要 Python 3.11 或更新版本、Linux/amd64 和使用经典 overlay2 存储的 Docker。目标机可用 overlay2 或默认本地 containerd 数据根的 overlayfs。先在受信构建机的统一发行源码目录生成离线包，并从版本锁读取 nginx 镜像。下面的路径均为示例。通过受保护通道传递发行源码、离线镜像和各自的校验值，保留源码可执行位。

~~~bash
set -euo pipefail
umask 077
pg_ref=$(python3 -c 'import json;print(json.load(open("versions.lock.json"))["control_plane"]["postgres_image"])')
nginx_ref=$(python3 -c 'import json;print(json.load(open("versions.lock.json"))["deployment_tests"]["nginx_image"])')
docker pull "$pg_ref"
docker pull "$nginx_ref"
python3 -B scripts/offline-images.py prepare /private/new-node-images
nginx_id=$(docker image inspect --format '{{.Id}}' "$nginx_ref")
test "$nginx_id" = sha256:4e1344beeb5325f610d40944e24a9cdfda2854969343779710cd8bfab9b5b09b
docker image save --output /private/node-nginx.tar "$nginx_id"
sha256sum /private/node-nginx.tar
~~~

目标主机使用相同版本的解压源码，操作员已从独立可信渠道取得 **images.json** 的摘要 `IMAGES_SHA256`（上文 `Trusted manifest SHA256`）和 **node-nginx.tar** 的摘要 `NGINX_SHA256`。两者均为 64 位十六进制值。先按[官方部署](DEPLOYMENT.md#暂存和启动-e2b-embed)启动固定版 Embed，再进行单盘检查。已离线安装的主机按下文离线重启步骤先恢复 Embed。镜像目录由 root 独占，目录权限 0700，文件权限 0600、单硬链接。源码和镜像均不应位于部署状态目录里。加载前为私有校验副本预留约两倍镜像归档的临时空间。保留受信归档及其原清单，供每次启动核验。

~~~bash
set -euo pipefail
umask 077
sha256sum -c DELIVERY_SHA256SUMS >/dev/null
test "$(sha256sum /private/node-nginx.tar | cut -d' ' -f1)" = "$NGINX_SHA256"
docker image load --input /private/node-nginx.tar
python3 -B scripts/offline-images.py load /private/new-node-images --manifest-sha256 "$IMAGES_SHA256"
export RUNISLE_OFFLINE_IMAGES_FILE=/private/new-node-images/images.json
export RUNISLE_DISK_ANCHOR=/
export RUNISLE_DISK_EMBED_DIR=/private/e2b-embed
state=/private/runisle-node
python3 -B scripts/e2b-embed.py check "$RUNISLE_DISK_EMBED_DIR"
bash scripts/control-plane.sh check-disk "$state"
~~~

经典镜像存储报告 config 摘要。containerd 镜像存储可能报告单平台 OCI manifest 摘要。离线加载器核验控制面和数据库的完整清单、配置及各层。如经典 Docker 导出的归档索引缺少无标签镜像，加载器在受信内容核对一致后生成仅供加载的私有副本，并保持原归档不变。桥接器接受上文锁版 nginx 的 config 摘要，或此次验证过的 Linux/amd64 OCI manifest `sha256:d2b48dc4b4b9d87aad169e43a80ea394a9fa20cd90734e62fc39fc0751090b83`。若版本或导出格式不一致，请核实来源，避免以可变标签放行。

确认 Compose 与 Embed 使用同一 Docker 守护进程。检查报告中的 `scope`、`parent_disk`、`embed_checked`、各路径和剩余容量。必须核对 Embed 实际容器和卷所在设备。目录未挂载、面临空间或 inode 不足、卷被替换、权限不匹配时先恢复正确配置。切勿创建一个同名空卷或改写磁盘绑定文件。

### 已安装 Embed 的离线重启

仅在锁版 Embed 曾完成正常安装、镜像与全部五项运行文件均已就绪、团队独占且没有遗留实例的 Linux/amd64 主机使用。先确认管理面继续隔离、API、client proxy 和 orchestrator 均已停止，原四个数据卷仍在，主机具备 Embed 所需的默认 IPv4 路由。禁止以开放公网替代隔离配置。运行下列命令后，再执行上文的 `check` 和 `check-disk`。

~~~bash
python3 -B scripts/e2b-embed-offline.py --isolated-host "$RUNISLE_DISK_EMBED_DIR"
~~~

正常启动中的官方取件脚本会获取 [v0.32.0 orchestrator 校验文件](https://storage.googleapis.com/e2b-artifact-binaries/orchestrator/v0.32.0/orchestrator.sha256)。离线重启将这个固定摘要装入只读临时文件，保留原 Compose 校验步骤，禁止拉取镜像；本地校验的其余四项为 envd、Firecracker、内核和 BusyBox。实际二进制在启动前后分别核验。文件缺失、摘要错误或官方启动任务失败时，先检查当前运行情况和安装来源。不得重新初始化已有数据或重复创建团队。首次在线安装仍使用原官方步骤。

## 区分平台租户与 Embed 团队

- `TENANT_ID` 是本机 RunIsle 租户标识，由管理员首次创建时指定。下面使用 `demo`。复用或恢复已有部署必须取原值。
- `TEAM_ID` 是独立 Embed 的团队 UUID，使用该团队的 API Key。官方固定版默认种子为 `0b8a3ded-4489-4722-afd1-1d82e64ec2d5`。自建团队请使用管理员核准的小写 UUID。不要将 Embed 团队凭据用于登录 RunIsle。
- `RUNTIME_INSTANCE_ID` 和 `TEMPLATE_REVISION_ID` 是管理员给这个运行实例和这次固定模板分配的稳定平台标识。示例使用 `single-embed` 和 `node-pin`。重启和恢复沿用原值。不同实例和修改后的构建不能冒用旧标识。三个平台标识均以字母或数字开头，最长 128 个字符，后续允许英文字母、数字和 `._:-`。
- `BUILD_JSON` 指向本次[模板构建](DEPLOYMENT.md#构建并验证-runisle-模板)成功后保存的 JSON 文件。构建时保留命令的标准输出，将其重定向到私有的新文件，例如 `/private/build.json`。不要混入标准错误输出的进度或携带秘密的调试日志。

## 两个受信本地会话

两边都从同一发行目录执行，沿用上文的 `state`、`RUNISLE_OFFLINE_IMAGES_FILE`、`RUNISLE_DISK_ANCHOR`、`RUNISLE_DISK_EMBED_DIR`。两个会话各自设置上文的四个变量，使用同一管理员身份。开始时不传任何 `RUNISLE_E2B_*` 变量。首次启动控制面会创建本项目私有网络，API 只绑定主机回环。第一会话按下例创建管理员一次。已有部署跳过此代码块，按[停机、重启和恢复](#停机重启和恢复)启动。

~~~bash
set -euo pipefail
umask 077
TENANT_ID=demo
TENANT_NAME='Demo'
ADMIN_NAME='Administrator'
bash scripts/control-plane.sh up "$state" 0
bash scripts/control-plane.sh check-disk "$state"
admin_file=$(bash scripts/control-plane.sh init-admin "$state" "$TENANT_ID" "$TENANT_NAME" "$ADMIN_NAME")
test "$admin_file" = "$state/secrets/admin-$TENANT_ID.json"
test "$(python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))["tenant_id"])' "$admin_file")" = "$TENANT_ID"
~~~

确认 `scope=bound` 和 `embed_checked=true`。`init-admin` 输出私有 JSON 的路径。将文件中的 `token` 安全转入凭据系统，初始化后失效或轮换的令牌不可继续使用。隔离恢复不会复制原管理员明文文件，恢复时从原授权记录获取租户 ID 和有效管理凭据。

第一会话启动本地桥，终端显示 `local-embed-ready` 后保持前台运行。

~~~bash
python3 -B scripts/local-e2b-bridge.py --state "$state" --embed "$RUNISLE_DISK_EMBED_DIR"
~~~

第二会话先准备凭据与固定构建，再启用运行时。示例使用[官方部署时转存的团队凭据](DEPLOYMENT.md#暂存和启动-e2b-embed)，`KEY_FILE` 为 root 所有、模式 0600 的原始文件，每个步骤都禁止 `set -x`。先用该文件核验回环 API 权限，再安装服务 UID 专用的文件。新文件只存放在 tmpfs 的私有目录，不得将任何密钥正文写入命令行、环境变量或日志。若已存在服务文件，核对所属团队、来源和权限后继续，避免覆盖。

~~~bash
set -euo pipefail
umask 077
state=/private/runisle-node
export RUNISLE_DISK_ANCHOR=/
export RUNISLE_DISK_EMBED_DIR=/private/e2b-embed
export RUNISLE_OFFLINE_IMAGES_FILE=/private/new-node-images/images.json
TENANT_ID=demo
TEAM_ID=0b8a3ded-4489-4722-afd1-1d82e64ec2d5
BUILD_JSON=/private/build.json
KEY_FILE=/private/path/e2b-api-key
RUNTIME_INSTANCE_ID=single-embed
TEMPLATE_REVISION_ID=node-pin
test "$(findmnt -n -o FSTYPE -T /run)" = tmpfs
python3 -B scripts/e2b-embed.py probe http://127.0.0.1:3000 "$TEAM_ID" "$KEY_FILE"
if [[ ! -e /run/runisle-private && ! -L /run/runisle-private ]]; then
    mkdir -m 0700 /run/runisle-private
fi
test ! -L /run/runisle-private
test "$(stat -c '%u:%a' /run/runisle-private)" = 0:700
export RUNISLE_E2B_API_KEY_FILE=/run/runisle-private/embed-key
if [[ ! -e "$RUNISLE_E2B_API_KEY_FILE" && ! -L "$RUNISLE_E2B_API_KEY_FILE" ]]; then
    install -m 0600 -o 10001 -g 10001 "$KEY_FILE" "$RUNISLE_E2B_API_KEY_FILE"
fi
test -f "$RUNISLE_E2B_API_KEY_FILE"
test ! -L "$RUNISLE_E2B_API_KEY_FILE"
test "$(stat -c '%u:%g:%a:%h' "$RUNISLE_E2B_API_KEY_FILE")" = 10001:10001:600:1
cmp -s "$KEY_FILE" "$RUNISLE_E2B_API_KEY_FILE"
export RUNISLE_E2B_API_ORIGIN=http://embed-test:31000
export RUNISLE_E2B_PROXY_ORIGIN=http://embed-test:31002
export RUNISLE_E2B_TEAM_ID="$TEAM_ID" RUNISLE_E2B_TENANT="$TENANT_ID"
export RUNISLE_E2B_INSTANCE="$RUNTIME_INSTANCE_ID"
export RUNISLE_E2B_TEMPLATE_REVISION="$TEMPLATE_REVISION_ID"
read_build() { python3 -c 'import json,sys;print(json.load(open(sys.argv[1]))[sys.argv[2]])' "$BUILD_JSON" "$1"; }
export RUNISLE_E2B_GUEST_USER="$(read_build guest_user)"
export RUNISLE_E2B_BUILD_REF="$(read_build build_ref)"
export RUNISLE_E2B_BUILD_MARKER_SHA256="$(read_build marker_sha256)"
export RUNISLE_E2B_WORKSPACE_HELPER_SHA256="$(read_build workspace_helper_sha256)"
bash scripts/control-plane.sh up "$state"
bash scripts/control-plane.sh compose "$state" port api 8080
~~~

首次安装使用 `0` 分配空闲端口。第二次 `up` 可能重建容器，须读取最后的 `port api 8080` 输出。通过该回环地址或已部署的受控 HTTPS 入口访问控制台，用 RunIsle 租户的有效凭据登录。随后按[控制面操作指南](CONTROL_PLANE_USAGE.md)以该租户的管理员身份创建项目、保存工作区、指定上述模板启动，确认构建、Guest 和工作区均已就绪。写入文件时指定已读的 SHA-256，停止实例前保存工作区，并校验新检查点的字节及恢复状态。仅端口应答或数据库就绪不能证明已启动真实沙箱。

桥接容器以只读根文件系统和非特权 UID 运行，固定在原项目网络。宿主前台进程用 `/run` 内的 UNIX socket 复查来源、端口监听进程及实际配置。每次新请求都检查项目网络成员和客户端地址。两个数据通道和授权通道分别限制为 32 个并发连接。服务变更期间，每次发送都须通过前后两次网络快照比对、检查全员身份和真实来源地址。任一应用容器缺失、未运行或重建时拒绝转发。仅对启动阶段使用的固定格式团队指标 GET，在请求方已被完整识别且只缺另一应用时，可在授权前等待最多 3.5 秒。等待期间没有上游请求。只有来源容器、地址和策略仍有效，两个应用均在线且网络快照稳定后，才允许首次转发。该过程不会重发请求。后台每 5 秒复核，最多容忍连续 3 次合法的应用成员暂缺。固定数据库、网络或受控镜像发生变化、发现冒名或临时成员时立即拒绝并结束后台桥接。运行中额外接入其他容器、Embed 重启或生效监听被替换都可能导致服务拒绝转发。已进入传输的请求可能中断。不得将失败回执视作未发送，不要盲目重放写操作。

## 停机、重启和恢复

1. 暂停交互，核实队列和后台操作已结束。通过服务端正常停止或删除本项目沙箱，验证期望的检查点及实际团队实例清单。备份不包含 E2B 进程内存和活跃网络。保留对应的 Embed 模板、build、凭据配置及镜像。
2. 在第二个会话执行 `bash scripts/control-plane.sh compose "$state" stop api worker`。在第一个会话前台通过 Ctrl+C 关闭桥接，等命令退出并核实专属容器已经回收。不应向第三方容器发送信号。若管理进程被强制终止，请依据原项目名、标记和镜像核实残留资源。未确认归属或仍有活跃来宾时不得删除。
3. 执行 `bash scripts/control-plane.sh compose "$state" down`，保留数据库卷。下次启动时，先核对磁盘和 Embed，按上文无 Provider 的 `up`、桥接、带 Provider 的 `up` 顺序操作。主机重新启动后须先恢复私有凭据文件，不得复用上一次桥接的临时套接字。
4. 需要备份时，确认服务已无活跃运行时请求。桥接启用时不得直接执行慢备份，备份使用的一次性容器和应用长期停机均会导致桥接失效。保留上文磁盘与离线镜像变量，清除 `RUNISLE_E2B_*`，在同一部署上执行无 Provider 的 `up`、`backup`、`down`。将备份目录置于状态目录之外并限制读取权限。重启前确认没有新的用户请求或外部写入。
5. 在另一个不存在的状态目录执行 `restore ... --isolated`，按照[受限恢复](ISOLATED_RESTORE.md)复核权限清单、补做备份后的撤权、清理不确定操作，再根据最新审核摘要明确放行。隔离期只允许复核入口，禁止接入桥接、另起 worker 或公开管理端口。放行后重新完成上述两会话启动。不要让两个相同的历史控制面同时接管同一批实例。

### 主机关机后启动

每次开机都从干净的本地管理会话开始。先确认原盘、挂载、Docker 数据根及原卷完整。按照授权的宿主流程恢复 KVM、hugepages 和私有网络。没有原状态时停止，禁止使用新装命令替代找回数据。以下命令用于第一会话，须指向刚才核准的**原目录**。若 Embed 已健康启动，跳过离线重启。若部分服务在运行，先检查官方项目健康状况与原有资源，禁止重复初始化。

~~~bash
set -euo pipefail
umask 077
state=/private/runisle-node
export RUNISLE_DISK_ANCHOR=/
export RUNISLE_DISK_EMBED_DIR=/private/e2b-embed
export RUNISLE_OFFLINE_IMAGES_FILE=/private/new-node-images/images.json
test -f "$state/settings" && test -f "$state/single-disk.json" || exit 1
test ! -e "$state/recovery-isolated"
test ! -e "$state/restore-pending"
test -z "${!RUNISLE_E2B_*}"
python3 -B scripts/offline-images.py verify "$RUNISLE_OFFLINE_IMAGES_FILE"
python3 -B scripts/e2b-embed.py check "$RUNISLE_DISK_EMBED_DIR"
# 如 Embed 已正常停机，先按“已安装 Embed 的离线重启”一节恢复。
bash scripts/control-plane.sh check-disk "$state" |
    python3 -c 'import json,sys; d=json.load(sys.stdin); sys.exit(0 if d.get("scope")=="bound" and d.get("embed_checked") and d.get("status")=="verified" else 1)'
bash scripts/control-plane.sh up "$state"
python3 -B scripts/local-e2b-bridge.py --state "$state" --embed "$RUNISLE_DISK_EMBED_DIR"
~~~

桥接就绪后按“两个受信本地会话”的第二会话重新供应凭据，运行带运行时的 `up`。核对端口、平台租户、固定模板和工作区证据。若为已放行的隔离恢复，两个会话都要把 `state` 改成**新恢复目录**，禁止同时启动原栈。

### 拒绝启动时的排查

| 提示或现象 | 先核对 |
| --- | --- |
| `Single-disk check failed` 或本地存储身份改变 | 真实挂载、原目录权限和 UUID、原数据卷、Embed 服务及离线镜像。保留原状态，不创建空库。 |
| `Offline image verification failed` | 同一版源码、受信摘要、私有目录及文件权限、镜像和平台。区分配置与 OCI manifest 摘要。 |
| `Administrator initialization failed` | 先检查本机私有凭据文件是否已经成功写入、租户是否已登记。不要覆盖或重复初始化。 |
| `Local bridge unavailable` | 两个服务是否都以无运行时配置启动，控制面和 Embed 是否健康，回环端口与受信 nginx 是否匹配，是否存在额外网络成员或隔离标记。 |
| `PROVIDER_ACCESS_DENIED` 或 API 与 worker 启动失败 | 在私有管理终端查看 `compose "$state" ps -a` 和受限日志，复核团队权限探测、两项固定 origin、容器成员和桥接状态。先排除仍在执行的操作，再按完整停机和重启顺序恢复。不得把密钥、私有配置或完整日志发给第三方。 |

## 可复验的专属测试

仅用于授权的一次性测试主机和空闲的独占测试团队。不得在现有客户团队或生产部署执行。要求已启动锁版 Embed、已装离线镜像，并另备测试团队只读凭据文件 `KEY_FILE`，归属 root 或当前 sudo 调用者，权限 0600 且单链接。该测试以新随机租户和测试项目安装源部署与恢复部署。为控制面临时密钥使用 tmpfs。测试本身不修改正式凭据。

~~~bash
python3 -B scripts/test-local-e2b-bridge.py
python3 -B scripts/test-single-node-e2b.py --isolated-host --isolated-team \
  --work-dir /private/new-isolated-exercise \
  --images "$RUNISLE_OFFLINE_IMAGES_FILE" --embed "$RUNISLE_DISK_EMBED_DIR" \
  --team-id "$TEAM_ID" --key-file "$KEY_FILE" --build "$BUILD_JSON"
~~~

只有源沙箱读写、恢复后的另一实例回读、两份不可变检查点、PostgreSQL 与对象备份、分离恢复、撤权重放、跨租户拒绝和端点回收都达到断言后才打印 `complete`。成功后只回收本轮专属容器和精确绑定的两个数据库卷。状态和备份留在私有测试目录，随专属来宾销毁或按批准的数据保留策略处理。失败时保留私有证据。`check-unregistered-state-manually` 表示部署尚未完成登记，须核对专属工作目录和容器标签。`registered-services-down-volume-retained` 表示已下线该轮服务并保留卷。先核实真实实例、操作、卷和状态，禁止按宽泛前缀清理。证据范围见[同机验收报告](../reports/e2b-single-node.md)。
