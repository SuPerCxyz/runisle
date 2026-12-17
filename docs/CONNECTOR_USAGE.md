# 本地 Connector

在 Linux 用户电脑上从项目源码编译。Connector 读取每次命令明确指定的目录。

```bash
go build -buildvcs=false -o runisle-connector ./cmd/runisle-connector
./runisle-connector inspect --root /path/to/project
```

`inspect` 在 stdout 输出 JSON，列出实际采集的路径、权限、校验值和排除理由。文件内容留在本机。默认排除 Git 管理目录、常见缓存及常见凭证文件。可以重复指定 `--exclude <相对路径>`。`--include <相对路径>` 可选入缓存或 Git 忽略规则内的所需文件。仓库元数据和凭证规则始终生效。预览中的路径和摘要属于项目元数据，按项目权限保存。

## 同步普通目录

在控制台创建目录项目，记录项目 ID。从本地凭据存储配置 `RUNISLE_CONNECTOR_API_KEY`，将 `RUNISLE_CONNECTOR_API_URL` 设置为服务的 HTTPS origin。直连本机时默认使用 `http://127.0.0.1:8080`。

```bash
./runisle-connector sync --root /path/to/project --project "$runisle_project_id"
```

保留返回的 `source_id` 和 `project_revision_manifest_id`。后续通过同一授权目录和排除范围同步。

```bash
./runisle-connector sync --root /path/to/project --project "$runisle_project_id" \
  --source "$runisle_source_id" --base "$runisle_last_project_revision"
```

每次发布使用固定项目版本和明确的删除路径。返回的 `retained_from_base` 显示本轮排除但仍存在于已发布基线的路径及理由。要删除这些历史内容，使用项目的授权删除流程。与服务器版本冲突时先查看已发布的修改，再决定下一次使用的基线。挂载在第一次同步时默认为项目根，也可指定 `--mount <相对路径>`。多个来源的挂载树需相互独立。

接收端只请求缺失或损坏的内容块。短暂断线时 Connector 查询同一上传会话后继续；重新执行时验证已有对象并复用。同步前后内容变动会停止发布，保持之前的项目版本。若项目和内容完全相同，返回原版本和 `uploaded_bytes: 0`。可用返回的项目版本通过 Session 创建新工作区，或导出已保存 checkpoint。

### 旧基线的本地比较

在 `sync --source ... --base ...` 和 `sync-local --base ...` 发现已发布版本改变时，命令仍以非零状态退出并返回 `STALE_VERSION`。若同一目录来源在两个项目修订中的类型、挂载和权限均可核对，错误提示会附加一次本机比较的文件数量。比较采用当前同步命令的过滤规则，核对内容摘要、类型、文件模式和链接目标，排除项不作为删除。仅访问已授权的本地目录和服务 API，不上传本次修改，也不会改写本地目录或服务端修订。

| 提示 | 含义 |
| --- | --- |
| `local_only` | 相对基线只有本机修改，包括新增和删除 |
| `incoming_only` | 相对基线只有已发布版本修改 |
| `same_change` | 两侧作了相同修改，包括删除同一文件 |
| `conflicts` | 同一路径两侧修改不一致，包括一侧删除而另一侧修改 |
| `tree_conflict=1` | 同路径比较没有分歧，但组合后的目录树无效，例如一边新增文件，另一边新增它的子路径 |

提示中没有路径、凭据或具体文件内容。没有计数时，请先检查当前授权、所选的固定来源、挂载位置及本地目录是否稳定。旧服务器没有权限查询入口时也会保留原错误。请保留两侧的副本与原始基线，按项目修订核对文件后再明确选择新的 `--base`。即使冲突数为零，旧基线也不会自动更新。

`git-stage` 的本地 Connector ID 和仓库引用无法证明两个已发布修订对应的仓库身份、分支、HEAD 和暂存区。过期时保留原拒绝，需先核对已发布的仓库 ID、固定修订、分支、HEAD、暂存区及离线归档。文件级合并计划仍使用两个独立工作区的已保存检查点和同一项目基线。

### 传输边界与恢复

- 普通目录的文件上限为 10,000 个，单文件最多 4,096 个 8 MiB 分块，合计 32 GiB。上传清单每次最多登记 4,096 个块。单次变更请求的 JSON 上限为 1 MiB，包含签名和文件元数据。实际可同步量还受项目配额、文件名和变更范围影响。收到超限提示后，请先用 `inspect` 核实所需范围，调整排除规则或拆分为挂载路径互不重叠的来源。
- 固定的文件版本在传输中被修改、掉包或链接替换时，本轮不会发布。若权限仍有效，请暂停写入，重新预览，再对同一已确认的基线执行原同步命令。重试会复用服务器已验证的分块。发现 `STALE_VERSION` 时，先核对服务器的新修订，避免覆盖别人的更改。
- `WORKSPACE_PATH_VIOLATION` 表示路径或链接不符合本地授权范围。使用相对路径和 POSIX 分隔符，移除目录穿越、绝对盘符、反斜杠、仓库元数据路径、循环链接和越界链接。已登记来源也会拒绝硬链接或跨挂载读取。
- Linux 本地名 `C:marker` 是普通相对路径。`C:/old` 形态的历史 POSIX 名称保留原样，可读取已有版本的清单。新的清单输入和可移植归档不会接收这种形态。请先将受权本地文件另存为兼容名称，再确认同步范围和删除清单。已存在的旧名称可从当前基线显式删除，旧修订依然保留。

## 登记并恢复同一目录

目录或 Git 来源已经发布后，用发布时的同一组排除和包含规则登记。在项目详情中选择“授权本地 Connector”查看输入。需要当前用户的项目写权限、有效 API Key 和当前项目修订。Git 来源还须由登记人发布。先在工作机确认授权的父目录和源目录，再在授权目录树之外准备一个当前用户独占的空目录，权限为 `0700`。各变量指向绝对路径。使用 Bash 时可以这样执行。

```bash
runisle_options=(--authorized-root "$runisle_parent" --root "$runisle_root" --state-dir "$runisle_state")
./runisle-connector register "${runisle_options[@]}" --project "$runisle_project_id" \
  --source "$runisle_source_id" --base "$runisle_last_project_revision"
./runisle-connector resolve "${runisle_options[@]}"
./runisle-connector sync-local "${runisle_options[@]}" --base "$runisle_last_project_revision"
```

对于 Git，`--source` 使用已发布的项目仓库 ID。Git 工作树通过下文的离线归档和发布流程更新，`sync-local` 只更新普通目录。登记会核对已发布来源的文件快照，Git 同时核对 HEAD、分支、对象格式和暂存区。路径、同名项目和文件摘要都无法单独证明身份。

改名后用新的 `runisle_root` 重建上述 `runisle_options` 数组，再调用 `resolve`。原目录须保持在同一授权根、同一挂载内。授权根、私有状态和凭据文件均需保持原有身份。受控同步对实际读取的文件描述符核对链接数和文件身份。复制整个工作树、跨挂载移动、替换私有目录、经过符号链接或更换 API Key 都需要重新核实授权。在不支持 Linux `openat2` 或 `statx` 创建时间和挂载 ID 的环境，客户端会给出原因。可显式使用 `sync` 指定有权项目和来源，不能使用自动目录匹配。

已绑定项目级 `build` 环境时，先用新的请求 ID 打开一个独立工作副本。同一命令和请求 ID 可以重读该操作的进度。检查 `stage=ready` 和四项就绪字段，再使用沙箱。环境未能匹配时按 `required_action` 处理。若本地有新修改，先同步，再换成同步返回的项目修订。`resolve` 和 `open` 只使用登记和已保存内容，CLI 的 `remote_check_status=not_checked` 表示这两次调用没有联网探测 Git 服务。

```bash
./runisle-connector open "${runisle_options[@]}" --request-id "$runisle_first_request" \
  --task build --base "$runisle_last_project_revision"
./runisle-connector open "${runisle_options[@]}" --request-id "$runisle_next_request" \
  --task build --checkpoint "$runisle_checkpoint_id"
```

第二条命令用新的请求 ID 从已有检查点启动新会话，无需重传本地文件。控制面仍可能向每台新来宾传送工作区数据。客户端的 `uploaded_bytes` 只计本地上传。

### 凭据和撤销

登记接口只在首次成功时通过禁止缓存的响应下发一次随机凭据。客户端写入权限 `0600` 的 `runisle-connector.key`，其中还包含该实例的 Ed25519 私钥材料。请勿放入仓库、日志、备份样例或 MCP 消息。若登记失败或回执丢失，保留私有文件，在项目详情里核对是否已登记。先撤销已签发的旧身份，再用新的空私有目录重新登记。客户端不会覆盖旧文件，服务端无法再次显示原凭据。

解析、打开和发布使用有时限的操作签名。服务器校验租户、主体、API Key、权限、身份版本、已登记来源和签名。传输中的 `local_repository_token` 只承载本次操作证明，不传送长期凭据。签名要求客户端与服务器时间同步，最长有效 60 秒。仅复制凭据不能授予项目访问权。本机须保护私钥、API Key 和 Connector 可执行文件。该机制依赖受信客户端核对目录，无法抵御已完全控制工作机的攻击者。

在项目详情中按身份 ID 和实例 ID 选择“撤销身份”。撤销立即阻止后续解析、发布和重放打开操作，保留已有项目、工作区与检查点。撤销 API Key 或移除对应成员授权也会停用旧实例。再次授权使用独立的新私钥和实例。

## Git 项目采集

对带有本地 `.git` 目录的授权仓库，`inspect` 额外显示 HEAD、分支状态、追踪 remote、各 remote 的脱敏 fetch 和 push 地址，及 Git index 条目的 mode、OID 和 stage。工作树文件与 index 分开读取，因此能够显示同一个文件既有 staged 又有 unstaged 修改。本地 Git 配置中的 URL 重写生效。Git 读取以本机可信、采集期间稳定的 Git 元数据为前提，且会复核 HEAD 和 index。不要向 Connector 授权其他用户或未信任进程可改写的仓库。

## Git 本地离线归档和恢复

```bash
./runisle-connector git-archive --root /path/to/git-project --output /path/to/new-archive
./runisle-connector git-restore --root /path/to/new-archive --output /path/to/new-worktree
```

选择一个可信父目录下尚不存在的输出目录。归档和恢复先在私有相邻目录写入并校验，成功后原子发布。强制终止可能保留该父目录下以 `.runisle-git-` 开头的私有临时目录。归档使用私有目录保存当前 HEAD 可及历史、index blobs 和符合规则的工作树。恢复校验 Git pack、全部对象和工作树摘要，重建附着、detached 或未出生 HEAD 与 index。源仓库 hooks、配置、凭证和 remote 地址不进入归档。归档拒绝含排除路径的提交历史、Git LFS 指针、submodule 及浅层或稀疏仓库。用户需在本机确认源码和提交消息中的秘密已另行排除。

## 发布到 Git 或混合项目

先在本机创建离线归档。用不含路径、远端地址和凭证的稳定 ID 分别标记本地 Connector 和仓库。首次导入新项目时省略 `--base`。项目已有版本时，传入调用者已核对的固定项目版本。

```bash
./runisle-connector git-stage --root /path/to/new-archive \
  --project "$runisle_project_id" --connector "$runisle_connector_id" \
  --repository "$runisle_local_repository_id" --base "$runisle_last_project_revision" --mount code
```

Git 暂存记录所在项目、发起用户、Connector、项目版本和聚合基线。使用输出的 `manifest_id`、`local_connector_id`、`project_id`、`expected_version` 和新的幂等键调用 MCP `project_import`，并令 `source_type` 为 `local_connector`。REST 可向 `POST /api/v1/projects/{id}/import` 发送相同业务字段，项目版本用 `If-Match`，幂等键用 `Idempotency-Key`。暂存 ID 有效期为 24 小时。成功结果中的 `result_source_import` 给出可恢复的项目版本、仓库关联 ID 和来源版本。

使用返回的固定版本打开业务 Session，工作区包含该 Git 来源的文件。还可以在本机恢复该来源的完整 HEAD、index 和工作树。

```bash
./runisle-connector git-fetch --project "$runisle_project_id" \
  --base "$runisle_published_revision" --repository "$runisle_published_source_id" \
  --output /path/to/new-worktree
```

相同归档复用项目内已校验对象。HEAD 或 index 更新后，Connector 按 Git 对象边界切分 pack，工作树文件仍使用原内容分块。服务端只请求项目内缺失的块，校验重新拼接的完整 pack、SHA、HEAD 和 index，再发布固定版本。下载仍为自包含归档，可在没有旧版本或远端的情况下恢复。超过单文件 4,096 个块或 1 MiB 暂存请求限制时，Connector 使用原固定大小分块。变更 Git 历史需按新项目基线再次暂存。可通过 Git 来源探测查看独立远端状态，并审阅固定版本上的同步计划。Native Guest 可从固定项目来源恢复私有 Git 元数据。私有 HTTPS 引用探测见[仓库凭据](REPOSITORY_SECRETS.md)，自托管实例和别名的信任边界见[身份映射](REPOSITORY_ALIASES.md)。发现拉取来源和推送目标不授予写入权限。发布到独立分叉仓库需要[单独批准](REPOSITORY_PUSH.md)。远端私有内容下载、全局改写配置、Git LFS 和 submodule 仍有适用限制。[Native 运行手册](NATIVE_RUNTIME.md) · [Git 来源探测与同步计划](REPOSITORY_SYNC_USAGE.md) · [Git pack 格式](https://git-scm.com/docs/gitformat-pack)
