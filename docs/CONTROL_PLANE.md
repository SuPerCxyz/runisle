# 控制面启动与验收

开发环境使用 Go 1.26 和 `versions.lock.json` 固定的 PostgreSQL。由部署方配置持久数据库和账号，向进程提供 `RUNISLE_DATABASE_URL`。在交付压缩包中构建时可关闭 Go 的 Git 版本戳。

```bash
go build -buildvcs=false -o ./runisle ./cmd/runisle
./runisle migrate
umask 077
runisle_admin_file=$(mktemp)
./runisle init-admin local-team '本地团队' '管理员' > "$runisle_admin_file"
./runisle serve
```

`init-admin` 通过部署方持有的数据库连接初始化指定租户。凭证仅随首次成功调用返回，保存在源码目录外的临时文件。将其移交部署方的秘密管理器，并在一天的初始有效期内签发、实测可接替的管理员凭证。服务默认监听 `127.0.0.1:8080`，以 `RUNISLE_LISTEN` 修改界面地址。`RUNISLE_EXTERNAL_WORKER=1` 时另运行 `./runisle worker`。`/readyz` 检查数据库连接，`/api/v1/openapi.json` 给出当前已接通的 HTTP 操作。

本地可用 `./runisle openapi > runisle-openapi.json` 从同一路由注册表导出 OpenAPI 3.1。命令无需启动服务或提供数据库与 API Key。

HTTP 请求使用 `Authorization: Bearer <API_KEY>`。写操作携带 `Idempotency-Key`，修改以响应 ETag 作为 `If-Match`。归档接受后返回 `202`、`operation_id` 和 `Location`。通过 `Location` 查询实际归档结果，或用 `/api/v1/events` 和 `Last-Event-ID` 读取已授权事件。归档保留项目版本和身份记录。

API Key 首次签发返回 `201` 和一次性 `token`。相同请求幂等重放返回 `200`、原密钥元数据和 `replayed=true`。失去首次响应时可撤销该密钥，再使用新幂等键签发。撤销成员会同时撤销该成员现有密钥，恢复成员后需重新签发。

## 项目内容与工作区恢复

设置 `RUNISLE_OBJECT_DIR` 为运行账户可以读写的专用持久目录，权限为 `0700`。各进程重新启动时使用同一 PostgreSQL 和对象根。此存储路径提供本机保留与校验，返回 `saved_local` 和 `host_local`。

1. 建立项目，读取其 `project_revision_manifest_id` 和 ETag。将文件切分为不超过 8 MiB 的块，计算每块和整个文件的 SHA-256。
2. `POST /api/v1/uploads` 提交 `project_id` 和 `chunks` 列表，每块含 `sha256` 和 `size`。按返回的 `missing_chunks`，以原始字节 `PUT /api/v1/uploads/{upload_id}/chunks/{index}`。同项目重开上传计划时已验证的块无需重传。
3. `POST /api/v1/projects/{id}/sync` 提交 `source_type`、`name`、`mount_path`、`base_revision_id` 和 `changes`，使用 `If-Match`。每个变更是 `{path, file}` 或 `{path, delete: true}`。`file` 含 SHA-256、字节数、权限和按顺序排列的块引用；单块文件可以省略 `chunks`。保存返回的 source ID 和聚合 revision。
4. `POST /api/v1/workspaces` 提交 `project_id`、`base_revision` 和 `name`。在该工作区申请 `/lease`，用当前 `lease_id`、`fencing_epoch` 及 `expected_generation` 修改 `/files`，从 `/diff` 检查变更和删除。
5. 使用工作区 ETag 调用 `/checkpoints`，指定 `target_durability=host_local`。有活动写租约时附带相同 writer 凭据。`/restore` 从 `checkpoint_id` 创建独立副本；`/exports` 使用 `checkpoint_id` 和 `format=tar` 返回经过校验的文件归档。

导出返回 `Content-Length`、`Content-Digest` 和 `X-Workspace-Manifest-Digest`。客户端可用响应长度与 SHA-256 核验完整接收，再校验文件清单。管理员可以在 `/api/v1/tenants/{id}` 用 If-Match 设置 `object_quota_bytes`，默认 8 GiB。持久块、在途上传和预生成归档共用预算，同租户并发暂存最多 32 项。已计费损坏块的修复有单块临时预留。独立 worker 保持运行时会回收超期、未提交的上传对象并释放预留。

```bash
bash scripts/check-environment.sh
bash scripts/test-control-plane.sh
```

测试脚本使用独立 PostgreSQL 容器、回环临时端口和临时测试凭证，退出后按容器 ID 清理。当前可验证范围以 [控制面首批实测](../reports/control-plane.md) 为准。
