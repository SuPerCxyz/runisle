# 沙箱文件传输

在运行中的沙箱详情打开“读取文件”。单个文件最大 **8 MiB**。控制台需通过 HTTPS 或 localhost 访问，以便浏览器在上传前计算 SHA-256，在保存下载文件前再次核对大小和摘要。

1. 进入目标目录，选择“上传文件”，选定本地文件并确认目标名称。新建模式遇到重名会停止。
2. 替换已有文件时先打开该文件，核实路径和摘要，在上传窗口勾选“替换已读取的文件”。提交后，Guest 只接受与上次读取完全一致的内容。版本或摘要有变化时关闭窗口，重新读取后再决定是否替换。
3. 选择目录内文件右侧的“下载”。下载产物仅对当前租户、用户、API Key 和沙箱实例开放，最长保留 15 分钟，到期后无法重新取回。下载出错时可重新请求导出，未过期的同一份文件会复用原产物。
4. 上传回执包含持久化的操作编号。需要跨会话保留修改时，按工作副本流程保存检查点。没有工作副本的独立沙箱可以通过下载保留文件。

## 权限和约束

- 所有路径均相对 `/workspace`，保持原有目录边界。拒绝父级跳转、绝对路径、Git 内部目录、常见密钥路径、符号链接、带多个硬链接的文件、设备和管道。普通读取和写入使用同样限制。
- 文件上传要求项目写权限，绑定会话时须有当前有效的会话及项目归属。已挂载工作副本须持有当前写租约，TestRun 的沙箱请从所属测试读取产物。版本检查采用 `If-Match`，文件冲突检查采用 `expected_sha256`。
- 只有通过运行时固定构建校验的 Guest 可以处理传输。Native 需要升级 Host Agent 和 Guest Agent，E2B 需要包含新版 `runisle-workspace` 的独立固定模板。普通读写和上传下载都使用受保护的 `read-safe`、`write-safe`。仅具备目录操作的旧模板仍须[创建新版固定模板并验证](DEPLOYMENT.md#构建并验证-runisle-模板)。旧模板不支持受保护的读写时返回 `UNSUPPORTED_CAPABILITY`，不得回退到旧的文件操作或覆盖旧模板的摘要。
- 上传使用现有项目对象存储，上传计划在创建后 30 分钟到期。过期后项目已验证的内容块仍遵守原有项目存储策略。下载产物使用独立私有文件并计入租户对象配额，不能用作项目同步的内容块。worker 每分钟清理过期文件，未能完成清理的文件继续占用配额。
- 普通文件内联上限为 1 MiB。MCP 工具只传递上传产物 ID、相对路径、CAS 字段及回执。对于超过 512 KiB 的下载，使用带原凭据的 HTTP 附件接口。URI 与 ID 均不会授予访问权，二进制产物不能订阅。

## HTTP 和 MCP 调用顺序

所有请求使用原调用者的 Bearer 凭据。下述写请求按步骤独立设置 `Idempotency-Key`。重试同一步骤时保持同一键及请求参数。

| 步骤 | 入口 | 行为 |
| --- | --- | --- |
| 准备 | `POST /api/v1/uploads` | 传入 `project_id` 和仅包含一个 `{sha256,size}` 的 `chunks` 数组。 |
| 传输 | `PUT /api/v1/uploads/{id}/chunks/0` | 仅在 `missing_chunks` 非空时上传二进制原文，服务端检查长度和摘要。 |
| 封存 | `POST /api/v1/uploads/{id}/complete` | 发送空对象。校验项目内容块和所有者，返回 `artifact_id`、`size_bytes`、`sha256`、`expires_at`。 |
| 写入 | `POST /api/v1/sandboxes/{id}/files/upload` 或 `sandbox_upload_file` | 请求含 `path`、`artifact_id` 和 `expected_sha256`。新建必须传 null，替换传原文件摘要。返回真实完成的 Operation。 |
| 导出 | `POST /api/v1/sandboxes/{id}/files/download` 或 `sandbox_download_file` | 传入 `path` 和可选的 `max_bytes`。超出请求值或 8 MiB 时拒绝，不生成截断产物。 |
| 取回 | `GET /api/v1/sandboxes/{id}/files/downloads/{artifact}` | 校验摘要后以附件返回字节及 `Content-Digest`。小文件也可经 `resources/read` 读取 `microvm://sandbox/{id}/exports/{artifact}`。 |

升级时先对控制面及 worker 应用 `0041_sandbox_transfers.sql`，再使用匹配的 Guest 镜像。升级前的历史上传计划可继续用于项目同步。需要写入沙箱时，重新创建带当前 API Key 归属的上传计划。默认不新增对象目录或外部存储服务。
