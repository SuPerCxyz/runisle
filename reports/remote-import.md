# 首次授权 Git 导入和单盘会话恢复

## 范围与输入

使用 [0060 读取流程](../docs/REMOTE_FETCH.md#首次从远端导入) 和 PostgreSQL 17.12。仓库、发布者、访问令牌均为每次专门创建的测试数据。HTTPS 回环服务执行 Git 自带的 `upload-pack --stateless-rpc`，只在 Go 测试二进制注入临时 TLS 信任。生产服务的公网 HTTPS 限制保持不变。未访问外部私有仓库或向任何真实仓库推送。

2026-12-12 组合执行 8 项 `go test -race`，平台包 22.711 秒，全部通过，无跳过。覆盖 Secret 撤权与轮换、旧 SHA-256 读取、SHA-1 首次导入、回滚和 Chromium 390 像素项目页。登录后首次打开导入对话框再取消时无探测和导入请求。确认后只有一条导入请求，收到 201，并从服务端读回文件清单和 README 字节。

| 场景 | 实测 |
| --- | --- |
| 实体 SHA-1 仓库 | 初次 241 字节，未改变时 0 字节，新提交 293 字节，旧版本保留。REST 和两版 MCP 同一回执不重复联网。 |
| 既有 SHA-256 仓库 | 初次 498 字节，未变及工作树补缺 0 字节，新提交 373 字节。 |
| 无基线、失败与权限 | 空库、错误目标、无独立许可、过期版本、错误连接、403、传输中撤权和分支移动均按预期拒绝，不产生可读的半成品。 |
| 绑定保护 | 已存在的 Connector 不能改挂为远端。原用户更换 API Key 后不能借原幂等键取得旧回执，撤销连接后同样拒绝，无额外网络请求。 |

## 单节点单盘 Jailer 验证

2026-12-13 在 `kvm2` 专属 Linux x86_64 主机上使用服务的 Host Agent、Firecracker、生产 Jailer 和 Guest Agent，1 个来宾并发槽、1 vCPU、192 MiB 内存。运行时校验试验源码、临时数据、对象与工作区、Host 工作目录、PostgreSQL 数据卷都在同一 XFS 设备上，`st_dev=2049`，设备号 `8:1`。控制面路由通过测试进程装配，测试 API、数据库和来宾同机。这里覆盖单盘业务路径，完整安装和备份恢复由专项部署演练验证。

1. 从全新 Git 项目导入被核准的真实 SHA-1 提交。按保存的修订开启第一个会话，在来宾使用 `git rev-parse HEAD`、`git show :README` 和读取文件摘要交叉校验。再编辑、暂存、继续编辑并保存 `saved_local` 检查点。
2. 测试来源前进一步。用 `new_from_remote_ref` 创建第二个工作区并读回最新提交和索引。第三个会话仍确认远端分支，复用相同提交。项目默认修订保持未变。
3. 关闭 HTTPS 服务并撤销连接，以 `continue_workspace` 继续原工作区。再从检查点打开新工作区。两者均还原最初的 HEAD、已暂存文件以及与索引不同的未提交内容。
4. 五个会话均返回四项就绪并保持网络禁用。每次删除都核对活动来宾与预留数归零，收尾核对宿主进程、临时容器、目录与 cgroup。客户端没有通过上传块接口重传源码，正常的文件编辑和数据库元数据请求不计入源码重传量。Git 传输字节仅计上传包协议的响应体，排除分支广告、HTTP 头和 TLS 开销。

`TestPostgresRemoteImportNativeKVM` 首轮 25.90 秒，使用[交付脚本](../scripts/test-remote-import.sh)的复测 25.89 秒。两次独立样本均为首次 233 字节，增量 298 字节，已知分支复开时 0 字节，客户端源码块上传 0 字节。样本文件与浏览器和 API 组不同。最终 PG 三项负测与相邻回归另以 `-race` 验证通过，10.007 秒。

## 复验

需要专属空白本地 PostgreSQL 和独立 Host Agent。按现有 Native Jailer 验证要求锁定 Firecracker、Jailer、内核、只读根盘和 Guest Agent，根盘需带 `/usr/bin/git` 及运行库。脚本使用已备好的测试 Host，不修改宿主或生产服务设置。对测试进程用非 root 身份，仅授权专属 Host 本地 socket。预先在受保护的环境中设置 `RUNISLE_TEST_DATABASE_URL` 指向一次性回环数据库，`RUNISLE_NATIVE_SOCKET` 指向该测试 socket，`RUNISLE_NATIVE_GUEST_AGENT_SHA256` 为对应二进制的 SHA-256。从主机实测 `RUNISLE_TEST_PG_DEVICE`，设为 `stat -Lc %d` 读取宿主上该 PG 数据目录的结果。`TMPDIR` 为同设备的私有可写目录。不要将数据库口令写入命令或日志。测试套件会新建合成租户，切勿指向共享或生产数据库。

```bash
bash scripts/test-remote-import.sh --prepare "$BUILD_DIR/import-verifier"
```

将二进制发送到专用验证机，复核上一步的 SHA-256，并确认数据库、Host 状态目录和临时数据目录的设备号相同。在项目目录执行以下命令，使用专门授权的试验账户。

```bash
RUNISLE_GIT_IMPORT_KVM=1 bash scripts/test-remote-import.sh --run "$TEST_DIR/import-verifier"
```

独立回归可在已创建的一次性本机数据库和 Chromium 环境运行。`RUNISLE_TEST_DATABASE_URL` 设置要求同上。

```bash
pnpm --dir frontend build
RUNISLE_TEST_FETCH_UI=1 go test -race -count=1 -v ./internal/platform \
  -run '^(TestRemoteImportRules|TestPostgresRemoteProvisionConnectorDenied|TestPostgresRemoteImport(FirstSync|Rollback|Console)|TestPostgresRepositoryFetchTransport)$'
```
