# 在 Web 和 Agent 下载与删除同一份沙箱产物

适用于 0077。先让 Agent 在运行中的沙箱写好结果文件，等待执行成功，显式保存需要的文件。**收到产物编号后再销毁沙箱。** 每个产物是一份独立副本，配额内完成后默认永久保存（`expires_at` 为 `null`），直到本人删除或管理员调低配额后清理；未完成保存仍在短期 TTL 内自动清理。修改原文件或销毁沙箱都不会改变副本。沙箱销毁后无法从它补存新文件。

单件产物上限为 **10 GiB**。每个账户（同一租户内的同一用户）有独立的产物配额 `artifact_quota_bytes`，默认 **10 GiB**，由管理员通过成员管理 API/UI 调整（`PATCH /api/v1/users/{id}/membership` 的可选 `artifact_quota_bytes`，范围 0 至 10 TiB）。产物不再占用租户的共享 `object_quota_bytes`；实际磁盘容量仍受限。保存前会校验该账户已完成且有效产物、未完成保存预留与新产物大小之和不超过配额。超限时返回错误码 `ARTIFACT_QUOTA_EXCEEDED`（HTTP 429），并保持已有产物不变。可用 `GET /api/v1/sandbox-artifacts/usage` 查看本人当前 `used_bytes`（有效已保存产物）、`reserved_bytes`（进行中保存预留）和 `quota_bytes`。

## 旧镜像与运行时兼容

大文件范围读取需要新封装镜像中的新版 Guest Agent（在能力探测中声明 `LargeArtifacts`）。旧镜像中的旧 Guest Agent 只支持旧的 8 MiB 全量读取：

- 小于等于 8 MiB 的文件继续可以保存、列表、读取、下载、删除。
- 大于 8 MiB 的文件在旧 Guest Agent 上会明确返回 `UNSUPPORTED_CAPABILITY` 并提示重新封装镜像，不会误报成功或截断保存。
- E2B 运行时当前未实现大文件范围读取，大于 8 MiB 的保存同样明确不支持；小文件继续沿用旧的有界路径。
- 已有旧记录（无分块清单且小于等于 8 MiB）继续支持列表、下载、读取和删除。历史未到期的 ready 产物在迁移后转为永久保存；已过期或已清理的记录不恢复。
- 升级并更换 `output-guest-agent` 摘要后，既有封装修订须通过显式 `RUNISLE_NATIVE_LEGACY_AGENT_SHA256`（旧 Guest Agent 受信摘要）和 `RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256`（支持流式输出的旧 output-guest-agent 摘要）继续被 Host 与 API/Worker 信任；未配置时只接受当前摘要。旧 r2 列入后者可保留流式执行输出，旧 r1 仅列入前者并保持 legacy preview。变量格式、部署与回退注意见[单机升级说明](V4_SINGLE_NODE.md#更换-output-guest-agent-时保留既有封装修订)。

保存由 Host 按每块 8 MiB 从 Guest 范围流式读取，Guest 仅读取请求范围并校验路径保护、单链接普通文件以及读取前后文件版本（dev/ino/size/mtime/ctime）未变化。Host 边写对象存储边累计整文件与每块 SHA-256；文件在导出中变化、读取失败、大小不一致、取消或写入失败都会清理未完成记录和对象并释放预留配额。单次 Guest 范围 RPC 有 55 秒上限；整个保存/下载请求沿用 HTTP/MCP 长操作超时并在取消时清理。

## 用浏览器下载和删除

用保存产物的同一用户登录。打开 **沙箱 → 我的产物**（`/sandboxes?view=artifacts`），按项目、沙箱编号、大小、时间及摘要认准目标。也可从对应沙箱详情查看。点 **下载**，浏览器校验大小和 SHA-256 后交给系统保存。空文件允许下载。若本地已有同名文件，请核对摘要。**删除**只允许产物所有者本人执行，释放账户产物配额；管理员不能替其他用户删除。

页面仅列本人显式保存且仍获授权的产物，不提供工作目录浏览。切换到同一租户、同一用户的其他有效 Key 或密码登录仍可取回。项目权限被收回、私有工作区不再可见、账号停用或到期后都不能继续下载或删除。其他用户即使是管理员也无法下载或删除本人的产物。下载不会改变保存期限。

## 通过 MCP 保存、分页、读取和删除

按[接入说明](V4_QUICKSTART.md#接入-mcp)连接。先用 `tools/list` 确认可见工具。以下均为 `tools/call` 的工具参数，实际编号来自本次授权调用，结果读取 `structuredContent.data`。

1. 保存人须拥有项目写权限和相应沙箱访问权。确认沙箱运行、Guest Agent 就绪，文件写入已结束。文件名取工作区相对路径的最后一段，例如 `result.txt`。不可用绝对路径、父目录跳转、链接或受保护路径。只保存本人有权分发给自己的非敏感普通文件，单件至多 10 GiB。保存不会扫描文件内容中的秘密。请勿导出凭据、个人数据、原始镜像或整个项目。

   调用 `sandbox_artifact_save`，为新保存生成唯一幂等键。

   ```json
   {"sandbox_id":"sandbox_example","path":"result.txt","idempotency_key":"save-example-01"}
   ```

   记录返回的 `artifact_id`、`size_bytes`、`sha256`、`filename` 和 `expires_at`（配额内完成的永久保存为 `null`）。只返回安全附件名，不返回源路径。附件名不符合安全规则时使用 `artifact.bin`。网络结果不明时使用原键与相同参数重试，不要反复创建副本。相同键换路径会冲突。若返回忙碌，先查询已有结果；确认原保存未成功且预留已失效后，才用新键重新保存。配额不足时先删除不需要的产物或联系管理员调整配额，错误码为 `ARTIFACT_QUOTA_EXCEEDED`。

2. 调用 `sandbox_artifact_list`。筛选项可省略，默认每页 50 项，上限 200。若 `next_cursor` 不为空，保留原筛选条件并将其作为下一页的 `cursor`。已销毁的沙箱仍可按编号筛选。

   ```json
   {"project_id":"project_example","sandbox_id":"sandbox_example","limit":20}
   ```

3. 调用 `sandbox_artifact_read`，每块最多 262144 字节，支持最大 10 GiB 产物的偏移读取。

   ```json
   {"artifact_id":"artifact_from_save","offset":0,"max_bytes":262144}
   ```

   按响应的 `offset` 顺序逐块解码 Base64 字段 `content`，只拼接解码后的字节。每块均须匹配同一产物编号、总长度和整件摘要。使用 `next_offset` 原值读取下一块，直到其为 null。空文件首块内容为空且已到末尾。服务端从已存对象随机读取涉及的 8 MiB 分块并按保存的分块清单校验；旧版小文件仍验证整件摘要。总长与 SHA-256 均一致后，再将临时文件另存为本地目标。偏移越界、授权失效、摘要不符或请求中断时，不把不完整的结果当作成品。

4. 调用 `sandbox_artifact_delete` 删除本人拥有的产物。管理员不能替其他用户删除。

   ```json
   {"artifact_id":"artifact_from_save","idempotency_key":"delete-example-01"}
   ```

   成功返回 `{"artifact_id":"...","deleted":true}`；重复使用同一幂等键和参数返回同一回执。删除事务会清理对象存储并释放账户配额；对象清理失败时回滚，产物仍保留并可重试，不会留下悬空计费。

## REST 对应操作

| 操作 | 请求 |
|---|---|
| 显式保存 | `POST /api/v1/sandboxes/{id}/artifacts`，正文 `{"path":"result.txt"}`，请求头带 `Idempotency-Key`，成功返回 201 |
| 列出本人产物 | `GET /api/v1/sandbox-artifacts`，可传 `project_id`、`sandbox_id`、`limit`、`cursor` |
| 本人配额用量 | `GET /api/v1/sandbox-artifacts/usage`，返回 `used_bytes`、`reserved_bytes`、`quota_bytes` |
| 下载 | `GET /api/v1/sandbox-artifacts/{id}/download`，流式返回二进制附件。核对 `Content-Digest` 的 SHA-256 与清单，响应禁止缓存 |
| 删除 | `DELETE /api/v1/sandbox-artifacts/{id}`，请求头带 `Idempotency-Key`，成功返回 `{"artifact_id":"...","deleted":true}` |

保存通过已授权的非控制台 API 或 MCP 执行。Web 仅允许列表、下载和本人删除，同样受登录及 CSRF 保护。未授权或已过期（旧记录）的产物不在列表中，按编号访问不可用。下载边流式输出边校验分块和整件摘要；发现损坏则中止连接，不把未验证完成的数据当作成功响应。摘要异常时停止下载。配额不足时先删除产物或联系管理员，避免反复提交。永久产物仍保护所属项目免于提前删除，必须先由所有者删除；项目删除预览会提示阻塞原因。旧版到期记录会立即拒绝访问，后台分批移除对象，清理失败保留计费并延后重试；未完成保存的 pending 行超过 TTL 后由同一清理器移除对象并释放预留配额。

已有 `sandbox_read_file` 用于运行中实例的即时读取，仍限制 8 MiB。`sandbox_download_file` 仍只签发同一凭据、同一实例代际的短期下载引用，最长 15 分钟，也保持原有 8 MiB 限制。这两种操作都不会将文件加入 **我的产物**。

## 将保存件复制到新的沙箱

已保存且本人可见（永久保存没有到期时间；旧记录须未到期）的本人产物可通过 `sandbox_upload_file` 复制到同一项目内本人有写权限的运行中沙箱。源沙箱可以已销毁。该复制路径仍受通用沙箱写入 8 MiB 限制；更大的产物请先下载再按分块上传。先用 `sandbox_artifact_list` 选中产物，核对所属项目和摘要。

```json
{"sandbox_id":"sandbox_destination","artifact_id":"guest-export_example","path":"result.txt","expected_sha256":null,"idempotency_key":"copy-result-01"}
```

请替换为实际编号。路径相对目标工作区。传 `expected_sha256=null` 仅创建新文件，同名冲突时请换路径，或确认目标旧内容后显式传旧摘要。网络结果不明时，以原键原参数核对；同人换用另一把有效 Key 重试已保存产物复制时仍按同一请求核对，不会因签发 Key 不同而重复写入或误报冲突。成功后用 `sandbox_read_file` 对比字节和 SHA-256。REST 对应 `POST /api/v1/sandboxes/{id}/files/upload`，编号在路径，幂等键在请求头。

三类引用不可混淆。短期下载链接和对应临时编号不能用于上传，休眠恢复换代后须重新取得链接。普通上传使用完成校验的上传编号，绑定签发凭据。保存件以本人有效的产物清单为准，同一人可换 Key 访问。三者均不能仅凭摘要获取。执行输出即使能[分块读取](V4_EXECUTION.md)，也不会自动保存工作区文件。
