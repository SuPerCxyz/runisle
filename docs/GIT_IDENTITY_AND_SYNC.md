# Git 仓库身份识别与增量同步规范

本规范是 MicroVM Studio 全量交付的必需实现要求。下述数据模型、状态值和算法为本项目的设计决策；Git 与托管平台行为以文末官方来源为依据。检查日期：2026-12-10。必须实现端到端行为与验收，不得只建立元数据表或把新增需求延后。本文仅定义 Git 来源适配；Project 本身不依赖 Git。通用身份、无 Git 项目和环境历史详见 PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md；项目和存储生命周期详见 PROJECT_WORKSPACES.md。

## 1. 必须区分的四个问题

| 检查 | 答案来自哪里 | 不能推导什么 |
| --- | --- | --- |
| 本地目录是否为 Git 工作树、有哪些 remote | 用户授权的本地 CLI / IDE Adapter | 不能据此读取用户其他本地目录 |
| 远端在当前凭证下是否可访问 | Provider API 或受限 `git ls-remote` | 失败不一定是仓库不存在；可能是权限、DNS、网络或空 refs |
| 平台是否已有当前调用者有权使用的项目 | 平台项目索引和 ACL | URL 一致不意味着当前用户有权读取已存代码 |
| 平台内容与本地工作区是否相同 | commit OID、索引/工作树变更和文件 Manifest | remote URL 相同不意味着分支、内容和未提交修改相同 |

前端分别显示远端访问、项目匹配和工作区同步，禁止合并为一个“已存在”布尔值。统一 wire contract：`remote_check_status=accessible_with_refs|accessible_empty|ref_not_found|auth_required_or_not_found|forbidden|unreachable|unknown|not_checked`；`resolution.status=matched|ambiguous|not_found|binding_conflict|unknown`。空仓库可访问与没有指定 ref 分开表达。同步通过固定基线、差异清单、冲突和字节统计描述；dirty/save/durability 字段见本文第 11 节，不再新增竞争的同义主状态枚举。

## 2. 身份模型

```text
RepositoryIdentity = security_scope + provider_instance_id + provider_repo_id
Project = stable platform project_id + tenant/principal ACL + zero-or-more project inputs
SourceRevision = repository identity + Git object format + commit OID, or non-Git manifest
ProjectRevisionManifest = ordered project_input items + each source revision/overlay/mount
Workspace = project + source revision(s) + mutable changes + checkpoint generation
Session = authenticated client context + verified business-session mapping + explicit project bindings
Sandbox = replaceable execution instance
```

`provider_repo_id` 优先取 GitHub / GitLab 等官方 API 中的仓库 ID，并同时保存经验证的 canonical namespace/path。没有 Provider API 的 Git 服务可使用保守解析的 URL 指纹作为候选身份，但必须注明 `identity_verified=false`，不能做不安全的跨地址自动合并。

`provider_instances` 保存实例产品类型、规范 API origin、有效端口和已验证入口 aliases；不能只以 hostname 代替实例身份。仓库唯一约束为 `(security_scope, provider_instance_id, provider_repo_id)`。

project_id 是稳定主键，不依赖是否存在 Git。无 Git 目录、archive、artifact、target_only 测试和 empty 项目均受支持；Git identity 是五类可验证 ProjectIdentity 中的一类。平台项目 ID 不直接等于 URL Hash：Project 与 RepositoryIdentity 经 `project_repositories` 形成多对多关系，一个项目可以关联前后端多个仓库；一个 monorepo 也可以服务多个项目，并各有 `subdirectory_scope`、权限和开发环境。分支和 commit 属于 revision，不作为项目名称。多个租户使用同一公共远端，仍有独立项目、私有修改、缓存可见性和授权域。

不要以目录名、basename、Go module 名、package.json name、同一个 commit、相同文件 Hash 或 LLM 推测判断为同一个授权项目。

## 3. Git URL 解析与规范化

### 3.1 收集所有证据

在已授权的本地根目录内，通过 Git API/argv 调用读取：

```bash
git -C "$PROJECT_ROOT" rev-parse --show-toplevel
git -C "$PROJECT_ROOT" remote
git -C "$PROJECT_ROOT" remote get-url --all origin
git -C "$PROJECT_ROOT" remote get-url --push --all origin
git --no-optional-locks -c core.fsmonitor=false -C "$PROJECT_ROOT" status --porcelain=v2 --branch -z --untracked-files=all
```

这里 `origin` 只是演示参数；实现必须遍历真实 remote 名称，处理没有 origin、多个 fetch URL、多个 push URL、branch tracking remote，以及 detached/unborn HEAD。原始 remote URL 可能含凭证，必须先脱敏，禁止直接写入日志、终端或返回 MCP。

`git remote get-url` 会展开 `insteadOf` / `pushInsteadOf`。同时保留必要的非敏感 provenance，例如 remote 名、URL 类型和可信别名规则 ID；不能仅读取 `.git/config` 中的第一条 `remote.origin.url`。Git worktree 的 `.git` 可能是文件，不能假定它总是目录。只读检测禁用可能执行项目代码的 fsmonitor/外部转换；生成 diff 时使用 `--no-ext-diff --no-textconv` 等受控选项。不要为解决仓库所有者错误全局设置 `safe.directory=*`，也不要在 Host 上执行导入的 Git hooks/filter。

### 3.2 Provider-aware normalization

在已经确认属于同一 GitHub 实例及同一 repository ID 时，以下形式可以作为同一仓库的别名：

```text
https://github.com/acme/nocturne.git
git@github.com:acme/nocturne.git
ssh://git@github.com/acme/nocturne.git
```

此例不能泛化为对任意 SSH 服务都删除 scheme、user、port 和 `.git`：

- Hostname 可以按 DNS 规则规范化；path 大小写、尾部 `.git` 和 URL 解码规则必须由 Provider adapter 决定。GitHub API 的 owner/repo 参数不区分大小写，但自托管 Git 路径未必如此。
- 保留非默认端口、实例身份和路径语义。SSH 相对路径、绝对路径、`~user` 路径不能在未知 Git 服务上直接视为等价。
- SSH `Host` 别名、企业镜像域名、SSH over 443 与 HTTPS 入口通过已配置或经 API 验证的别名映射关联；禁止只做字符串替换。
- 不应自动执行来源不明的 SSH `ProxyCommand` / `Match exec` 或 Git remote helper。服务器不得导入客户端完整 SSH/Git 配置执行。
- 带 credential 的 URL、token query、fragment、控制字符和异常编码必须拒绝或受控清洗。任何日志只保存脱敏地址。
- URL 重定向须再次执行目标主机/端口/网络访问策略检查，不能把重定向当作任意内网访问通道。
- 仓库 rename/transfer 可通过 Provider ID 保持绑定；若同一旧路径创建了新的 repository ID，不得把旧代码和新仓库静默合并。

### 3.3 多 remote、Fork 和 upstream

优先采用用户明确选择的 remote；否则使用当前分支跟踪的 remote。只有唯一且无冲突时才能自动选择。`origin` 是惯例名称，不是身份标准。

Fork 与 upstream 必须保留不同 repository identity；共享历史或 source/parent 关系不代表同一仓库。Fetch URL 与 push URL 可以不同，`read_source` 与 `publication_target` 应独立保存。检测、获取和持久化工作区不自动授权执行外部 `git push`、创建 PR 或合并远程主分支。

## 4. 可访问性探测

推荐先查询已配置 Provider API，以获得稳定仓库 ID、canonical path、权限和默认分支；必要时由隔离的 Git connector 运行受限 `git ls-remote`。它列出 refs，不拉取全量对象。

必须用固定参数数组和受控凭证调用，设置超时、协议/域名/端口白名单、SSH host key 校验和禁止交互提示。禁止调用者注入 `--upload-pack`、`ext::`、本地 `file://` 或任意 helper。不要为探测关闭 TLS 验证或 SSH 主机校验。

注意：`ls-remote` 成功但没有 refs，仍可能是可访问的空仓库。`--exit-code` 返回 2 仅表明无匹配 refs。GitHub 对未正确认证的私有资源可能返回 404。因此返回“在当前凭证下无法确认”，不能误报“库不存在”。远端暂时不可访问，不阻止用户打开其已有且有权访问的持久化 checkpoint；但必须显示远端校验时间及缓存状态。

## 5. Project Resolver 与通用项目身份

完整身份模型和非 Git 行为见 PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md。本节只规定 Git 证据如何进入同一个 Project Resolver；不能再建立“仅 Git 项目”的旁路。

查询前先应用 tenant、principal、成员权限、资源归属和 retention 状态。ProjectIdentity 的 kind 为 git_repository / local_connector / platform_manifest / test_suite / external_application。Git Provider 稳定 ID、受验证的 connector + opaque token、平台签发的 manifest binding、受信 suite UUID、已登记 external app ID 可提供精确线索；文件 hash、目录名、项目语言与 target URL 仅形成候选，不能全局自动合并。

解析顺序：

1. 校验 explicit_project_id、指定 Workspace/revision、当前 Session 选定绑定和本次已验证来源证据是否一致。显式项目与现有绑定冲突时返回 resolution.status=binding_conflict、reason_code=BINDING_CONFLICT；只读解析不改绑、不执行命令。
2. 无冲突时使用明确 Project；其次使用有效 Session 绑定。Session 关联多个项目而请求不能确定本次项目时，返回候选。
3. 对授权集合使用 provider_instance_id + provider_repo_id + 适用 subdirectory scope/source role 精确匹配。一个仓库对应多个 Project 时仍需消歧。
4. 经验证的 URL alias 可补充来源证据；未知服务 URL 指纹不构成跨地址自动合并依据。目录/压缩包/非 Git 项目改走其已登记的通用身份。
5. 只有弱证据时提供候选建议，不把语义相似度当作 matched 并自动运行。明确选择一次后，由受控 Session bind/switch 操作持久化。

显式切换是独立授权操作，使用 expected session binding version/CAS，记录新旧 Project、旧 Workspace 的 dirty/save/durability 和变更审计。已有保存授权时可以先 checkpoint 或按策略保留旧工作区；不能直接覆盖、删除旧 Workspace。冲突响应不是要求用户重新批准已授权的普通保存或分析，而是防止把一次会话的操作投递到另一个项目。

本地/archive/test suite/asset 来源只进入 project_sources；Git 仍只进入 project_repositories。两者统称 project_input。项目级版本由 project_revision_manifests.items 固定每个 input 的 source_revision、overlay 和 mount；Workspace 的 base_revision_id 引用聚合 manifest。

~~~text
resolve(auth, request):
  visible = projectIndex.scope(auth.tenant, auth.principal, permittedActions)
  session = bindings.lookupVerifiedContext(auth, request)
  explicit = visible.require(request.explicit_project_id) if supplied
  evidence = identityRegistry.verifyAllowedHints(auth, request.hints)
  if explicit contradicts session.selectedBinding:
    return result(status="binding_conflict", reason_code="BINDING_CONFLICT")
  if evidence contradicts explicit or session.selectedBinding:
    return result(status="binding_conflict", reason_code="BINDING_CONFLICT")
  if explicit:
    return result(status="matched", project=explicit, evidence="explicit_selection")
  if session has one valid selected binding:
    return result(status="matched", project=session.project, evidence="session_binding")
  candidates = visible.matchVerifiedIdentity(evidence, request.scope)
  if candidates.count == 1:
    return result(status="matched", project=candidates[0], evidence=evidence)
  if candidates.count > 1:
    return result(status="ambiguous", candidates=candidates.sanitized())
  if evidence.verification_incomplete:
    return result(status="unknown", suggestions="nonexecuting")
  return result(status="not_found", suggestions="nonexecuting")
~~~

授权搜索完成但未命中返回 not_found；无法完成验证且没有有效绑定返回 unknown。两者都不证明其他用户没有导入该项目。

平台生成 session_id，服务端校验 client_namespace + external_session_ref，并关联已认证 tenant/principal。MCP transport session、浏览器登录会话与 LLM chat conversation ID 不是一个概念。本地路径只由已授权 Adapter 访问；远程 MCP 收到路径字符串不获得本机文件权限。

Project matched 后还要独立解析 EnvironmentProfile/ProjectEnvironmentBinding 和同步内容。Git 身份相同不表示环境指纹、任务类别、测试目标或依赖版本相同。

## 6. 同步模型：远端基础版本 + 本地增量 + 平台工作区

| 情况 | 策略 |
| --- | --- |
| 首次导入可访问远端 | 由平台隔离 Git connector 获取对象，创建不可变基础 revision |
| 平台已有同一 revision | 复用已存对象或 checkpoint；无需客户端重复上传 |
| 只有新提交 | Fetch/pack/bundle 传输缺少的 Git 对象；验证前置对象及 OID |
| 本地提交尚未 push | 本地 Adapter 传受控 bundle/object pack 到平台内部 refs；不要求先 push 到公网远端 |
| 已跟踪的未提交修改 | 基于准确 base commit 的二进制安全 diff 或内容 Manifest，分别保留 staged / unstaged 状态 |
| 未跟踪文件 | 单独枚举并按策略上传；Git commit/hash 不包含它们 |
| ignored/secret/build cache | 按规则展示排除项；需要时用户明确加入，不能“全量目录”无差别上传 |
| Git 有本地历史但无 remote | 用已登记 ProjectIdentity/显式选择识别项目，首次登记才分配 project_id；以 bundle/Manifest 保存历史和工作副本 |
| 无 Git 的目录、archive、suite/assets | 用已登记通用身份匹配或首次创建 Project；以不可变 Manifest 和内容 hash 做增量传输，hash 不作为项目身份 |
| submodule / Git LFS | 独立记录对象/子仓库引用和下载能力；不能只保存指针就宣称完整可恢复 |

依赖缓存与源码分开，cache key 至少考虑授权共享域/tenant、固定 template revision/provider build/image digest、实际工具链、architecture 与 lockfile 摘要。同步发布新 manifest 后，分析器只对环境相关变化标记绑定 needs_revalidation；普通代码修改不会创建新的项目身份，也不必重新下载全部环境。跨租户缓存不可把私有源码或凭证暴露出去。无变化时客户端可以只交换小型元数据；新 host 没有基础镜像时仍可能发生后端存储下载，不能承诺任何层面都零字节传输。

## 7. Manifest 和冲突

每个工作区 checkpoint 有不可变 `checkpoint_id`、对应的 `checkpoint_generation`、聚合 `base_revision_id`、创建者、时间和内容校验。活跃修改用单调 `current_generation` 跟踪；checkpoint 不隐式涵盖其生成后发生的变更。Manifest 记录相对路径、类型、大小、内容摘要、可执行位、必要的 symlink 元信息及删除 tombstone。将 `.git` 目录、hooks、config 和凭证作为受控元数据，禁止把用户仓库配置当作 Host 上可执行配置导入。

同步协议：读取 generation → 提交 Manifest → 服务端返回缺失内容 → 幂等上传 → 校验 → 原子发布新 checkpoint。提交携带 expected_generation；与 current_generation 不符返回 `STALE_VERSION`；有效基线上的文件同步冲突返回 `SYNC_CONFLICT`，Git/工作分支合并冲突返回 `MERGE_CONFLICT`。不能 last-write-wins 静默覆盖。

删除操作必须有同步范围、上一版 Manifest 和 tombstone，不能把未上传/未授权/网络中断的文件当作用户删除。客户端本地又发生修改时，用 base/local/incoming 三方对比；冲突保留双方版本和 merge base，不替用户硬 reset。切换分支也不得默认丢弃 dirty tree。

保存成功要求文件内容与 Manifest 已达到配置的持久化级别，再提交 checkpoint 元数据。只写数据库记录不能显示“已保存”。单机本地盘持久化可以跨 VM 删除，但不等于具备宿主机故障容灾；跨 Host 恢复必须有共享/远端持久副本。

## 8. 多 Agent 和 Worktree 边界

每个并发任务默认独立 Workspace、适用时的任务分支和独立可写存储，最后生成 Diff、Checkpoint、Commit 或合并候选。更新主分支需要显式授权和并发保护。

Git worktree 适合可信服务内部复用对象和创建开发副本，但多个 worktree 共享部分 refs、配置和对象，因此不能把可写共享 `.git` 目录作为不可信 Sandbox 或租户隔离边界。Guest 应获得自包含的私有 Git 元数据，或由平台服务管理 refs；不能把指向 Host 路径的 `.git`/alternates 交给 Guest 后假定可用。

Firecracker Guest 的读写 ext4 卷必须独占挂载；多 Guest 并发写相同 ext4 不是代码协作方案。COW 在存储层提供，Manifest/Git 提供版本语义，二者职责分开。WorkspaceStorageBackend 可使用已验证的 E2B Volume 或从 durable checkpoint materialize 私有工作区；原生 Firecracker 后端保留 raw/ext4 完整复制 fallback。断开/重绑卷受部署时的真实能力限制，不能把 Attach 一词等同运行中热插拔。

## 9. 必测场景

1. 同一已验证 GitHub repository 的 HTTPS/SSH/.git 形式命中同一身份。
2. 不同 Host、非默认端口、未知服务大小写路径不能误合并。
3. SSH alias 与 insteadOf 映射需可信配置或 API 验证。
4. 多 remote、多个 origin URL、fetch 与 push 不同、Fork/upstream 不同身份。
5. 私有库返回 404、超时、DNS 失败和空 refs 均不误报“仓库不存在”。
6. 同一仓库多个 Project/monorepo scopes 返回歧义并让用户选择。
7. 同 URL 不同租户无数据泄露；无权项目存在性不泄露。
8. 已存在 Session 绑定与 explicit_project_id 冲突时返回 binding_conflict 且不改绑；随后受控 switch 用 CAS 更新并保留旧 dirty Workspace。
9. 本地 ahead commit 未 push、staged/unstaged、untracked、ignored 分别恢复。
10. detached HEAD、unborn branch、无 origin、无 Git 项目均可处理。
11. 第二会话恢复 checkpoint 后，无变化不重新上传全量；变化只传所需内容。
12. two-way edit、rename/delete、二进制文件、换行文件名、symlink/path traversal 不损坏数据。
13. 两 Agent 独立修改，不覆盖共享主分支；合并冲突保留双方。
14. 掉线/重试不重复发布；generation 冲突拒绝；CAS/Manifest 校验失败不报告成功。
15. 删除 Sandbox 后项目和 checkpoint 保留；新 Sandbox 恢复时代码内容和 dirty state 正确。
16. 远程 MCP 无本地 Adapter 时拒绝“读取本地路径”并返回需要已授权传输源。
17. 私有 Git/LFS/submodule 凭证只在专用 connector 中使用，日志和文件包不泄露。
18. 仓库 rename/transfer 保持 Provider ID；路径被新库占用时检测 identity 变化。
19. 同目录名/同文件 hash/同 target URL 不自动合并非 Git 项目；目录移动后有效 connector identity 仍命中原项目。
20. 无 Git suite 第二会话按有效签发 binding 恢复；remote_check_status=not_checked，客户端只传缺失测试文件。
21. Git 输入改变 lockfile 时环境需复核；另一任务的最近成功镜像不覆盖当前任务的 ProjectEnvironmentBinding。
22. 已匹配 Project 的环境 profile/build/目标权限失效时，不影响已授权代码读取，但阻止未经重新校验的执行。

## 10. 官方资料

- Git remote（get-url、insteadOf、push/fetch、多 URL）：https://git-scm.com/docs/git-remote
- Git ls-remote（列 refs、空 refs 与退出码）：https://git-scm.com/docs/git-ls-remote
- Git config（URL rewrite 与协议配置）：https://git-scm.com/docs/git-config
- Git fetch（网络 URL 与 scp-like 语法）：https://git-scm.com/docs/git-fetch
- Git status（porcelain v2、staged/unstaged/untracked、NUL）：https://git-scm.com/docs/git-status
- Git worktree（共享和独立数据）：https://git-scm.com/docs/git-worktree
- Git bundle（离线完整/增量 Git 对象传输）：https://git-scm.com/docs/git-bundle
- Git diff（二进制差异和外部转换约束）：https://git-scm.com/docs/git-diff
- Git rev-parse（工作树和 Git 路径发现）：https://git-scm.com/docs/git-rev-parse
- GitHub repository API（仓库、fork、canonical 元数据）：https://docs.github.com/en/rest/repos/repos#get-a-repository
- GitHub API 404（鉴权不足可能掩盖私有库存在）：https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api#404-not-found-for-an-existing-resource
- GitLab projects API（project ID 与 SSH/HTTP 克隆 URL）：https://docs.gitlab.com/api/projects/

## 11. 统一接口字段

显式选择使用 `explicit_project_id`；平台会话为 `session_id`。外部映射输入为服务端校验的 `client_namespace` 和 `external_session_ref`，还必须关联已认证 tenant/principal。继续模式 `resume_mode` 枚举为 `continue_workspace | new_from_saved_revision | new_from_remote_ref`。保存与持久化使用独立字段：`dirty_state=clean|dirty|unknown`；`save_state=idle|saving|replicating|failed`；`durability=none|saved_local|durable`；`durability_scope=host_local|replicated|object_backup_verified`。同时返回 `current_generation`、`checkpoint_generation`、`last_durable_checkpoint_id` 和 `last_durable_checkpoint_at`。`saved_local` 只证明宿主机持久盘已保存；`durable` 证明对应 checkpoint 达到已声明的持久化承诺，不代表当前工作区没有新修改。统一领域契约见 DOMAIN_CONTRACTS.md。

## 12. v3 环境与非 Git 交接字段

通用身份和环境细则见 PROJECT_IDENTITY_AND_ENVIRONMENT_HISTORY.md。scope 使用闭合对象 kind=project|source|path；source/path 必须含 source_id，path 为该 input 内相对路径。session_open.environment_context 保存 scope、task_kind、role 和可选 target_id；environment_request 独立表达 auto/profile/locked_plan，与旧 template_id 互斥。Project 匹配使用 resolution.status；环境解析使用 resolved|needs_selection|needs_revalidation|incompatible|blocked。两者都不能替代内容同步、readiness 或 checkpoint durability。
