# 单节点持久卷与离线恢复

## 启用条件

仅在自管 Linux x86_64 Native Host 上启用。按[运行时部署说明](NATIVE_RUNTIME.md)为 Host 和 Guest 同时构建当前版本，迁移数据库至 0042 或更高。在 Host 配置的 `Host` 对象设置 `"Volumes": true` 和 `"GracefulStop": true`，重新启动服务。旧模板和缺省配置不开启。需要 root 管理的 `/usr/sbin/mke2fs`、能够预分配磁盘空间及执行原子重命名的本地文件系统，Host 的数据目录与 Jailer 工作盘须同一文件系统。卷目录权限为 0700，离线磁盘与回执为 0600。禁止让其他进程修改文件。

在控制台“Native Host”探测原节点，检查在线状态、原身份、镜像和空余空间。在“持久卷”查看可写节点。每个卷分配 64 至 8192 MiB，计入对象存储配额。整盘备份、恢复和原匿名盘保留需要额外空间。当前只支持单机原地使用。原生 E2B Volume 未接通，已有 E2B 工作区可用[检查点物化与换绑](PROJECT_WORKSPACES.md)。

## 操作步骤

1. 创建卷，选择原节点和容量。先在沙箱详情对同节点独立沙箱执行受控停机。旧实例没有保留原工作盘的可核验回执时，换盘会被拒绝。项目工作副本、会话、环境计划、快照、自动休眠或测试运行专属沙箱不可换盘。
2. 选择卷并使用“挂载并启动沙箱”。首次成功预留使卷永久归属该项目。原工作盘独立保留，新卷作为 `/workspace` 在 Guest 启动前接入。启动计算可能产生费用。仅支持挂载根路径 `.`，不支持运行中热插拔。Guest 验证文件系统标识、容量与写入纪元，观察状态为 `mounted` 后再写入。
3. 受控停机后默认保留附件，启动时继续使用同一卷并更新写入纪元。要换卷或备份，先确认停机完成，再选择“卸载”。该动作不会启动计算。物理写入者未退出、Host 断联或无法确认磁盘归属时不能接手。使用“操作”查看错误和重试状态。
4. 在可用离线卷上选择扩容。禁止缩容。预分配成功后显示新磁盘容量，文件系统容量待下一次 Guest 挂载后核验。创建备份时复制整盘并比对 SHA-256。备份只读，选择“恢复到新卷”可生成独立磁盘。恢复后用已知文件摘要验证业务数据。需要应用一致性时先由应用提交数据并正常退出。
5. 管理员可以延长保留期限。删除前先释放附件和全部子副本引用。批准后仅当前管理员、当前凭据和卷版本可在两分钟内提交一次删除。项目回收不会代删卷，存在卷或备份时显示引用阻断。停机、卸载和删除沙箱保留卷。已派发操作不允许取消，失去回执时先按操作 ID 核对，不能另建相同请求替代。

## 接口

路径均以 `/api/v1` 开始，写请求带独立的 `Idempotency-Key`。扩容、备份、恢复、校验、保留和删除链使用 `If-Match` 指定当前卷版本，附件也支持该版本校验。除保留、批准和卸载外，写操作返回待执行操作。查询对应 `/operations/{id}` 至终态。

| 调用 | 参数或结果 |
| --- | --- |
| GET /volumes、GET /volumes/{id} | 清单按 project_id、cursor 和 limit 查询。查看版本、挂载状态、保留期和校验摘要 |
| POST /volumes | name、size_mb、storage_profile_id，只有单一节点可省略节点 ID |
| POST /volumes/{id}/attachments | sandbox_id、可选 mount_path |
| DELETE /volumes/{id}/attachments/{sandbox} | 解除已停机的附件 |
| PATCH /volumes/{id} | size_mb |
| POST /volumes/{id}/backup、POST /volumes/{id}/restore | 新副本 name |
| POST /volumes/{id}/verify | 读取整个离线盘并计算摘要，备份另核对原摘要 |
| PATCH /volumes/{id}/retention | retain_until，带时区的 RFC 3339 日期时间 |
| POST /volumes/{id}/deletion-grant、DELETE /volumes/{id} | 先批准，再使用批准响应中的新版本删除 |

MCP 按主体与运行时能力发现 `volume_create`、`volume_list`、`volume_attach`、`volume_detach`、`volume_delete`。版本字段为 `expected_version`。删除前需管理员通过控制台或 REST 完成对应的服务器端批准。列表只输出约定字段，查看完整挂载凭据状态使用 REST。创建与附件操作的受理并不保证物理盘已经可用。

## 备份、重装与故障处理

**控制面备份只包含 PostgreSQL 和对象目录，不含任何 Native Host 卷、Jailer 工作盘或主机身份文件。** 同一节点上的只读备份也无法防护整机故障。

1. 停止接收新任务，等待在途卷操作结束，要求所有写入者受控停机、解除挂载，并核对 cgroup 无运行实例。确认没有 `reserved`、`uncertain`、未完成删除目录或未知所有者。冻结 API、MCP 写入口和 worker，停止 Native Host。在同一冻结窗口备份控制面与 Host 的完整持久状态。保护 Host 身份、受信配置、制品摘要、历史 claims 和数据库，不能单独重建或复制到另一个活动节点。
2. 在授权的受保护独立存储中建立空备份目录，保存同一 Host 根目录下完整的 `volumes` 子树，包括回执与删除墓碑。保持 UID/GID、权限和完整文件内容。拒绝链接及特殊文件。在可信、只读或签名清单中单独保存路径、大小和每一文件的 SHA-256。以下仅展示已冻结且通过检查的本地卷子目录复制。变量应指向已审计的绝对路径，备份目标与源目录分开，先确认空间充足。
   
   ```bash
   set -euo pipefail
   umask 077
   test ! -e "$BACKUP/volumes"
   (cd "$HOST_ROOT" && test -z "$(find volumes ! -type d ! \( -type f -links 1 \) -print -quit)")
   (cd "$HOST_ROOT" && find volumes -type f -print0 | sort -z | xargs -0 -r sha256sum) >"$BACKUP/volumes.sha256"
   cp -a --reflink=never "$HOST_ROOT/volumes" "$BACKUP/"
   (cd "$BACKUP" && sha256sum -c volumes.sha256)
   ```
3. 仅在原节点停机并确认原身份为唯一持有者时恢复。使用同一时间点的控制面、同一 Host 根目录与制品，同一 cgroup 父组和 Jailer UID/GID。保留旧目录离线，原位置必须为空，禁止覆盖已有内容。先比对可信清单、文件数量与权限，再按相反方向复制整个 `volumes` 到原空路径，执行 `(cd "$HOST_ROOT" && sha256sum -c "$BACKUP/volumes.sha256")`。使用持久介质时确保写入已同步。
4. 启动同版服务。先在控制台执行“探测节点”，或调用 `POST /api/v1/hosts/{id}/probe` 并提供空对象。确认在线且所有者一致。再核对卷清单、校验每个离线备份、恢复到新卷并在受控沙箱内比对业务文件。确认后才能恢复调度。原身份丢失、异机迁移、双活、在挂载中热复制均未验证。
5. 若授权失效，后台只能核对旧操作对应的物理回执。若出现未完成的 `.deleting`、回执或磁盘不匹配，停止调度并保留证据，隔离存储。人工核对数据库操作、目录、磁盘摘要、Host 身份和原写入者，必要时从一致备份恢复。禁止手动改写纪元、清除墓碑、模拟删除成功或为未知结果补发新删除请求。

### 未完成的删除或未知回执

1. 用只读请求记录受影响卷的 `volume_id`、`storage_profile_id`、`operation_id`、版本、写入纪元、容量和最后摘要。保存操作详情与审计，不在工单中写入访问凭据。暂停受影响节点的调度，不对故障卷再次申请删除。
2. 确认最后一个 Guest、VMM 和 cgroup 均已退出。节点无法联络或归属不符时，保持隔离，不能在其他节点联机相同备份。取得排他维护窗口后，停止处理该节点的调用和 Host 服务，独立保全现有状态与数据库备份。
3. 核对 Host 上 `volumes` 下对应目录中的 `receipt.json`。目录名为租户 ID、单个 NUL 字节、卷 ID 顺序拼接后的 SHA-256 十六进制。只读比对 VolumeID、FilesystemID、Epoch、SizeMiB 和 OwnerID。磁盘应为无其他硬链接的常规文件，盘和标记均不得为符号链接。遇到不符的记录，禁止改名、删除、直接 mount 或修补回执。
4. `.deleted` 仅在标记完全匹配且磁盘已不存在时可由同一操作核销。`.deleting` 表示中途状态，不能凭目录名判断删除成功。若授权仍有效且已核对无其他写者，可用原操作的重试入口核实；权限失效后程序只读回执，不会为此自动发起一次新删除。若一直无可核实的终态，保留故障副本，按上节从最后一个已验证且覆盖整个实例的冻结点恢复，核对恢复点之后的变更和影响后才能重新开放。

## 节点失联与过期附件

挂载期满或原节点失联时，查看 `GET /api/v1/volumes/{id}` 的 `state`、`attached_sandbox_id`、`fencing_epoch` 和 `observed_mount_state`。观察状态为 `uncertain` 时，控制面保留原登记。重新附着到其他沙箱会收到 `ATTACHMENT_UNCERTAIN`。不要删除原认领记录或修改盘上的建立标识。恢复原节点的管理连接后，先探测、核对旧沙箱归属并执行受控停机。只有得到原 VMM 停止、原盘归还和句柄身份匹配的回执后，才可在平台上解除附着。节点或磁盘证据无法恢复时，保留隔离并核对独立备份。
