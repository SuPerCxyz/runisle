# 单机控制面备份及隔离恢复

**备份后发生的撤权需要重新执行。** 历史数据库能恢复旧 API Key 的哈希、租户管理员、项目授权、历史审批、运行引用及可能尚未派发的操作。确认当前授权与资源归属之前，保持外部反代关闭，禁止连接旧 worker、MCP stdio、Provider 和外部凭据。使用独占可信的 Docker 宿主机和受控运维账户，保护状态目录、清单及管理端输入输出。不要把恢复栈和旧栈同时接入同一运行节点。

一期采用[单机单盘](SINGLE_DISK.md)。备份优先保存到独立介质，核对其实际挂载后再写。单盘恢复时设置新的 `RUNISLE_DISK_ANCHOR` 和需要复验的运行时目录，核对 `check-disk` 通过才执行恢复。保留独立离线清单与原始授权依据。单盘绑定覆盖控制面部署数据，不能恢复损坏介质上唯一的副本。

## 1. 记录备份点

用原版本源码和凭据配置。先确认需要保留的工作区已保存，核对最后一个检查点、当前代次和未确认区间。停用入口，停止所有额外写入者，核实需停机的 Guest、连接和后台任务。备份期间保持维护窗口。

~~~bash
bash scripts/control-plane.sh backup ../runisle-state ../runisle-backup
~~~

脚本暂停该部署原来正在运行的 API 和 worker，拒绝其他库客户端，使用只读事务导出 PostgreSQL 快照。脚本在这份快照中校验登记的内容对象、工作区和检查点文件、Git pack 及其引用，向 `pg_dump` 传递同一快照。对象压缩包在控制面停止写入期间生成。完成或失败后，脚本尝试恢复原来运行的服务。迁移切换前需再次停写。临时捕获失败或同一检查点超过[本机恢复校验预算](../reports/workspace-storage.md)时禁止发布新备份。旧部署和已有备份保持原状。

- `backup.json` 给出 `database_snapshot_at` 和清单生成时刻 `created_at`，数据库、对象包和清单各有 SHA-256。运维人员须在独立可信档案保存该文件摘要，校验同目录摘要只能发现内容不一致。
- `checkpoint-inventory.jsonl` 是权限受限的点位清单，前两行记录范围、已登记对象数量和总字节及摘要，随后是每个工作区和检查点的 ID、项目版本、代次、文件与 Git 摘要、校验字节、最后检查点、已知未确认区间及写入者标志。清单不包含源文件及访问凭据。未知的 Guest 修改和未检查的保留期限不能由这些数值推断。
- `objects.tar` 和 `database.dump` 包含业务数据，需独立保管。可下载产物和导出仍按原有授权及有效期受限。凭据原文、宿主配置、Native 实际磁盘和内存、外部运行时及上游仓库不属于控制面恢复范围。另按[本地卷备份](LOCAL_VOLUMES.md)在确认旧写者已退出后保存、校验和恢复独立盘。

恢复点是数据库快照时刻。以事故或切换时刻减去最后可恢复的该时间估算控制面变更窗口。再按工作区检查最后确认的检查点时间和未保存代次，客体内未观测修改的损失窗口可能更长或未知。RTO 从恢复开始计至完整核对和业务获准开放，需包含实际人工审批和重新配置时间。自动检查点间隔、同一磁盘上的备份与演练耗时都不能作为 RPO 或 RTO 承诺。这里的保证仅为 `saved_local / host_local`，没有验证远程持久层或容灾副本。

## 2. 恢复到全新路径

需要原版本可用的管理员凭据，已撤销的凭据不能作为当前授权。清理部署环境变量中的外部配置，准备全新目录名和足够的暂存、解包及数据库空间。

~~~bash
bash scripts/control-plane.sh restore ../fresh ../runisle-backup 0 --isolated
bash scripts/control-plane.sh compose ../fresh ps
bash scripts/control-plane.sh review ../fresh
~~~

隔离期间 PostgreSQL 和 API 只在专用内部网络运行，不发布任何宿主机端口。API 仅监听容器自身的回环地址。worker 不启动，E2B、预览及外部探测入口不加载。新状态设置的第五行记录恢复模式，已登记单盘时另有第六行，`recovery-isolated` 在重启、`up` 以及复核失败后仍然有效。恢复中断时 `restore-pending` 阻止服务启动，请排除故障后换新目录重试。备份内容先复制到私有暂存区并校验，数据库事务恢复及迁移后按对象重新计算，比较 `restored-inventory.jsonl` 和备份清单才允许启动。旧版无清单时仍进行目标校验，无法证明与缺少的源清单逐项相同。

不带 `--isolated` 的兼容命令会立即启动 API 和 worker。仅在独立封闭、明确可以运行旧任务且所有历史授权已核实的场景使用。两个路径都禁止在错误的卷或对象目录上继续。

## 3. 逐租户复核并重施撤权

`review` 输出受限清单和 `review_sha256`。清单中存在阻止项时命令以非零退出，即便已打印摘要也不能放行。逐租户对照备份后的权威审计和凭据保管记录，核验管理员、用户、密钥、项目成员、应用和套件签发者、项目身份、仓库别名、Secret 引用和会话。执行恢复时用可信来源确认上游已撤销哪些凭据与权限。未完成的审批、操作、未确认推送、运行状态、预览、删除排程、卷附件、有效写租约或未关闭的会话需按实际资源归属核对。禁止只改本地数据库状态代替核验远端结果。

`reconcile` 读取标准输入中的私有 JSON 凭据文件。除 `whoami` 可供普通主体检查自身身份外，其他动作要求对应租户的管理员，仍由产品自身 API 做权限、版本和状态核验。示例中的变量由运维人员从当前批准的清单设置，`ADMIN_FILE` 指向受保护的管理员 JSON 文件。

~~~bash
bash scripts/control-plane.sh reconcile ../fresh whoami < "$ADMIN_FILE"
bash scripts/control-plane.sh reconcile ../fresh operation "$OPERATION_ID" < "$ADMIN_FILE"
bash scripts/control-plane.sh reconcile ../fresh cancel "$OPERATION_ID" "$OPERATION_VERSION" < "$ADMIN_FILE"
bash scripts/control-plane.sh reconcile ../fresh revoke-key "$REVOKED_KEY_ID" < "$ADMIN_FILE"
bash scripts/control-plane.sh review ../fresh
~~~

| 其他撤权动作 | 按顺序提供的参数 |
| --- | --- |
| `revoke-member` | 用户 ID、成员版本 |
| `revoke-project-member` | 项目 ID、成员 ID、当前项目版本。取自最近一次 `review` 输出的 `project` 行 |
| `revoke-identity` | 项目 ID、身份 ID、项目版本 |
| `revoke-secret` | 引用 ID、引用版本 |
| `revoke-application`、`revoke-suite` | 对应签发者 ID、版本 |
| `revoke-delete` | 项目 ID、审批 ID、预期版本 |
| `revoke-push` | 项目 ID、仓库 ID、审批 ID、预期版本 |

项目授权核对 `project_member` 行。租户成员暂停不会抹除项目角色。按撤权记录逐项目移除直接授权，保留该成员在其他项目的合法访问。每次变更后重跑 `review`，从 `project` 行读取最新版本再操作。删除中和已删除项目的历史行不再授予访问权，无法对这些历史行执行直接撤权。若要取消管理员的租户访问权，须由另一位有效管理员执行成员撤权。

~~~bash
bash scripts/control-plane.sh reconcile ../fresh revoke-project-member "$PROJECT_ID" "$MEMBER_ID" "$PROJECT_VERSION" < "$ADMIN_FILE"
bash scripts/control-plane.sh review ../fresh
~~~

如果凭据已不可用，存在无法在封闭模式处置的旧写者、权限或待核实远端副作用，继续隔离，使用经核实的原栈执行撤权和收尾后制作更晚备份。不要手改绑定、重命名标记、手动启动 worker 或强制确认释放。对上游 Secret 引用在原系统确认撤销并从凭据源移除已失效值。不得复用旧私钥、外部授权、预览票据和旧运行时身份。

## 4. 显式放行和重新启动

仅当每个租户与未决任务经人工复核且 `review` 成功时，复制**本次**输出的摘要作为 `REVIEW_SHA256`。系统无法自动知道备份之后在别处发生的撤权。摘要只能绑定本次复核的原始备份、部署身份和授权清单。确认属于部署管理账户的决策。

~~~bash
bash scripts/control-plane.sh release ../fresh --confirm-reconciled "$REVIEW_SHA256"
bash scripts/control-plane.sh up ../fresh
bash scripts/control-plane.sh compose ../fresh port api 8080
~~~

放行先停 API，重新检查本地存储和数据库身份，核对审批清单、未决项和数据库连接。任何内容变化都需重新审阅，失败后用 `up` 恢复隔离中的管理入口。成功会离线停止部署，保留 `recovery-review.log` 和来源摘要，不自动开服。显式启动前配置新批准的运行时和凭据。启动后核对动态回环端口、管理员和普通成员权限、旧凭据 401、跨租户拒绝、任务终态、检查点、保留测试产物与到期拒绝。待全部符合后才允许恢复代理和外部连接。

## 5. 正常重启和旧版状态目录

默认安装用 `up` 创建独立私有状态。维护窗口保留整个状态目录、独立 PostgreSQL 数据卷和对应部署源码。常规卸载用 `compose STATE_DIR down`，不要附带删除卷的选项。单机部署在原路径核对实际目录、设备号、inode、属主和权限、数据库卷归属与创建信息及 PostgreSQL 集群标识。新建卷上的状态路径摘要用于防止旧数据位置消失时误建新栈，不能据此认领其他卷。恢复原挂载失败时，从受保护备份恢复到新位置。目录被替换、原挂载消失或磁盘位置改变时，禁止绕过检查。单盘模式通过原 UUID、inode、策略和集群核验，允许重启后设备号变化。旧版未登记模式仍按原设备号核对。四行设置升级成功后可继续使用原模式，转为单盘时需从已验证的备份恢复到新目录。

四行设置的早期部署先以原版停写、备份、演练恢复并执行 `down` 保留数据库卷。核实原路径、私有目录、独立数据卷和数据库凭据后，使用新版 `up` 完成升级。脚本使用原数据库凭据和原对象清单做只读核验，建立存储绑定后才准许迁移，证据不足会拒绝。更早的版本没有记录目录历史或卷路径摘要。整个旧目录丢失时无法仅凭路径找回数据，切勿按新安装运行，须检查原始部署和备份。主机挂载由运维管理，启动前必须确认挂载目标已就绪。
