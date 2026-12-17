# Compose 部署与离线恢复实测

2026-12-10 在本地 Linux x86_64 运行。Docker Engine 29.6.1、Compose 5.3.1、Python 3.14.4，镜像构建使用 [版本锁](../versions.lock.json) 固定的 PostgreSQL 17.12、Go 1.26.8、Node 24.18.0、pnpm 11.25.0 和 Alpine 3.24。

| 验收点 | 实测 |
| --- | --- |
| Compose 安装 | 隔离项目从空状态启动。API、独立 worker 和 PostgreSQL 运行进程均为非 root。应用角色无数据库超级用户、建库或建角色权限。API 和 PostgreSQL 健康检查通过。重复执行 up 后，原检查点及导出摘要一致。 |
| 同源与认证 | 首页、项目深链接及编译后的 JavaScript 可读取，未知 API 和缺失静态文件保留 404。REST 和 MCP 无凭证返回 401，MCP 拒绝未经授权的 Origin，认证后完成 Streamable HTTP 的 2025-11-25 协商。 |
| 管理台 | 用 Playwright 1.62.0 配套的 Chrome Headless Shell revision 1234 实测，二进制报告 151.0.7922.34。覆盖登录、项目改名版本冲突、工作副本保存与恢复、归档和手机导航。测试目标是 Compose 上的管理台。 |
| 重启 | worker 停止时创建待处理归档，API 重启后操作仍为 pending。worker 重启后归档成功，检查点及导出哈希保持一致。 |
| 新栈恢复 | 备份数据库和对象目录，恢复到另一套空项目。原 API Key 有效，另一租户仍返回 404，备份后的新增项目不出现在恢复节点。核对原操作、项目、检查点、导出 manifest 摘要、tar 摘要和解包后的文件字节。 |
| 损坏备份 | 修改对象归档后触发 SHA-256 拒绝，恢复目标目录未创建。 |

复现命令为 **python3 scripts/test-deployment.py**。安装锁定版浏览器后，加 **--browser** 复测管理台。本机完整复跑退出码为 0，其中管理台用例 1 条通过。随后核对两套临时 Compose 容器、网络、数据库卷、应用镜像和临时凭据均已移除。 [部署操作](../docs/DEPLOYMENT.md)

初次运行发现测试脚本的归档传参和重启期间瞬时网络重置问题，修正后复跑。远程 TLS 反向代理提供配置样例，生产证书和链路、真实 E2B、跨节点复制和高可用尚未执行本轮实测。管理员 API 密钥正文通过独立凭据存储保留，数据库备份保存验证所需的哈希。

## 恢复失败隔离复验

在包含测试矩阵迁移和 Runtime 部署接线的版本上，`bash -n scripts/control-plane.sh` 与 `python3 scripts/test-deployment.py` 均退出 `0`。原备份在新栈恢复后仍保留完整摘要，源栈能继续导出原检查点字节。修改备份源文件后，已核验的私有暂存副本仍保持原摘要；损坏副本单独恢复时在创建目标前拒绝。伪造一个摘要一致但内容损坏的数据库归档时，`pg_restore` 失败，目标仅运行数据库，两个启动入口均被 `restore-pending` 拒绝。已核对本轮三个临时栈、数据库卷、网络、应用镜像标签及测试目录均已清理。本轮覆盖恢复流程，浏览器证据沿用上表的独立测试。

## TLS 和管理台联合复验

2026-12-11，在包含迁移 `0001`–`0019` 和 Native Git 物化的主目录运行 `python3 scripts/test-deployment.py --browser --tls`，退出 `0`。锁定 Nginx 使用临时受信证书提供 HTTPS，验证 SPA 深链接、认证 REST、跨租户拒绝、允许与拒绝的 MCP Origin。真实 Chromium 通过七条用例，包含业务会话、并行任务、版本知识、配额审计、环境绑定和受阻矩阵。需专用 Embed 的用例在该 Compose 栈跳过，独立实测见 E2B 报告。还验证了 worker/API 重启续办、两个空栈的恢复和损坏归档拒绝。 [E2B 实机报告](e2b-runtime.md)

前一轮 TLS 握手和请求检查通过，浏览器用旧的选择器识别复合标签时超时。复验按可访问的 combobox 名称定位测试目标和固定来源，确认矩阵启动后返回 `blocked` 且必测组合通过数为 0。

### 对迁移 `0023` 基线的复验

`python3 scripts/test-deployment.py --browser --tls` 退出 `0`。受信任 TLS 连通后验证 SPA 深链接、REST 租户隔离和 MCP Origin。Chromium 用时 21.1 秒，9 项通过。新增验收覆盖远程浏览器 Provider 空态和授权主体的 MCP 工具目录及合同读取。需要 Embed 的 2 项在 Compose 栈跳过，随后在独立 Embed 上联合执行并通过。 [管理台用例](../frontend/tests/management-console.spec.ts) · [Embed 实测](e2b-runtime.md#管理台生命周期实测)

实际卸下并重新安装 Compose 容器和网络后，原 PostgreSQL 数据及检查点字节一致。另建空栈从备份恢复权限、数据库和对象，校验导出字节。损坏数据库备份仍被 `restore-pending` 拦截，原部署及原归档摘要一致。Native 的生产 Jailer 启动与重启回收在 `kvm2` 单独通过。 [Jailer 实测](native-runtime.md#jailer-专用-host-启动与恢复)

同日新增运维指标检查并复跑同一命令，退出 `0`，Chromium 9 项在 20.4 秒内通过。暂停 worker 后提交归档，所属租户的 `pending` 指标增加 1。另一租户读到空样本，未认证请求返回 401。API 和 worker 重启后，接口、归档状态、检查点字节和 `succeeded` 指标一致。 [运维手册](../docs/OPERATIONS.md)

### v3 版本间升级与回退

从已核验的 `0023` 源码 ZIP 解压后启动旧栈，写入工作区与检查点并生成备份。用 `python3 scripts/test-deployment.py --upgrade-from OLD_V3_SOURCE` 将备份恢复到 `0024` 的空栈，确认新迁移、API Key、项目 ID、旧 MCP 握手和导出字节。再由 `0023` 源码在独立卷恢复原备份，确认旧迁移集合和原摘要。命令退出 `0`，三套临时栈清理完成。真实 v2 仍需可用的旧部署或备份。 [命令说明](../docs/DEPLOYMENT.md#离线备份与恢复演练)

## 2026-12-12 从组合源码包重建

从含迁移 `0031`、浏览器分片、已归档 Profile 保护和显式锁定计划的 ZIP 解压，运行 `sha256sum --quiet -c DELIVERY_SHA256SUMS`，随后使用 Docker 29.6.1、Compose 5.3.1 运行 `python3 scripts/test-deployment.py --browser --tls`，退出 0。本轮验证用的源码包 SHA-256 为 `76f0da5ca57b348db12533517dfa12b6ffa129ad1d7a80c2185fc0dc2af308b7`。

- 空栈分别启动非 root API、worker 和 PostgreSQL，校验 HTTPS 证书、REST 租户隔离、SPA 深链接以及 MCP Origin。
- 管理台经实际 Compose HTTP 入口运行 15 个 Chromium 用例，10 个通过，5 个依赖专用 Runtime 的用例在此部署跳过。
- 停机备份在独立状态目录恢复，验证原 API Key、项目、工作区、检查点摘要和实际文件字节。损坏的数据库归档触发 `pg_restore` 失败，留下 `restore-pending`，API/worker 启动被拒。原备份和原检查点仍可核对。 [部署复验命令](../scripts/test-deployment.py)

### 镜像目录和身份绑定合入后的重建

含可信项目身份、三类制品登记和 JUnit/HTML 的源码包 `67cacf047fe1e538f957230398ad6344a5b19dc712711f5ae9e72991381a8bab` 也在独立空栈执行了上述部署命令。包内 451 个文件的 SHA-256 通过，前端按锁文件离线安装。HTTPS、租户隔离、MCP Origin、API 重启后的操作续办和停机备份异栈恢复通过；复核了恢复后检查点的确切字节。Chromium 11 项通过，6 项依赖单独的 Runtime 或报告环境而跳过。损坏的备份被拒，原备份可继续用于恢复。

### 跨节点恢复

开发机生成的 `0026` 备份已实际传输并恢复到 `kvm2` 的独立 Rocky Linux 10.3 来宾。实际核对传输摘要、租户访问、固定项目版本、工作区字节、备份后记录缺席和恢复后可写。 [跨节点报告](rocky-cross-node.md)

### 0033 工作区所有权升级后的源码重建

2026-12-12，首次从含 `0033` 的源码包重建时，会话恢复表单在选项含较长项目名时超出手机视口。浏览器在 390 px 视口记录到页面宽度 462 px。项目选择控件的网格列宽现按可用空间计算，原会话重绑定回归固定使用长项目名。

修复后的复验包 SHA-256 为 `59acb28fb49f08f42d63a671353159552a955a2c2ef944a8322d90f91b20f2ec`。验明 474 个文件后，在解压目录离线安装锁定的前端依赖并运行 `python3 scripts/test-deployment.py --browser --tls`，退出 0。Chromium 13 项通过，7 项需要外部运行环境或具体报告而跳过。REST 租户隔离、HTTPS 和 MCP Origin 通过。API 与 worker 重启后原操作和检查点仍可读，卸载重装后数据仍在，独立空栈从备份恢复了原权限和相同文件字节。损坏的归档在写入目标前被拒，数据库恢复失败时 API 和 worker 保持停止。该包摘要仅指本次部署演练的输入。

## 0040 独立源码包复验

2026-12-12，使用从 ZIP 独立解压的目录，先验证每个文件的 `DELIVERY_SHA256SUMS`。本轮测试包 SHA-256 为 `380cbafeb1b73b3334ee8dc105865916a00256d588c78a6d827e475064edd922`，旧版 0037 包为 `5b87e342c2f35a4e7ebadd1deace71dc9cee90b1348d0e16a56bf2f296f97057`。归档交付包补录验收证据，哈希以目录中的旁路校验文件为准。

| 入口 | 结果 |
| --- | --- |
| `python3 scripts/test-deployment.py --tls` | 退出 0。临时可信 TLS、SPA、REST 租户隔离与 MCP Origin 通过。API 和独立 worker 重启后确认操作、租户指标及检查点。移除并重装服务后读取同一检查点。对新实例恢复数据库和文件并验证内容与访问控制。损坏备份在创建目标前被拒绝。数据库恢复失败阻止服务启动，源备份和源检查点摘要未变。 |
| `python3 scripts/test-deployment.py --upgrade-from "$OLD_V3_SOURCE"` | 退出 0。旧版 0037 的独立源码副本先创建项目、带数据的检查点和独立备份。用新版恢复后新增 `0039_sandbox_network.sql` 和 `0040_test_matrix_quotas.sql`，检查 legacy MCP、原项目和归档。旧版仍可使用升级前备份恢复到第三个隔离实例，授权和归档字节保持不变。 |
| `bash scripts/test-control-plane.sh` | 退出 0。12 个包中 130 项顶层用例通过，6 个需独立 E2B 或 KVM 的用例跳过。使用 GeckoDriver 与 Firefox 162.0。迁移重放及 `go vet ./...` 通过。 |

本轮未启用整套浏览器 UI 回归。定向实机与浏览器证据见[启停](sandbox-power.md)、[预览](guest-preview.md)和[矩阵预算](matrix-preflight.md)。升级前必须先用原 worker 等在途 TestRun 和子操作收尾。回滚演练从升级前备份恢复，未将新版本部署后的写入反向迁移。

## 0041 从两个已交付版本升级

2026-12-12 在隔离目录解包 0041，验证包内 602 个文件和含 187 个操作的 OpenAPI 3.1.0。以下各项独立执行，退出码均为 0。执行后交付包仅更新本报告、总验收记录及两者的清单摘要。

| 命令 | 实测 |
| --- | --- |
| `python3 scripts/test-deployment.py --tls` | 验证 TLS、SPA、REST 租户隔离、MCP Origin、API 和 worker 重启、移除后重装、数据库和文件恢复。创建、重装和恢复后逐次检查本地存储引用、检查点清单摘要和实际对象字节。损坏备份在创建目标目录之前被拒，数据库恢复失败时服务未启动。 |
| `python3 scripts/test-deployment.py --upgrade-from "$SOURCE_0037"` | 使用交付的 0037 独立源码建立旧库和数据，备份后在单独实例新增 `0039_sandbox_network.sql`、`0040_test_matrix_quotas.sql`、`0041_sandbox_transfers.sql`。 |
| `python3 scripts/test-deployment.py --upgrade-from "$SOURCE_0040"` | 以交付的 0040 独立源码重复升级流程。只新增 `0041_sandbox_transfers.sql`。 |
| `bash scripts/test-control-plane.sh` | 139 项顶层测试通过，6 项依赖专用 E2B 或 KVM 环境而跳过。实际接入 GeckoDriver 0.37.1 和 Firefox 162.0。 |

两次升级均使用各自旧版生成的数据库和对象备份，检查旧版 MCP、原项目、归档字节和新版的本机恢复验证。各自再用旧版程序从升级前备份恢复，验证旧运行环境和检查点内容。没有对旧库执行降级 SQL，也未验证保留升级后新增写入的回退。跨过 0040 时仍要等原 worker 完成所有在途矩阵执行。本轮未启用全量浏览器 UI 测试。

## 0045 从已交付的 0041 升级与回退

2026-12-12，使用独立解压的受测源码包 `bfcf543480b1f434e13d7e8d99db0a9cce7af7137c5e547d73822724754f44d7`，OpenAPI SHA-256 为 `e840e433d783b886d67f4fef772b266c93338cbbf462be9a965d044997b9d509`。补入本节及组合验收记录后，仅重新生成包内校验清单和 ZIP 旁路校验。测试仅使用临时 Compose 项目、隔离数据目录、回环端口及临时证书。

| 入口 | 观察结果 |
| --- | --- |
| `bash scripts/test-control-plane.sh` | 退出 0。双次迁移、12 个 Go 包、150 个顶层用例通过、8 个环境专用用例跳过，随后 go vet 通过。配置 `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver` 与 `RUNISLE_TEST_FIREFOX_VERSION=162.0`。 |
| `python3 scripts/test-deployment.py --tls` | 退出 0。冷启动、TLS、REST 租户隔离、SPA 深链接、MCP Origin、API 和独立 worker 重启、租户运维指标、备份和新目录恢复均通过。核对稳定存储引用、清单、访问策略和检查点字节。篡改备份被拒，故障注入造成的数据库恢复失败阻止后续服务启动，原备份和源检查点摘要未改变。 |
| `python3 scripts/test-deployment.py --upgrade-from "$SOURCE_0041"` | 退出 0。使用交付的 0041 源码包 `c0faf9a0b8c146b4a02f9ef26207ffc400d642fd9ac1c9d438bee7f4d31c0939` 建立旧部署并备份。升级后新增 `0042_local_volumes.sql`、`0043_image_builds.sql`、`0045_project_deletion.sql`。旧版 MCP 通过，使用原版程序和原备份在独立数据目录回退，核对旧运行环境和检查点实际字节。 |

回退未执行降级 SQL，不覆盖升级后已写入的新数据。以上控制面备份仅含数据库及对象目录。独立 Native Host 的[工作盘和卷恢复](local-volumes.md)单独实测。此次 Compose 未启用整套浏览器 UI 测试。

## 0049 从 0045 升级与回退

2026-12-12，在干净目录解压组合源码包 `ae8a4f387a9483dbfdb4f354c99da48bb408aa83cd08257523b7a4a756281f91`。已校验 698 个清单文件和 OpenAPI 3.1.0 的 230 个实际操作。OpenAPI SHA-256 为 `aa84390578812b8c7fc00f8b28f0384c2f665abb931954544dd3f6d6b0665abe`。测试后增加本节和总报告记录，重新生成清单、ZIP 和旁路校验。

| 入口 | 实际验证结果 |
| --- | --- |
| `python3 scripts/test-deployment.py --tls` | 53 秒，退出 0。新建隔离 Compose 状态，验证临时证书、HTTPS、跨租户访问拒绝、SPA 深链接与 MCP Origin。API 和独立 worker 重启后操作及已确认检查点保留。重装、备份、恢复到新目录后核对清单、归档字节、存储引用、归档项目及跨租户 404。备份后的新项目没有出现在恢复目标。篡改对象包被拒绝，具有合法摘要的无效 PostgreSQL 归档触发恢复失败，`restore-pending` 阻止服务启动。 |
| `python3 scripts/test-deployment.py --upgrade-from "$SOURCE_0045"` | 24 秒，退出 0。以已交付的 0045 ZIP `08abd770b5cf6b083c4123e4279efc2564b19b6cc1d87b4856e28fd738a4ba41` 复核 650 个文件，建立旧库备份。从同一备份在独立环境添加 `0046_repository_secret_refs.sql`、`0047_repository_push.sql`、`0048_repository_aliases.sql` 与 `0049_checkpoint_recovery.sql`。检查旧 MCP、原账号和归档。另起 0045 运行环境还原旧备份，回退后的检查点字节一致，未执行降级 SQL。 |
| `bash scripts/test-control-plane.sh` | 255 秒，退出 0。重复迁移、Go 测试与 vet 通过。共 12 个包、171 个顶层测试通过，9 个跳过。设置 `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver` 和 `RUNISLE_TEST_FIREFOX_VERSION=162.0`，真实 Firefox 产品流 9.01 秒，驱动测试 5.68 秒。 |

数据库演练使用两个临时租户的管理员，工作区内容为经上传和写租约发布的普通文件 `fixture.txt`。本次没有恢复普通成员的私有项目、本地 Git、受保留的测试产物、内容拒绝标记，也未配置 Native Host 或卷。独立 Host 工作盘、卷备份与墓碑不包含在控制面备份内，另见[卷验收](local-volumes.md)。本次未运行整套浏览器 E2E。

9 个环境专用跳过项分别为 4 个真实 E2B 或镜像构建环境、3 个专用 KVM 环境、外部文件属主验证和专用 Git 推送控制台。各自的独立验收见[自动保存](automatic-checkpoint.md)、[镜像构建](image-builds.md)、[Native 运行时](native-runtime.md)、[单机存储](workspace-storage.md)和[仓库推送](repository-push.md)。

## 0053 从 0049 升级与回退

2026-12-12，在独立新目录解压测试包，先校验 ZIP 和内部 745 份源文件、文档及证据。测试包 SHA-256 为 `a5335adc516eeac2fce92f77e1c5f092b95ff99c642bb5a4a0623c5837fc290b`，OpenAPI 3.1.0 共 236 个实际操作，摘要为 `d1dc3de602fae7957d6f3b87c5588961e0e83cab2bb0e2709b82dd0f2226925e`。发布归档的旁路摘要覆盖新增的两份验收记录和更新后的内部校验清单。

| 入口 | 实际验证结果 |
| --- | --- |
| `python3 scripts/test-deployment.py --tls` | 52 秒，退出 0。新建临时 PostgreSQL 和独立 API、worker，信任隔离测试证书后访问 HTTPS。控制台路由、REST 租户隔离、MCP Origin、服务重启和待处理任务恢复通过。移除容器后重新安装保留数据。离线备份恢复到新目录后核对清单、对象、归档内容和稳定存储引用。校验失败的输入未创建目标，另一次在校验正确的归档中注入数据库恢复错误，API 和 worker 未启动，源文件与备份摘要保持。 |
| `python3 scripts/test-deployment.py --upgrade-from "$SOURCE_0049"` | 24 秒，退出 0。以独立解压且校验过的 0049 交付包 `64a4237d7160067651e7584dd98dacab0c77226ce36b4cedd9051bfe89f12409` 为旧源码。升级恢复数据库时应用 0050 Connector 身份、0051 签发者和 0052 终端迁移。0053 调度逻辑没有新迁移。核验旧版 MCP，再从保留的升级前备份和原 0049 运行文件恢复到另一个新目录，旧迁移清单及文件字节一致。 |
| `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver RUNISLE_TEST_FIREFOX_VERSION=162.0 bash scripts/test-control-plane.sh` | 273 秒，退出 0。双次迁移、13 个 Go 包、186 个顶层测试和 go vet 通过。Linux Firefox 162.0 和 geckodriver 0.37.1，产品入口 `TestPostgresLiveWebDriverProduct` 8.19 秒，`TestLiveGeckoDriver` 6.86 秒，含取消和清理会话。 |

本次控制面命令跳过 9 个依赖专属环境的用例。包括四个 E2B 或镜像构建环境用例、三个 KVM 用例、跨属主对象检查和专门开启的仓库推送浏览器用例。另行实机记录见[终端](e2b-terminal.md)、[镜像构建](image-builds.md)、[双节点](native-two-hosts.md)、[本地卷](local-volumes.md)和[仓库推送](repository-push.md)。本次没有启动全量浏览器测试。

这组部署演练的账号为两个临时租户管理员，上传普通文件 `fixture.txt`。验证归档项目、异租户拒绝和备份后新建项目未进入恢复点。普通成员私有项目、Git 对象和测试产物留待专门恢复演练。真实 v2 迁移、独立 Host 磁盘和外部存储容灾不在这组实测范围。

## 0057 单机恢复和原目录升级

2026-12-12，独立目录解压的测试包 SHA-256 为 `e03e4d97fcee30d90ed633c0c5cebda75d9f56e85aa9d5b5b550e836c32de082`。校验包内 790 份源码、文档与证据，OpenAPI 3.1.0 包含 242 个操作。发布包与测试包只相差本记录、总验收记录及内部文件校验清单。两个包的 OpenAPI 和 132 项 MCP 工具合同相同。

| 实测入口 | 结果 |
| --- | --- |
| `python3 -B scripts/test-deployment.py --upgrade-from <0053解压副本>` | 61 秒，退出 0。0053 备份应用 0055 和 0056 迁移，验证兼容 MCP、检查点和原版回退。另用旧版原目录登记数据库和对象目录身份并重启，未提示重建旧数据库卷。旧格式备份缺少源库存，仅核验本地字节。 |
| `python3 -B scripts/test-deployment.py --business-data` | 55 秒，退出 0。备份耗时 1.97 秒，受限恢复和检查耗时 34.61 秒。快照的 8 条检查点记录摘要为 `1f3d952701c2c401f3a6e5c457600fe148fb1d471b8af32593f476fd0effa96d`。恢复保留的两份产物，拒绝一份逾期产物及跨租户访问，重施备份后撤销的授权。详见[恢复证据与适用范围](business-recovery.md)。 |
| `python3 -B scripts/test-deployment.py --tls` | 41 秒，退出 0。HTTPS、控制台路由、MCP Origin、重启及备份恢复通过。对象目录被替换或缺失、原数据库卷丢失、归档损坏和数据库恢复失败均阻止启动。 |
| `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver RUNISLE_TEST_FIREFOX_VERSION=162.0 bash scripts/test-control-plane.sh` | 285 秒，退出 0。两次迁移、13 个 Go 包、202 个顶层用例和 go vet 通过。产品 WebDriver 8.40 秒，独立驱动验证 4.76 秒。 |

控制面命令另有 11 个专属环境用例跳过，分别是业务恢复矩阵、4 个 E2B 或构建用例、异属主文件检查、2 个仓库浏览器用例及 3 个 KVM 用例。业务恢复矩阵由上表的独立命令执行。仓库浏览器证据见[受控读取](remote-fetch.md)和[推送](repository-push.md)。本轮未执行全量浏览器测试。演练仅涉及隔离的本机 v3 部署，未验证 v2 直接升级、远端存储故障或 Native 挂载盘随控制面备份恢复。

## 0060 独立源码复验

2026-12-14 在专用临时目录中依次执行下表命令。时间按上海时区记录。测试机为 Linux x86_64，Docker 29.6.1、Compose 5.3.1、Python 3.14.4、PostgreSQL 17.12。使用本地回环端口、合成租户、短期凭据和独立的 PostgreSQL 卷。各轮结束时比对 Compose 容器、网络、卷和应用镜像标签清单，检查本轮资源已回收。

### 受测版本和边界

- 单盘安装的独立源码包 SHA-256 为 `b37841d7262ac175123650da22f7f831cf7cfb1dfb662e5083c8081efad24b07`。对应离线镜像构建输入摘要为 `722c4d831b63999c3e20e3255cd46f61140058ecbc5d21c0d079e21429f44bf4`。检查了源与恢复站、旧安装登记和原卷保留，具体失效条件见[单盘安装复验](single-disk.md)。
- 修改归档时间生成方法后，复验包 SHA-256 为 `ee14a64bc3269c1fbcf7bdb38865d028e00bd7f05109e0e68afcb8412e8b00c2`。与首次受测包相比，文件字节仅改变打包脚本和内部清单，Compose、界面、API、Worker、迁移、脚本使用的镜像及其构建输入保持一致。后续升级、回退、业务恢复、TLS 和控制面均在该包独立解压后执行。正式交付的外层摘要请核对同目录校验文件，报告更新会改变源码 ZIP 的摘要。
- 测试用旧版源码来自 0057 包 `df6c1838cb30b81aba83992cbf99dd44a6be4a3c9ecb5b06142da01d023259a4` 和 0053 包 `7d99db10ba9163aedb38f6a19f6bfd954a5075176ab611bb7dc4db39e98b8458`。均检查完整的内部清单。下表的旧目录是另行解压的源码副本。未在既有部署上执行迁移，没有接触用户数据。
- [版本锁](../versions.lock.json) SHA-256 为 `52323de565ac83652906c73b5726dd1b2430cfb021d85908382120a0344ad31c`，[Native systemd 单元](../deploy/runisle-native-host.service)为 `6342f7b1b51f95fe1c68c459a77ddd89ccfe0efe94bd1e84091c36abd072ef61`。两份文件在源码包内的权限均为 0644。这里的独立部署检查只启动 Compose。Native 生产 Jailer 的[双任务](native-agent-git.md)及[独立进程与快照](native-power-jailer.md)均有专门实测，[专用 Rocky 10.3](native-systemd.md)已独立验证服务安装、重启及卸载。宿主整机开机顺序仍须另行验证。

### 构建缓存故障与复核

00:49:44 至 00:49:58 的第一次 0057 升级演练退出 1。旧包在构建时引用了 0060 才有的 `objectAccess`。独立导出 BuildKit 的 COPY 结果后，发现 `internal/platform` 下的 `git_verify.go`、`workspace_git.go` 和 `workspace_git_export.go` 被复用。两个版本对应路径、长度和 1980 年固定时间戳相同，实际 SHA-256 不同。再次切换至 0053 也观测到一处复用。未清理宿主的共享构建缓存。

[打包脚本](../scripts/package-source.py)按每项内容确定 1982 至 2023 年间的偶数秒时间戳，保留可复现性。跨版本部署仍须逐文件核对字节。旧包按[构建输入检查](../docs/DEPLOYMENT.md#离线源码包与-docker-构建输入)在独立目录解压，原包保持不变。修正后按 0060、0057、0060、0053、0057、0060 依次导出实际 COPY 内容，核验 611、587、611、559、587、611 个文件，均吻合。归档时间仅用于降低缓存混淆风险，不代替内容哈希或备份时间。

### 实测入口和结果

| 时间与耗时 | 命令 | 结果 |
| --- | --- | --- |
| 00:47:10，80 秒 | `RUNISLE_DISK_ANCHOR=/ bash scripts/check-environment.sh --single-disk <新目录>` 和 `python3 -B scripts/test-single-disk.py --isolated-host` | 已配置独立受信离线清单。预检不新建目录，三套独立控制面核验磁盘、容量和 inode，验证异盘、目录或卷替换时拒绝重建。 |
| 00:48:39，60 秒。00:57:16，42 秒 | `python3 -B scripts/test-deployment.py --tls` | 两份解压包均通过。验证受信 HTTPS、MCP Origin、独立 Worker 重启续办、管理面隔离、备份恢复、损坏输入与数据根缺失拒绝。 |
| 00:52:58，79 秒 | `python3 -B scripts/test-deployment.py --upgrade-from <0057源码目录> --check-disk-upgrade` | 应用 0060。五行旧配置和已有卷标签允许登记单盘。重启后集群和检查点保持不变。旧 MCP、迁移与旧版回退均通过。 |
| 00:54:23，94 秒 | `python3 -B scripts/test-deployment.py --upgrade-from <0053源码目录> --check-disk-upgrade` | 应用 0055、0056、0060。四行配置旧卷没有可追溯路径标签，原地登记被拒，正常升级和旧版回退通过。升级后重新备份，在单独的空目录、另一套数据库卷和对象目录隔离恢复。审批前无 Worker 和发布端口。复核、放行并显式启动后，原实例和恢复实例的检查点字节均符合预期。 |
| 00:56:02，64 秒 | `python3 -B scripts/test-deployment.py --business-data` | 备份用时 2.07 秒，恢复与自动复核用时 35.96 秒。Git 第 0 代、非 Git 第 1 代 40 字节检查点与第 2 代 51 字节草稿分别核对。两份保留图片可读，过期和异租户读取被拒，备份后的账号与项目撤权在放行前重施。缺块或等长损坏均阻止备份发布。 |
| 00:58:03，305 秒 | `RUNISLE_TEST_GECKODRIVER=/snap/bin/geckodriver RUNISLE_TEST_FIREFOX_VERSION=162.0 bash scripts/test-control-plane.sh` | 两次迁移、18 个包、224 个顶层用例和 go vet 通过。Firefox 162.0 的产品用例 9.66 秒，独立驱动 4.25 秒。17 个环境专用用例跳过。本轮脚本退出 0，随后的独立资源清点发现一个残留测试卷，处置见下文。 |

上述控制面命令中的跳过项为 1 个业务恢复、5 个 Embed 或镜像构建、1 个异属主文件目录、3 个仓库控制台、6 个 KVM 以及 1 个混合来源同步用例。它们的前提条件与本机 PostgreSQL 回归不同，不计入 224 项。可分别核查[业务数据](business-recovery.md)、[单机 E2B](e2b-single-node.md)、[E2B 模板更新](e2b-alias.md)、[构建器](image-builds.md)、[本机对象](object-storage.md)、[受控读取](remote-fetch.md)、[首次导入](remote-import.md)、[推送](repository-push.md)、[Native](native-runtime.md)、[并行任务](native-agent-git.md)、[快照](native-power-jailer.md)和[混合来源](mixed-sync.md)实测范围。

单盘安装与 0053 升级后的独立恢复均读回 SHA-256 为 `78ac110e1097b992f33defbf0bcdeb73eea5ebacd3a4318afee968b7c6582dc8` 的同一测试归档。升级后的源库存 SHA-256 为 `53007d96d432553284f489c2d84c449c34f0bf440fca66a5d82d06682967809c`。最早的历史备份缺少源库存，只能比较已保留字节。本轮业务恢复的十行清单 SHA-256 为 `315fbf5bc096fbd0d6e120a86cbe05f9d11f63f820f9b2b7c16f6cc6c3839dca`。耗时仅反映该合成数据集。未上传的来宾写入、独立 Native 原盘、整盘损毁、真实 v2 迁移和生产外部服务均不在该备份演练内。

### 测试清理与解压权限

控制面命令使用 `docker run --rm` 启动临时 PostgreSQL。脚本直接调用 `docker rm -f` 后容器已消失，核对 Docker 事件、容器完整 ID、匿名卷创建时间、卸载记录和引用清单发现临时 PGDATA 卷仍在。只回收已确认是该轮独占的卷，复核 35 个 Compose 容器、16 个网络、272 个卷和项目镜像标签均与原清单一致。未执行全局清理。

修正范围限于控制面和控制台的测试脚本。它们通过[专用清理函数](../scripts/test-postgres-cleanup.sh)校验完整容器 ID、自动移除标记和唯一 PGDATA 挂载，等待正常停机并检查该容器与卷均已消失。01:05:01 至 01:05:07 依次执行两个入口的建库和退出分支，每个入口各运行一次正常退出和一次 SIGTERM。四次建表查询均读到 42，退出码分别保留 0 和 143，回收后清单均相同。没有以本轮分支测试代替控制台端到端验证。进程被强制杀死或 Docker 服务失联时仍须依据事件和完整 ID 人工核查，不能直接按卷名批量删除。

01:05:26 至 01:05:28 逐段执行[部署手册](../docs/DEPLOYMENT.md#离线源码包与-docker-构建输入)的解压与 COPY 检查。0053、0057、0060 复验包分别核对 746、791、858 个文件的字节与解压权限，包含执行位。三个构建目录实际 COPY 的 559、587、611 份文件内容、路径与权限分别与源码吻合。

### 0060 清理修正后的验证

独立源码测试包的 SHA-256 为 `0e7488688920ae8c7a2af3441ea184ac03ed7c451a576c821f42b2c7ae20e32f`。与前次 0060 复验包相比，除文档和内部清单外，仅更改 `scripts/test-control-plane.sh`、`scripts/test-console.sh`，新增 `scripts/test-postgres-cleanup.sh`。生产 Compose、二进制输入和 PostgreSQL 迁移字节相同。转盘、恢复、HTTPS 及 COPY 使用上文相同输入的结果。

12 月 14 日 01:12:29 至 01:13:38 在独立解压目录用本地缓存离线安装锁定版前端依赖。类型检查、构建、项目授权和远端导入的定向 Chromium 测试均通过。每项结束后已检查匿名卷和容器。具体版本与子进程摘要见[定向浏览器结果](acceptance.md)。

01:13:44 至 01:18:48 在另一份干净展开目录再次执行上表的 `bash scripts/test-control-plane.sh`，启用同一 GeckoDriver 与 Firefox 162.0。用时 304 秒，退出 0。冷迁移、第二次迁移和 go vet 均通过。18 个 Go 包中的顶层测试共 224 个通过，17 个按上文所列前提跳过，0 个失败。`TestPostgresLiveWebDriverProduct` 用时 8.01 秒，`TestLiveGeckoDriver` 用时 5.34 秒。脚本自行回收容器及专属 PGDATA，01:18:55 再次核对容器、网络、卷及本项目镜像标签，清单与原来完全一致。脚本退出后，内部文件摘要均保持不变。

该包只验证列明的测试路径。独立的 [PE-036 负例](native-test-run.md#0060-跳转约束未通过)未通过。浏览器升级后的运行器、其他 Connector 或生命周期增量没有混入这次部署。
