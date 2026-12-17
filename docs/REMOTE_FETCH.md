# 从指定远端分支打开独立副本

## 操作

先用 [Connector](CONNECTOR_USAGE.md) 或下述已授权远端导入建立 Git 项目和不可变基线。运维为每个需要访问的仓库启用下述只读策略。进入「项目 → 查看项目会话 → 恢复方式 → 从 Git 引用创建副本」。为每个 Git 挂载点填写授权分支，例如 `main` 或 `refs/heads/main`。多来源中的非 Git 项保留当前修订。新工作副本会固定来源提交。原项目的当前版本、已有工作副本、本地暂存区和未提交文件不变。

沿用 `POST /api/v1/sessions/open` 和 MCP `session_open`。单一 Git 来源在 `baseline` 中设置 `remote_ref`。多来源逐项填写 `source_refs`，每个仓库只出现一次，`source_id` 与 `repository_id` 都是当前版本的 `project_repository_id`。示例为合成标识。

```json
{
  "explicit_project_id": "project_example",
  "resume_mode": "new_from_remote_ref",
  "baseline": {
    "source_refs": [
      {"source_id":"repo_ui","repository_id":"repo_ui","remote_ref":"main"},
      {"source_id":"repo_api","repository_id":"repo_api","remote_ref":"refs/heads/release"}
    ]
  }
}
```

REST 使用 `Idempotency-Key`，MCP 使用 `idempotency_key`。第一次读取各仓库的分支后会固定项目版本、主体、授权范围和提交组。上游短时无响应可用相同参数和键重试。若快照或提交已变，`SYNC_CONFLICT` 表示应先复核来源，再使用新键。成功回执需要当前权限仍有效，同键重放不会再次访问上游。无可用远端时仍可从保存版本或检查点另开副本。

## 首次从远端导入

1. 运维启用 `0060_remote_import.sql`。创建独立的 `git` 或 `mixed` 项目。将[凭据清单](REPOSITORY_SECRETS.md)中的 `purpose` 设为 `repository_probe`，指定新的项目内仓库 ID，并在该条目加上 `"provision_for_import":true`。限定使用者和精确 HTTPS 地址。现有 Connector ID 不能被接管。启用此项不会自动连接远端。
2. 租户管理员在凭据页启用对应来源。系统仅登记仓库号，同时记录审计事件 `repository.reserve`。没有仓库内容、也尚未证明上游身份。在项目中按[仓库地址与历史](REPOSITORY_ALIASES.md)完成可信映射或验证托管方并绑定。单独获取读对象授权。服务端仍会验证凭据所属主体、当前项目编辑权和有效别名。获得探测权限不能代替对象读取授权。
3. 在下述只读清单对应仓库的条目内增加导入设置。`ref` 必须属于该条目的 `refs`，格式为 `sha1` 或 `sha256`。`mount_path` 必须安全，且不与其他来源重叠。`.` 用于单一来源。在新请求中更改既有来源的挂载点、对象格式或分支会中止导入。可另用 `session_open` 预览已授权分支。

   `"import":{"ref":"refs/heads/release","object_format":"sha1","mount_path":"."}`

4. 项目详情 → 我的私有仓库连接 → 导入远端源码。确认地址和策略后，选择「核验并导入 Git」。项目写权限、来源或独立策略缺失时不会发起导入。成功后查看当前项目版本、来源文件和导入记录。API 为 `POST /api/v1/projects/{id}/import`，头部提供当前项目版本 `If-Match` 和唯一 `Idempotency-Key`。MCP `project_import` 使用相同业务参数，并将 `project_id`、`expected_version` 和 `idempotency_key` 写入参数。

```json
{"source_type":"git_remote","project_kind":"git","repository_url":"https://git.example.invalid/team/api.git","credential_connection_id":"connection_example"}
```

5. 一次导入更新一个仓库。系统冻结分支提交，验证整个对象图、索引和文件内容后原子发布聚合修订。未改分支可复用已验证的修订。首次空仓库、拒绝授权或中断均保持原有项目状态。重试使用原用户、原 API Key 和匹配参数。若上游变化或绑定已换，先核对当前项目、策略和版本，再用新键重试。撤权后仅按现有项目权限访问此前已持久化的源码。推送授权完全独立。

## 私有部署

1. 启用迁移 `0056_repository_fetch.sql`。在所有控制面进程使用一致的配置，按 [私有来源](REPOSITORY_SECRETS.md) 和 [仓库地址](REPOSITORY_ALIASES.md) 设置允许的精确 HTTPS origin、用户的 `repository_probe` 凭据连接和有效别名。平台确认读权限和稳定身份。GitHub Cloud 每次访问前还需用探测专用凭据确认当前仓库 ID。自托管实例要求管理员维护有效的精确地址映射。
2. 独立签发仅对此仓库有读取权限的凭据。不要复用其他租户、用户、仓库、探测或推送凭据。新凭据独立保存于非 root 服务账号所有的私有目录，目录权限 `0700`，文件权限 `0600`，禁止硬链接和软链接。只把文件路径写进受同样保护的运维清单。只读挂载到服务容器，不写进镜像、项目、命令行或普通环境变量。
3. 将 `RUNISLE_REPOSITORY_FETCH_FILE` 指向该清单。以下路径仅示意部署布局。每组租户、用户、项目、仓库只登记一次，各项最多 64 个完整分支名。清单最多 512 项和 512 KiB。

```json
[
  {
    "tenant_id":"tenant_example",
    "user_id":"user_example",
    "project_id":"project_example",
    "repository_id":"repo_api",
    "credential_connection_id":"connection_example",
    "credential_version":1,
    "alias_id":"alias_example",
    "repository_url":"https://git.example.invalid/team/api.git",
    "refs":["refs/heads/release"],
    "username":"readonly",
    "token_file":"/run/private/repository-read/api",
    "expires_at":"2027-01-01T00:00:00Z"
  }
]
```

4. 配置取自服务端。每次访问重新读取文件。更换连接、密钥、别名或期限后，旧请求不可按新授权续传。撤销凭据连接或从清单移除对应条目可关闭访问。保持既有读权限时仍可使用此前明确发布的副本。未设置此配置时沿用 Connector 补充来源的流程。私有读取不会授权推送、后台轮询或切换用户选定的来源。

## 协议与边界

仅接受允许的 HTTPS 公网地址，经独立非 root 子进程、系统证书和精确路径执行 [Git Smart HTTP](https://git-scm.com/docs/gitprotocol-http) 的 `upload-pack`。禁用代理、跳转、私有地址、URL 凭据和任意 Git 命令。分支广告和对象读取受 8 秒单次 HTTP 限制，来源准备阶段合计 28 秒。仅支持既有来源对象格式对应的 SHA-1 或 SHA-256 标识。读取 [Git pack](https://git-scm.com/docs/gitformat-pack) v2 普通对象及同包已验证基对象的 REF_DELTA，不协商 thin pack 或偏移 delta。拒绝 tag 选择、按未广告的 OID 任意读取、子模块、LFS 指针及越界或敏感路径。

- 每次来源准备合计至多 64 MiB 的 pack 传输内容。展开对象和工作树分别限 192 MiB，单对象限 64 MiB，树和提交限 8 MiB。对象、关系和工作树条目合并按 50,000 项预算校验。展开增量还计入所读基对象和输出。缓存与最终恢复再次执行展开上限。
- 仅向相同授权和来源发送已验证远端提交的 `have`。未发布的本地提交不会用于协商。缺文件可从已验证缓存的 pack 生成，缺 pack 则向上游重新拉取。重试按已校验来源断点续传，不跨授权、租户或来源借用未发布数据。
- 暂存数据受租户对象配额约束。所有来源在发布前复核分支、身份、权限和到期时间。失败时不会产生半个项目版本。远端分支本身并未被平台加锁。提交组代表分别观察并复核过的提交，不能声称多个独立上游拥有共同事务。
- 未发布暂存对象约 30 分钟后进入清理。异常硬链接等错误会令对应对象延期约 5 分钟再试，服务只记录错误类型。清理不会延长读取权限。管理员应先核查磁盘和对象属主，再处理异常对象。

