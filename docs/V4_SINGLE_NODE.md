# RunIsle V4 单机 0074 离线安装与运维

**若站点已升级到 0074，不要重复执行安装或升级。** 以下步骤仅适用于通过验收并获准部署的环境。

新装只适用于一台**全新、专用的 Rocky Linux 10.3 x86_64 KVM 虚拟机**。部署脚本在该虚拟机内部执行，不在承载其他业务的物理宿主机上执行。API、后台 worker、PostgreSQL、Native Host 和静态管理台使用同一块本地系统盘。管理台与 API 共用来宾回环地址 127.0.0.1 的 8080 端口。没有集群、外部存储、来宾入站或公网管理入口。

## 新装默认值与 Host 资源上限

`scripts/single-node/node.py` 新装生成的 `native-host.json` 默认 `MaxVMs=100`、`MaxCPUCount=4`、`MaxMemoryMB=8192`、`MaxDiskMB=102400`。管理员可在管理台 **Native Host 详情 → 编辑资源上限** 修改上限，修改持久化到 `native-host.json` 同目录的 `host-limits.json`（0600，root），Host 重启后保持；不修改 `native-host.json`，因此不改变 `single-node.json` 的 policy 摘要。旧配置缺少 `MaxDiskMB` 时按 102400 MiB 处理。

新建 Native 沙箱可设置 `disk_size_mb`（`/workspace` 工作盘 `work.ext4` 的逻辑大小，默认 512 MiB，最小 512 MiB，最大受 Host 上限限制）。系统根盘仍由镜像模板固定，持久 Volume 机制不变；非 Native 提供方不接受该参数。

## 已有离线交付包

若已收到正式版源码与离线制品，无需另行构建。先从独立可信渠道核对两个归档的 SHA-256 及离线清单摘要。源码和安装包分别验收，不能混用 UI 或替换磁盘后沿用旧清单。以下命令以 Linux 工作站的同一私有交付目录为例。外层 `SHA256SUMS` 核对本批交付文件，源码内的 `DELIVERY_SHA256SUMS` 核对源码与证据。源码根目录的 `CHECKSUMS.sha256` 只记录历史输入，不用于本次验收。

```bash
set -euo pipefail
umask 077
release=RunIsle-v4-single-0074
sha256sum --quiet -c SHA256SUMS
sha256sum -c "$release-source.zip.sha256"
sha256sum -c "$release-openapi.json.sha256"
sha256sum -c "$release-console-proxy-linux-amd64.sha256"
(cd offline && sha256sum -c "$release-offline.tar.gz.sha256")
(cd offline && sha256sum -c "$release-offline.manifest.sha256")
sha256sum "offline/$release-offline.manifest"
work=$(mktemp -d)
unzip -q "$release-source.zip" -d "$work"
(cd "$work/microvm-studio-v3" && sha256sum --quiet -c DELIVERY_SHA256SUMS)
cmp "$release-openapi.json" "$work/microvm-studio-v3/contracts/openapi.json"
tar --no-same-owner -xzpf "offline/$release-offline.tar.gz" -C "$work"
cmp "offline/$release-offline.manifest" "$work/bundle/SHA256SUMS"
(cd "$work/bundle" && sha256sum --quiet -c SHA256SUMS)
```

核验后的 `$work/microvm-studio-v3` 为源目录，`$work/bundle` 为独立制品。`BUNDLE_SHA256` 取已核验的 `offline/*.manifest` 文件本身的 SHA-256，不能填写 tar.gz 文件摘要。本版清单请与同版验收报告和交付目录中的摘要交叉核对。新装请核对安装前准备的前两项运行条件，随后跳到[在新来宾安装](#在新来宾安装)。安装前继续保留源目录中的 `scripts`、`deploy` 和 `versions.lock.json` 内容与相对路径。

离线包同时保留原基础盘对应的 `guest-agent` 和新制镜用的 `output-guest-agent`。两者分别按实际文件摘要签认。新装或升级时从本批核准制品构建 `/opt/runisle/image-factory-0074/helper.ext4`，从该专用工具盘回读并核对 `image-init` 和新版 Guest。此步骤不在宿主解析用户根盘。独立重建的安装包会产生新摘要，须重新验收。源码 `prepare` 会把新编 Guest 同时写入新基础盘与工具盘；不能将这种重建包用作本次增量升级。

<a id="升级到-00661"></a>

<a id="升级到-00662"></a>

## 升级到 0074

仅接受已核实的 **0073-single-row**，所有步骤须带 `--from-0073-single-row`。0073 基础包、仅加沙箱 ID 的增量和平铺清单增量均不满足当前静态摘要。请先用对应受验交付升级至单行列表版，不能跳过来源检查。旧站数据库仍以 `0072_repository_access.sql` 为末次迁移。0074 添加 `runtime_snapshot_reclamation`、`runtime_execution_outputs` 和 `runtime_execution_chunks`，不回填历史行。

本版替换 API、Worker 和仓库服务的共用程序、Host 和 Web，保留原基础盘、内核、磁盘、网卡、受限管理入口、独立出口、拒绝网段及旧制镜工厂。对 API、Worker 和 Host 各新增专用 `zz-runisle-output.conf` 指定新 Agent 的摘要。Host 同时改用新工具盘。原有同名覆盖或新工厂目录会阻止升级。无需重启外层虚拟机。后文 0070 的出站部署不属于此次升级。

1. 工作站核验交付包及前版的核准备份。若仍是未开放内网 MCP 的旧代理，先按[代理独立升级与回退](V4_WEB_LOGIN.md#仅升级工作站代理)执行并验收。原工作站核对 `https/SHA256SUMS` 后保留控制器、代理、证书、身份与 SSH 隧道配置，继续采用原服务绑定。取得维护窗口并通知使用者停止业务，核对 Host、操作、写租约与待处理回执。使用受验代理时，确认无业务写入、上传、在途请求和上游连接后，通过原工作站控制器停止 HTTPS 接收新请求，保留 SSH 隧道。代理收到 SIGTERM 后最多等候 45 秒，不保证超时请求完成。确认 HTTPS 已停止、回环与 API 均无连接，再次检查所有业务空闲条件。若停止接近超时、出现新活动或观察到状态变化，先核对现场并恢复原入口，暂缓升级。不要用脚本清理用户业务。 已有调试端口的站点还需事先记录 `control status` 和 `control source`，确认 18897 无在途后通过原联动临停，保留原标记、来源配置和 HTTPS 实物。
2. 将已核实的同批源码及 `bundle/` 通过受控方式置于管理虚拟机 root 私有目录。目录必须使用真实绝对路径，制品目录 0700，源码与清单不得由非受信用户写入。以 root 从本版源码根运行以下命令。把 `bundle` 和 `backup` 改为本次绝对路径，备份目录须不存在。将 `BUNDLE_SHA256` 设置为上一步独立核准的清单摘要。

```bash
set -euo pipefail
umask 077
bundle=/root/ri-0074/bundle
backup=/root/ri-upgrade-0074first
# 仅在经核准的同卷克隆站点启用，所有阶段须使用同一模式
export RUNISLE_BACKUP_REFLINK=always
# 已有独立双网卡的受验节点必须显式要求原出口绑定
export RUNISLE_REQUIRE_UPLINK=always
: "${BUNDLE_SHA256:?supply the verified offline manifest SHA-256}"
upgrade_images() {
    bash scripts/single-node/upgrade-images.sh "$1" "$bundle" "$BUNDLE_SHA256" "$backup" --from-0073-single-row
}
upgrade_images preflight
upgrade_images upgrade
upgrade_images verify
```

   备份模式默认 `never`，按完整物理副本预算。上述示例适用于本次强制同卷克隆场景，`always` 会在停服务前试克隆并比较受信程序，再对 PGDATA、Host 状态、对象和镜像暂存区及 Web 使用 `cp --reflink=always`。不支持或跨设备时立即拒绝，禁止自动退化为全量复制。克隆仍与原文件共享物理块，删除某个在线修订后，冷备仍可能占用这些块。保留原备份，禁止为腾空间擅自删除、截断或修改。

   两种模式都要求可用空间超过原数据量、PG 回退与新版程序开销再加 2 GiB，并另有 inode 门槛。以全节点无回执修订的实际预留总额为基础，再保留制镜安全线 1.5 GiB 和运行余量 1 GiB。完整模式还需足额覆盖全部冷备和恢复开销。克隆模式额外计入 PG 与新程序和 256 MiB。暂存后、停机前、封闭写入后、冷备后和准入前分别核算。任何不足均停止切换，不以用户任务或既有备份抵扣。

3. 脚本核对容量、inode 和活动，停 API、Worker、Host、仓库服务和数据库，冷备 PGDATA、业务对象、Host 状态、配置、程序和页面。仓库主密钥只核对原文件身份和权限，不复制进冷备；恢复依赖原密钥及另行受限保管的备份。数据库原地重启，更新程序和页面，执行迁移，核对三张新表为空。新增工厂和服务覆盖，启动新版 Host 和仓库服务。准入前核对原沙箱、快照、镜像、项目、授权和产物记录摘要。此时 API 与 Worker 仍关闭。若未写入 `changing`，先核实原服务是否恢复。已有 `changing`、未写入 `admitted`、没有新写入且门禁通过时可执行 `upgrade_images rollback`，核对旧业务、快照文件、原工厂和冷备后，保留本次未放行的数据库和变更件到备份目录的 `failed/`，撤掉本版服务覆盖，恢复原冷备数据库、原程序和页面，沿用原密钥。若已有 `failed/`，不可重复执行回退。若数据库不可用、身份不符或冷备损坏，保持入口关闭并单独评估恢复。回退后跳过下一步。
4. 核实 Host 仍在原独立网络空间，主系统无默认路由，原沙箱记录、出站授权、镜像和访问权限摘要一致。仅在上述核对通过且决定开放写入后，在同一 shell 执行 `upgrade_images admit`，再执行 `bash scripts/install-v4-single.sh status` 和 `bash scripts/single-node/repository-service.sh check`。**admit 会在开放之前持久写入准入标志，之后禁止直接覆盖回退。** 确认原管理入口、旧用户、项目、Host 和制镜状态。工作站按[原站恢复步骤](V4_QUICKSTART.md#本次试用工作站机主)恢复转发。若准入后发现问题，先隔离入口并保留新增数据，单独评估恢复方案。 按切换前状态核验本地 SSH 回环、HTTPS 和可选调试入口。
5. API 与 Worker 由同一服务 UID 访问 `RUNISLE_IMAGE_STORE=/var/lib/runisle/image-store`。Host 使用 `/opt/runisle/image-factory-0074/image-factory.json` 和独立准备盘，已封装修订在 `/var/lib/runisle-native/images`。该目录和上传区必须随数据库、Host 原身份、业务对象和配置一并离线备份。停机前还需确认没有上传中、已排队、封装中、验证中、删除中、回收失败或等待清理的任务。沙箱仅允许 STOPPED、KILLED、DELETED，不能保留暂停或休眠实例。所有工作区写租约、执行任务、PTY 会话、未完成操作、测试运行和 Agent 任务应事先妥善结束。保留备份在受控私有目录，勿复制到源码或公开证据。

### 让已发布的镜像使用新版 Guest

旧修订中的 `/sbin/runisle-guest` 已在封装时固定。升级、重新启动和复验都不会改写它。管理员须从原系列导入新的修订，使用经授权的注入前根盘及对应内核。先核对当前修订与版本没有变化，核对上传可用量、租户额度、输入摘要与用途，再开始上传。验证双冷启、实际 Agent 摘要、成品和内核，等清理完成后方可发布。发布使新修订成为当前项。旧修订保留发布状态，历史实例沿用原绑定。如需恢复原默认选择，先核旧修订仍通过验证，再用管理台的修订回退操作，禁止覆盖原盘或回卷已准入数据库。

流式输出分块存放在同卷 PostgreSQL。每个执行两路合计最多 16 MiB 的有效内容，另有数据库页、索引、WAL 和冷备空间开销。到期清理能让数据库复用空间，不能假设系统可用空间立即等量增长。快照文件的实际分配量也可能因冷备、硬链或稀疏区域与逻辑长度不同。请同时核对磁盘余额、制镜预留、配额和下载需求。

### 更换 output-guest-agent 时保留既有封装修订

新导入或封装镜像使用当前 `RUNISLE_OUTPUT_AGENT_SHA256` 指向的新版 output-guest-agent，`sealAgent` 不会写入历史摘要。若升级程序中仅替换了 output-guest-agent 摘要，而 `/var/lib/runisle-native/images` 中仍保留旧封装修订，须由 root 通过服务私有 systemd drop-in（不得由普通用户写入）显式配置以下环境变量，并在 Host、API、Worker 中保持一致：

- `RUNISLE_NATIVE_LEGACY_AGENT_SHA256`：额外受信的旧 Guest Agent 摘要，逗号分隔的 64 位小写十六进制 SHA-256，去除首尾空白并去重后最多 16 个。本次保留旧基础盘/旧 r1 与旧 r2 时可列入 `bd19a2e8a9208832c5dc0e317e69f99d9f3a56a8a45984c72fe7f111628727be` 和 `c80b7797938df387f2a13c80535912bfb0a5fc046be93d883fbeeb07d283f616`。
- `RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256`：额外视为支持流式执行输出的旧 output-guest-agent 摘要，格式与上限相同。保留旧 r2 的流式输出能力时列入 `c80b7797938df387f2a13c80535912bfb0a5fc046be93d883fbeeb07d283f616`；不要把不支持流式输出的旧 r1 基础盘摘要 `bd19a2e8a9208832c5dc0e317e69f99d9f3a56a8a45984c72fe7f111628727be` 填入此变量，以免错误启用流式输出。旧 r1 只走 legacy preview。

两个变量未设置时不信任任何历史摘要；空项、通配符、`sha256:` 前缀、非小写十六进制或超过上限都会导致 Host/API/Worker 启动失败。不改变服务行为时不要顺带加入其他摘要。回退到旧版程序前须确认还没有封装或依赖新摘要的镜像：旧版 Host `readImage` 不认识新摘要，会拒绝加载使用新 output-guest-agent 的封装修订。回退时先停止写入并保留 `/var/lib/runisle-native/images`、数据库与配置的完整备份，按原流程恢复匹配的旧程序、旧摘要和旧业务数据。

### 单盘容量与工作站入口

本版升级不自动调整磁盘。0073 站点曾另经授权，先在隔离机做了独立冷复制、扩容及回退，再将指定站点的 25 GiB 系统盘扩至 50 GiB。停机前核对全部入口和写入活动，保留调试开关、SSH 身份与站点代理。停止代理和管理转发后，正常停止应用、数据库与指定来宾。核实没有进程持盘再创建独立冷副本，核原底盘、逐字节比较和检查镜像结构。仅扩副本，保留原盘与启动器，按原来宾参数起机。核对 GPT、前置分区与末分区起点、XFS UUID、身份和双网卡，并确认末分区和文件系统已扩展。校验失败时先停新来宾，仅在未开放写入且确认旧盘完好时恢复原盘和原启动器。正式准入后严禁回卷覆盖新数据。

本次保留 18898 管理转发和 18899 HTTPS 代理的原实物及证书，18897 沿用独立[调试增量](V4_MCP_DEBUG.md)及本机开关。指定站点的调试来源为 IPv4 全范围，认证和精确路径仍生效，HTTP 会暴露明文，应优先使用 HTTPS。其他部署不自动启用调试入口。代理源码已包含该增量，重新构建常规 HTTPS 程序的摘要会变化，勿替换已校验的在用程序或将其与新源码混作同一构建。

## 0072 仓库服务与恢复

- 要求 Rocky 系统已有 `/usr/bin/ssh`、`ssh-keygen`、`ssh-keyscan`、`/usr/sbin/debugfs` 和 tmpfs 的 `/run`。本版使用原发行包自带的受验平台根盘和固定摘要的 Git 2.43.0 及四个库。只从相符的发行根盘只读提取，不挂载盘，不使用客户镜像。私有加载器只服务于 `/usr/local/libexec/runisle/git/bin` 下的 Git 工具，不替换系统库。0074 升级沿用受验 0072 站点已有的 Git 工具和平台根盘，无需重新提取。全新安装使用本次明确核准的离线清单，经整体复验后只提取其中唯一的 `root.ext4`，即使重建导致文件系统 UUID 不同，也要同时满足本批根盘摘要及固定的五项 Git 工具摘要。
- `runisle-repository.service` 以独立、无法交互登录的 `rirepo` 用户运行。API、Worker 仅通过 `/run/runisle-repository/broker.sock` 和服务通信。服务使用受限的 Unix socket 及系统提供的对端 UID，工作目录在 tmpfs，主密钥为本站单独生成的 32 字节随机数据，文件 `/var/lib/runisle-repository/master` 仅允许服务身份读取（0400）。数据库、用户对象、Native 控制 socket 和运行配置对该服务不可见。
- 升级复用原独立出口与管理面拒绝范围。未配置独立出口时，服务使用专用无外网空间。在 Host 侧调整受控网段后，必须在维护窗口同步更新仓库服务的受控网段并复核绑定，再开放请求。管理员与用户仍需分别授权目标。SSH 来源主机指纹应经仓库管理员在独立渠道确认。用户代码和长期凭据不要进入交付件。
- 在本版源码根以 root 运行 `bash scripts/single-node/repository-service.sh check` 可核对站点资产、服务运行用户、绑定、私有工具和 socket。工作站 HTTPS 入口负责管理授权，HTTP 调试入口绝不用于录入密码或私钥。
- 启用后，每次备份都应在受控停写窗口保存包含仓库授权密文的数据库，并通过独立受限的备份系统托管对应的主密钥及身份映射。不要把主密钥写进普通备份、源码包、日志、终端或命令参数。密钥遗失时不能还原已有授权，不要重置或用另一站的密钥替代。恢复前停止入口和业务，先核对备份所属站点、身份、密文及密钥的配对关系和权限，确认服务健康后再放行。原 0071 的准入前冷备不含任何 0072 授权。
- 维护时还要确认没有进行中的仓库访问和交付。保留调试控制器当前开关，临时停止两个外部入口，等待所有客户请求自然结束并复核回环连接。不要以重新启用的方式覆盖手动关闭状态。

### 新装后同步已经核准的 Host 出口

全新安装时仓库服务通过独立网络空间保持离线。若站点已有独立出口且按 0071 → 0072 流程升级，脚本已同步 Host 绑定，正常情况下无需重复运行。以下命令仅供后续维护使用，无权开通网卡或放行地址。

1. 独立核验站点身份、入口和备份，记录入口开关。确认无进行中的仓库操作、沙箱或任务，关停入口并排空写入。保护原单元和网段配置。在来宾内用 root 进入本版本源码根，停止相关客户端和仓库服务。

```bash
set -euo pipefail
systemctl stop runisle-api runisle-worker runisle-repository
```

2. 由站点管理员独立完成已获批准的 Host 配置调整。确认 Host 已启动且当前使用目标网络空间。启用专属出口须先核准 Host 的 80、85 号配置与实际生效网段。若撤回独立出口，先按下节的既有流程解除 Host 绑定并启动 Host，确认管理面仍无默认路由。不要在此步骤操作数据库或更换密钥。
3. 运行同步命令。它核对现有单元、原应用身份和运行中的 Host，不修改 Host、路由或网卡。上一份单元和网段文件保留在仓库服务状态目录内新建的私有 `network.*` 子目录。

```bash
bash scripts/single-node/repository-service.sh sync-uplink
systemctl start runisle-repository
for try in {1..80}; do
    if [[ -S /run/runisle-repository/broker.sock ]]; then break; fi
    [[ $try -lt 80 ]] || exit 1
    sleep .25
done
bash scripts/single-node/repository-service.sh check
systemctl start runisle-worker runisle-api
for try in {1..80}; do
    if curl -qfs --noproxy '*' --max-time 2 http://127.0.0.1:8080/readyz >/dev/null; then break; fi
    [[ $try -lt 80 ]] || exit 1
    sleep .25
done
bash scripts/install-v4-single.sh status
```

4. 核实站点和原有入口的保护后再按原状态恢复访问。要撤回这次同步，先停写和停服务，恢复原 Host 绑定，再执行相同步骤并与维护前保存的单元比较。若命令中断、配置并非受管模板或存在不完整文件，保持入口关闭，核验原备份和实际状态后单独恢复，禁止反复覆盖配置。

## 0070 独立出站和整机冷启动

以下外层网卡操作只适用于首次配置专属出口或按 0070 原版交付手册维护。涉及 0070 升级和准入的命令必须使用该历史版本的脚本、离线包及其清单，不能用 0074 脚本代替。现有双网卡站点升级到 0074 不重复 stage、bind、unbind 或改动启动器。

[管理与用户操作](V4_SANDBOX_SETTINGS.md)。项目没有显式策略时默认引用内置共享配置 `outpol_public` 启用业务网络，新建标准 Native 沙箱默认按项目上限引用配置出站；旧实例不会自动接入网卡，显式断网或管理员限制仍生效。项目上限只能引用共享/内置配置，沙箱可引用共享/内置或本人个人配置。普通配置文件不改变出站策略。默认启用的是 Host 的按需能力。单机脚本独占新增 `70-runisle-egress.conf`，重名即停。预检要求原 Guest、原平台内核、KVM、TUN 和 `/usr/sbin/ip`。外层出口属于独立的站点变更，须单独授权并验证。禁止借此为主系统放开默认路由。

### 维护前与旧版恢复

- 适用受验的 Rocky 单盘 QEMU 节点。通过原管理网确认实例、磁盘、CPU、内存、磁盘空间和 SSH 身份，封存原始启动参数、启动程序摘要、服务文件和转发控制器。确保旧入口仍按原摘要核验。若另建启动程序，由节点控制器仅在 start 分支校验并分派到新程序，原 status 与 SSH 身份校验保持不变。备用原始控制器必须具备独立校验记录，在原进程完全退出后才能恢复它并启动旧单网卡。先执行本章前述停写和静默确认。整机断电前停止本节点的回环转发，重启后按原身份重连。仅应用升级时保持原隧道。
- 旧机执行 `bash scripts/single-node/cgroup-boot.sh stage`。核对原单元与准备脚本，独占写入 `70-runisle-cpu.conf`。默认权重 100 让 systemd 在准备脚本运行前启用 CPU 控制器。保留 cpu、memory、pids、KVM 和 TUN 全部门槛。新装会自动执行这一步。撤回仅限独立维护窗口下使用同脚本 `unstage`，旧版冷启可能再次遇到下述时序问题。
- 若另获准为无默认路由的外层 QEMU 来宾添加独立出口，先选空闲网段，确认 `10.223.71.0/24`、接口名和 MAC 均无冲突。本脚本只支持此专用网段。以 root 从受信源码根执行 `bash scripts/single-node/uplink.sh stage "$MAC"`，其中 MAC 使用唯一的 `52:54:00:xx:xx:xx` 小写格式。此步写入仅匹配第二 MAC 的 NetworkManager 不接管规则及独立服务。核实原启动脚本的所有资源门槛。受验站启动器要求宿主可用内存至少 8,000,000 KiB，运行盘所在卷可用空间严格大于 28,646,752,256 字节。优先在关机前已满足门槛，不能把在运行进程的常驻内存直接计为可回收量。保留原校验和启动程序，另建独占、受校验的新入口。停机并确认旧 QEMU 完全退出后，只在此来宾原启动参数中追加以下两项。禁止删除第一张网卡的 restrict，禁止为第二张增加 hostfwd。

```bash
-netdev user,id=riout,net=10.223.71.0/24,ipv6=off \
-device virtio-net-pci,netdev=riout,mac="$MAC"
```

- 开机后核对原 SSH 身份、节点和磁盘绑定、主系统仍无默认路由、服务和原库。启动 `systemctl start runisle-uplink`，检查 `ip -n runisle-uplink route show default` 中仅有 `10.223.71.2 dev ri-out` 这条出口。确认正确后再开始应用迁移。若未通过，保持入口关闭，按原维护顺序关机，用原 QEMU 参数和原盘启动，核验原服务。不能同时运行两台指向同一盘的虚拟机。

### 绑定 Host 与准入前撤回

在 `upgrade_images upgrade` 已完成、`upgrade_images admit` 尚未执行的维护窗口绑定。若仅使用站点原有受控网络，可跳过第二网卡绑定，仍须配置管理面拒绝范围。先检查 `/etc/systemd/system/runisle-native-host.service.d/` 的归属、管理设置和已有覆盖项。在本机私有设置中将宿主所有全局 IPv4、管理网和其他租户所在网段按逗号分隔写入 `RUNISLE_RESERVED_CIDRS`。每个单地址用 `/32`。普通私网默认不通，确有独立业务网授权才追加 `RUNISLE_BUSINESS_CIDRS`。不要把测试目标、凭据、整段共享网或命令写进设置。以独占新建的 `85-runisle-limits.conf` 保存，属主 root、权限 0600，内容形如以下示意。示例地址须由部署方替换为真实的拒绝范围。

```ini
[Service]
Environment=RUNISLE_RESERVED_CIDRS=192.0.2.0/24,198.51.100.1/32
```

确认两业务入口关闭、无实例活动与在途操作。仅在准备好专属第二张网卡并核实其网络空间时按如下操作。

```bash
systemctl stop runisle-native-host
bash scripts/single-node/uplink.sh bind "$MAC"
systemctl start runisle-native-host
sock=/run/runisle-native/control.sock
for try in {1..160}; do
    if [[ -S $sock && $(stat -c %u:%g:%a "$sock") = 0:1477:660 ]]; then break; fi
    [[ $try -lt 160 ]] || exit 1
    sleep .25
done
pid=$(systemctl show -p MainPID --value runisle-native-host)
test "$pid" -gt 1
test /proc/"$pid"/ns/net -ef /run/netns/runisle-uplink
test ! /proc/"$pid"/ns/net -ef /proc/1/ns/net
test -z "$(ip -4 route show default)"
upgrade_images verify
```

`bind` 独占创建 `80-runisle-uplink.conf`，Host 使用独立命名空间并通过文件系统 Unix socket 接受请求。保留 QEMU 内部网段和原管理网段的禁止规则。上游受路由、防火墙和用户态 NAT 能力限制，特别是 ICMP。单次 TCP 握手不代表业务请求获准，须以目标服务实际应答为准。确认全部门槛后回到升级步骤 4 执行一次准入，再恢复原通道。

若准入前放弃，先核实 Host 已无访客、业务入口仍关闭，停止 Host，核实本次独占的 85 文件与原始副本相同后移至本轮私有备份，执行 `bash scripts/single-node/uplink.sh unbind "$MAC"`，再执行 `upgrade_images rollback`。脚本自动撤回 70 号能力配置，保留失败现场。若需回退外层，核清空闲和身份后整机优雅关机，使用保存的原 QEMU 启动器、管理网和原盘，保留本次专用启动材料。第二网卡不存在时仅匹配其 MAC 的不接管规则不影响主网卡。如需撤回 CPUWeight，须另按上文处理。控制器启动后核对 `readyz`、原服务状态、主系统默认路由、隧道和证书。准入后禁止用冷备覆盖运行库。

## 从更早版本升级

旧站需按各自历史交付版本逐步至 0073 单行列表版。0072 到 0073 使用 0073 原交付，再按照静态增量的基线说明依次更新。0071 到 0072 使用 0072 交付。0070 到 0071 请用 0071 交付。0069 到 0070 请使用 0070 版脚本、出口部署说明和清单。0068 到 0069 请使用 0069 版脚本和相应清单。

### 升级到 0066

历史 0065.1 站点需要先参照原 0066 交付包的手册和清单完成镜像工厂迁移与独立核验，再依次按原版手册升级至 0066.2 和 0066.3。

## 升级到 0067

0066.3 到 0067 须使用原 0067 包的手册、程序和脚本。本节用于辨别两个阶段，不要在已迁移站点重复运行旧版升级。

## 升级到 0068

0067 到 0068 使用 0068 交付包和对应脚本，核验完成后再使用 0069 升级脚本。

## 0070 试用站点的升级边界

2026-12-16 指定试用站已从 0069 升至 0070，包含 PostgreSQL 迁移、独立出口和整机冷启动。保留原盘、数据根、账号、SSH 身份、HTTPS 代理和证书，冷启动后恢复原隧道。默认项目授权和沙箱设置均为空。管理面无默认路由，仅 Native Host 通过独立网络空间使用新网卡。该站本轮全程指定 `RUNISLE_BACKUP_REFLINK=always`，需要同卷克隆成功，不允许退化为全量复制。准入以后禁止直接回卷。冷备和原件位于同一单盘，不能抵御整盘丢失，请另做独立保护。见[现场核验](../reports/v4-single-0070.md#试用站升级)。

恢复后采样可用 11,687,329,792 字节，未结算预留 6,578,025,384 字节。按当时物理余量，新增导入的 raw 盘加非平台内核合计须严格小于 `(可用字节 − 未结算预留 − 1.5 GiB) ÷ 3`，约 1.09 GiB。复用内核也需独立复制。当时不能并行再导入 2 GiB 根盘。以页面及提交时的实时物理空间和租户额度校验为准，不能按 8 GiB 文件上限推算可用容量。请勿手动清理未结算任务或旧备份。

## 安装前准备

- 使用系统管理流程创建 Rocky 10.3 GenericCloud 虚拟机并分配随机强密码、独立 SSH 密钥。保留私钥和登录凭据在设备所有人的受限目录，别写入安装包。选择支持嵌套 KVM 的 CPU，至少 2 vCPU、4 GiB RAM、25 GiB 单个 virtio 系统盘，根分区使用本地 XFS 或 ext4。建议先留存一份未装应用的空白机快照。
- 打开 SELinux Enforcing，确认系统有 `/dev/kvm`、`/dev/net/tun`、cgroup v2 及根组 CPU、memory、pids 委派、systemd、Python 3.12、e2fsprogs、openssl、curl、GNU tar、coreutils、util-linux、iproute、shadow-utils、policycoreutils。虚拟机无需 Docker。安装前要求可用空间至少 10 GiB 且至少 65536 个空闲 inode。预留 UID/GID 70、1477 和回环端口 5432、8080。
- 如果需要从源码重新构建，请在离线构建工作站准备制品，使用经过核验的源码、Go 1.26.8、Node 24.18.0、pnpm 11.25.0、Python 3.12、GNU tar、e2fsprogs、binutils、已缓存的项目依赖。推荐预留 5 GiB 工作空间。全程不要启动 Docker 或下载未知镜像来代替缺失制品。构建前在可信工作站缓存与 `frontend/pnpm-lock.yaml` 匹配的包，含 Inter 与 Manrope 可变字体。最终管理台部署不依赖外部字体站点。
- `CACHE` 是已有可信本地制品的绝对目录。`prepare` 核验下面的输入，随后构建普通生产版 API、Host、Guest 和 image-init 二进制，不设置测试构建标签。源码交付不附大镜像、用户凭据、Git 工作区或操作系统安装包。

| 位置 | 内容与验证 |
| --- | --- |
| `images.tar` | 本地受信 Docker save OCI 存档。用 `versions.lock.json` 锁定的 postgres 17.12-alpine Linux amd64 镜像，PostgreSQL 配置 ID 为 `7ca836c067afa3803fd1bdfe759372265d0b1918a1cae475a16f4490034b3408`。用可信交付渠道单独确认整个归档的 SHA-256。支持已有的单机组合归档，仅提取配置和未压缩层清单完全一致的 PostgreSQL 文件。 |
| `release/firecracker.tgz`、`release/vmlinux`、`release/kernel.config` | 依据 `versions.lock.json` 的 `native_runtime` 核验 Firecracker 和 Jailer 1.16.2、Guest Linux 6.1.155 及配置。 |
| `busybox` | 静态 Linux amd64 BusyBox，固定摘要见 `scripts/single-node/prepare.sh`。 |
| `go/go1.24.0.linux-amd64.tar.gz`、`go/go1.25.0.linux-amd64.tar.gz` | 本地完整官方归档，各自核验 SHA-256。 |
| `git/usr/bin/git`、`git/lib/x86_64-linux-gnu/` | Linux amd64 Git 2.43.0、ld-linux-x86-64.so.2、libc.so.6、libpcre2-8.so.0、libz.so.1，各自按脚本固定摘要核验。 |

在源码顶层以普通用户构建。定义 `CACHE` 和 `BUNDLE` 为不同的绝对路径，`BUNDLE` 必须尚不存在。`PG_ARCHIVE_SHA256` 是独立取得的受信整包摘要，不要从不可信下载件现算现信。

```bash
umask 077
pnpm --dir frontend install --offline --frozen-lockfile
pnpm --dir frontend build
python3 -IB scripts/single-node/test_node.py
bash scripts/install-v4-single.sh prepare "$CACHE" "$PG_ARCHIVE_SHA256" "$BUNDLE"
```

保存输出的 `bundle_sha256` 到独立可信渠道。它固定全部二进制、前端文件、模板、版本锁和 PostgreSQL 根文件包。离线版本只接受来自受控系统的可信制品。SHA-256 不能替代来源审查。切勿把外部用户上传的镜像、脚本或 tar 交给 root 执行。

## 在新来宾安装

把源码 ZIP 的 SHA-256 和制品目录的 `bundle_sha256` 分开交付和校验，两者不能互相替代。先从独立可信渠道取得源码 ZIP 的完整摘要，用 `sha256sum` 比对收到的 ZIP，再在未使用的私有目录解压，在项目顶层执行 `sha256sum -c DELIVERY_SHA256SUMS`，逐项通过才可构建或调用脚本。只有来源已核实的归档才可交由管理员处理。若经由 tar 传输，使用仅 root 可写的新目录及 `tar --no-same-owner -xpf`，避免继承构建机的数值身份。传输后重新核验源码和脚本摘要。

由操作员把受信的源码安装入口、`scripts/single-node/`、`deploy/runisle-native-host.service`、`deploy/single-node/`、`versions.lock.json` 和完整制品目录复制到新虚拟机两个独立的私有目录，保留相对布局。以下示例使用 `/opt/runisle-src` 和 `/opt/runisle-bundle`。两目录应归 root 所有、权限 0700，父目录无链接且不可由其他用户写入。不要用用户可修改的路径运行 root 安装入口。安装机无需前端和 Go 构建工具。

在来宾里以 root 从可信渠道取得 `BUNDLE_SHA256`，先运行无写入预检，再显式选择一次性初始化。

```bash
cd /opt/runisle-src
bash scripts/install-v4-single.sh preflight /opt/runisle-bundle "$BUNDLE_SHA256"
bash scripts/install-v4-single.sh install /opt/runisle-bundle "$BUNDLE_SHA256" --new-rocky-vm
bash scripts/install-v4-single.sh status
bash scripts/single-node/repository-service.sh check
```

脚本建立无登录系统账户 ridb、riapi 和 rirepo，分配独立 Jailer UID/GID 范围，部署 systemd 单元，创建本地 PostgreSQL 私有根、数据库、对象根、Host 目录和只读模板，执行数据库迁移并首次登记租户 `studio`。它检查 Host Socket、服务就绪、单盘绑定、回环和前端首页。新装路径、服务名、身份或端口有占用就拒绝。中途出错会保留现场，禁止把脚本当重装或升级命令重复调用。

| 持久位置 | 内容 |
| --- | --- |
| `/opt/runisle-postgres/var/lib/postgresql/data` | PG 17.12 数据，系统服务以专属非 root 身份和独立 RootDirectory 启动 |
| `/var/lib/runisle` | 应用数据库连接文件和 `objects` 对象根，目录权限 0700 |
| `/var/lib/runisle/image-store` | API 与 Worker 共用的制镜暂存区，仅服务账号访问 |
| `/var/lib/runisle-native` | Host 身份、实例与原生卷、恢复证据，`images/` 保存固定修订与验证回执 |
| `/opt/runisle/image-factory` | 制镜配置与受信辅助盘，部署时由本批 `image-init` 和配套 `guest-agent` 生成 |
| `/opt/runisle`、`/opt/runisle-web` | 受信 VMM、内核、Guest 根盘和工作盘模板，静态控制台 |
| `/var/lib/runisle-repository` | 本站独有的仓库服务密钥与受限出口配置。密钥须与数据库分离保管 |
| `/usr/local/libexec/runisle/git` | 从受信发行盘提取的固定版本 Git 和配套加载器 |
| `/etc/runisle` | 配置、安装清单摘要、单盘绑定和初始化凭据，限 root 读取 |

常规启动会复核根文件系统 UUID、数据库系统标识、Host 身份、实际设备与各数据根身份，拒绝路径替换、跨盘及绑定不一致。运行时可用空间和预留依然由 Native Host 独立报告，不能用安装时的空闲读数推算当前容量。导入按三倍根盘与配套内核合计大小预留，复用有效内核与自带内核同样计费，平台核额外计零，扣除全部未完成预留后还需大于 1.5 GiB 空闲。已封装的历史盘仍占用空间。请在开始前核对[制镜额度与回收条件](V4_VM_IMAGES.md#状态回退与额度)。

## 登录和试用

在受控工作站按[单机 HTTPS 登录说明](V4_WEB_LOGIN.md)设置独立的 SSH 隧道和 HTTPS 入口，完成首次改密。API Key 继续用于 API 与 MCP，禁止将密钥或密码发送到明文网页。

用受控的私有读取方式从来宾提取首次凭据。下面命令应在工作站的独立私有目录运行，需要来宾管理员对该文件有非交互读取权限。命令不把令牌打印到终端或日志。

```bash
set -euo pipefail
umask 077
ssh -T runisle-node 'sudo -n cat /etc/runisle/initial-admin.json' |
  python3 -IB -c 'import sys,json,pathlib; data=json.load(sys.stdin); assert data["role"]=="admin" and data["tenant_id"]=="studio"; pathlib.Path("admin-token").open("x").write(data["token"]+"\n")'
```

通过受控客户端使用回环上的 API 与 MCP，或按[内网 MCP](V4_WEB_LOGIN.md#内网-mcp)用证书覆盖的工作站地址接入。**初始令牌仅有效 24 小时。** 到期前进入“管理 → 成员与角色 → Administrator → 管理密钥”，按需要签发新密钥，授权主体和时限由操作员决定。密钥仅展示一次，安全保存并从另一窗口验证。确认不再依赖初始密钥后再按管理流程撤销。不可重复运行 `init-admin` 为已存在的租户续权。

新装数据库仅有初始管理员与运行配置。按[快速上手](V4_QUICKSTART.md)使用自己的入口新建项目、查看资源并验证检查点恢复。开发与测试使用 REST 或 MCP。新装不会自动复制试用机已有的项目、会话和历史授权。

## 运维和故障处理

- 工作站或用户服务管理器重启后，先确认原管理虚拟机和 SSH 授权正常，再检查回环隧道和 HTTPS 代理。依次恢复缺失的服务，核验隧道状态、证书和 HTTPS 就绪响应。试用站点机主见[本站恢复步骤](V4_QUICKSTART.md#本次试用工作站机主)，独立安装见[工作站服务](V4_WEB_LOGIN.md#工作站准备)，使用现有身份与目录，不重复初始化。停机前先确认用户都已保存，正常回收所有计算，检查 Host 活跃及预留为零、无待处理操作和未核实回执。保留数据库、对象、卷、镜像及 Host 配置整套数据。仅停止工作站转发不会停止服务。服务按 systemd 单元启用，API、worker 在 Host 完成冷启动磁盘校验前最多等待 30 秒。实际等候包括应用启动和就绪检查，请以 status 结果为准。
- 从已安装的来宾里以 root 执行以下命令。维护前完成检查再执行 stop，恢复使用 start。切勿把启动命令当作新环境安装方式。

```bash
systemctl stop runisle-api runisle-worker runisle-native-host runisle-postgres
systemctl start runisle-postgres runisle-native-host runisle-worker runisle-api
cd /opt/runisle-src
bash scripts/install-v4-single.sh status
bash scripts/single-node/repository-service.sh check
```

- 在此前 0066.2 隔离机及本次两台 0068 隔离机整机冷启动时，均观察到 `runisle-cgroup` 首次返回 1，依赖的服务未自动启动。仅在核实 `/dev/kvm` 和 `/dev/net/tun` 存在、cgroup v2 根 `subtree_control` 包含 cpu、memory、pids，且 `/usr/local/sbin/runisle-node-check` 成功后，才可执行上面的 start 命令。等待本机 8080 的 `/readyz` 返回 204，再核实 status。这些隔离机均由此恢复，首次失败根因未确定。
- 备份优先在完成干净停机后从虚拟化平台制作整盘一致快照，纳入私有配置和身份、数据库、对象、卷、模板与服务。备份含机密，需独立加密保管，恢复演练不得接入原库或与现有服务并行取得业务写权。
- 本安装入口不接受覆盖升级。升级前验证可恢复备份及数据库迁移兼容性，留存旧版源码、资产摘要和同一时刻的完整数据。需回滚时先隔离新实例的写入，恢复原版本对应的完整盘和身份，经状态检查后再开放访问。不要只替换二进制或直接拷贝数据库文件。若 inode、Host 身份、PG 系统标识或绑定证据改变，应先查证原盘，禁止手工改绑定值。
- 排错时读取 `systemctl status`、按单元筛选的 journal 和管理台操作回执。凭据、连接串、请求头和文件内容不应进入报告。若状态为 UNKNOWN、写租约未解除或终止回执无法确认，原地保留实例和工作盘，让控制面完成对账，勿直接删除进程、租约、数据库或磁盘。

