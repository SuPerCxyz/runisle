# 单节点 0071 个人沙箱配置和出站网络

新建标准 Native 自服务沙箱默认允许公网 IPv4 出站：未显式设置出站时，若项目默认上限允许，实例首次启动即配置网卡并应用默认业务网络策略；项目无显式策略时默认引用内置共享配置 `outpol_public`，项目被管理员限制为白名单时沿用相同项目上限，项目停用、撤销或规则为断网时新实例保持断网且仍可创建。旧实例不会自动增加网卡、配置或改为联网，已有显式内联策略保持原样。平台安全边界始终生效：管理网、宿主、其他租户、元数据、保留地址、未获准私网及 IPv6 仍不可达。管理员仍可收紧项目上限、拒绝特定目标或停用、撤销出站，拒绝规则优先。Guest 入站、端口映射和预览入口保持关闭。

## 出站配置库与权限层级

出站白名单和黑名单可保存为租户内可复用的命名配置，通过 `outbound_policy_id` 引用，无需每次创建沙箱逐条填写规则。配置对象包含 `outbound_policy_id`、`name`（非空，最多 128 字符）、`description`（最多 1024 字符）、完整 `outbound` 规则、`scope`（`shared` 或 `personal`）、`built_in`、`owner_id`、`version`、`reference_count`、`created_at` 和 `updated_at`。创建和更新沿用同一套规则校验，继续支持规范 IPv4 `0.0.0.0/0`。

两个内置共享配置对所有用户可见且 `built_in=true`：`outpol_public` 名为「公网全放行」（业务网络模式），`outpol_offline` 名为「断网」（断网模式）。内置配置由服务端虚拟解析，无需预先为每个租户写入记录；管理员编辑 `outpol_public` 后持久化为该租户的覆盖记录并立即作用于默认引用。内置配置不可删除（`OUTBOUND_POLICY_BUILT_IN`，HTTP 409）；`outpol_offline` 保持不可变，修改同样返回 `OUTBOUND_POLICY_BUILT_IN` 409；`outpol_public` 不能改为断网模式（HTTP 400），需要断网时使用 `outpol_offline`。

| 身份 | 可创建/修改/删除 | 可读取列表与详情 |
| --- | --- | --- |
| 租户管理员 | 共享配置（强制 `scope=shared, owner_id=""`）；内置公网配置；不能修改或删除他人的个人配置 | 租户全部配置，包括他人的个人配置（用于审计和管理列表） |
| 普通成员（非只读） | 仅自己的个人配置（服务端强制 `scope=personal, owner_id=本人`，不信任客户端自填） | 共享/内置配置及自己的个人配置 |
| 只读用户 | 无写入权限（HTTP 403） | 共享/内置配置；个人配置不可见（HTTP 404） |

项目出站上限只能引用共享/内置配置；沙箱创建和沙箱设置可引用共享/内置配置或本人的个人配置，不能引用他人的个人配置。实际生效策略始终等于平台安全边界加项目管理员上限与沙箱所选配置的交集，拒绝规则优先；普通用户不能通过个人配置扩大管理员上限。项目默认无策略行时返回 `enabled=true`、`outbound_policy_id="outpol_public"`、`version=0` 及当前解析后的 `outbound`。新建合格标准 Native 沙箱未显式传入出站时：项目为业务网络默认引用 `outpol_public`；项目为白名单且绑定了配置时引用该项（旧内联白名单则复制内联规则）；项目停用或断网时引用 `outpol_offline` 保持创建成功。

配置修改采用乐观锁版本（`version` 从 1 开始，`If-Match` / `expected_version` 不匹配返回 `STALE_VERSION` 409）。编辑配置会递增版本，并递增所有直接引用方以及通过项目上限间接关联的沙箱设置代次、标记 `applied_state=pending` 后触发在线同步；运行中沙箱会收到最新规则，重启后继续生效。实时读取始终解析配置 ID，旧 `policy` JSON 快照仅用于兼容旧内联记录。被项目上限或沙箱设置引用的配置禁止删除（`OUTBOUND_POLICY_IN_USE`，HTTP 409）；未被引用的自定义配置删除成功返回 `{"outbound_policy_id": "...", "deleted": true}`。旧 `project_outbound_policies.policy` 与 `sandbox_guest_settings.policy` 无 `outbound_policy_id` 的记录保持兼容读取执行，不自动迁移或联网。

## 保存我的沙箱配置

从账户菜单打开「我的沙箱配置」→「编辑个人配置」。添加文件时填写相对于 HOME 的路径及原文，添加变量时填写名称和值，点击「保存个人配置」。可以停用全部或单条，停用会保留内容。移除条目时先核对清单并确认。保存后页面只列名称、大小、摘要和启停状态。相同租户、相同账户的 Web 登录和不同 API Key 共用一份个人设置。只读角色不能保存。

在「沙箱」→「新建沙箱」或「镜像目录」→「按任务匹配镜像」→「使用计划创建沙箱」中，新建的独立 Native 沙箱默认勾选「自动继承我的沙箱配置」。项目中的其他普通成员看不到本人的沙箱。管理员可管理资源和网络、启停、回收，不能以管理权限读取他人的配置正文、命令、文件、终端或执行结果。管理员代为启动时解析沙箱所有者的配置，所有者仍须具备项目使用权限。生命周期列表列出名称、ID 与原始创建时间，重启不会重置创建时间。

个人设置在创建、启动和重启时应用。保存个人修改不会热更新正在运行的沙箱，正在运行时新开的命令和终端仍使用本次启动的版本。可在详情对照个人版本和上次应用版本。只有启用了继承的实例才使用个人设置。升级前的实例保留原行为，能确认唯一创建者且满足条件时，由本人停机后主动启用。无法确认归属的实例只供管理员管理资源。

例如，添加文件 `.gitconfig` 时可用下列内容。

```ini
[user]
name = Example
email = example@example.invalid
[init]
defaultBranch = main
```

该文件仅支持 `user.name`、`user.email`、`init.defaultBranch`、`core.autocrlf` 和 `pull.rebase` 的简单字面值，不支持命令、别名、凭据助手或包含其他文件。变量示例包括 `LANG=C.UTF-8`、`PYTHONPATH=/workspace/lib`、`GOPROXY=off`。名称以大写字母开头，最多 64 个大写字母、数字和下划线。最多 32 个非空单行值，单项 2 KiB，合计 16 KiB。禁止密码、私钥、令牌和系统保留变量，包括 HOME、PATH、TMPDIR、LD_*、RUNISLE_*。设置不会安装工具或创建使用这些变量的目录。

## 配置单台沙箱

1. 打开「沙箱」中的「新建沙箱」，选可写项目和 Native 模板。也可进入「镜像目录」，按任务匹配后选择「使用计划创建沙箱」。
2. 展开「配置文件与出站网络」。在「HOME 配置文件」中添加 `.pip/pip.conf`，路径相对于沙箱的 HOME，不要带 `~/`、`$HOME/` 或绝对路径。按原文填入配置内容。
3. 默认出站为允许公网 IPv4，但仍受项目上限与平台安全边界约束。不需要联网时选择内置 `outpol_offline`（断网）或旧内联断网；需要更小范围时引用共享/内置或本人个人配置，也可保留旧内联规则；管理员已将项目限制为白名单时，新沙箱默认跟随项目引用配置，也可显式缩小或断网。需要全部协议和端口时使用业务网络模式配置。提交后等待操作成功、实例运行且 Guest Agent 就绪。进入详情核对文件名、大小、摘要、所选配置 ID 及应用状态。显式提交 `outbound_policy_id` 或旧 `outbound` 不会被默认值覆盖，二者不能同时提交；旧实例保持原有配置。
4. 仍有项目写权限的创建者可以在确认停机后「编辑配置文件」。本机同名项覆盖个人项。「排除」使该项仅在本机跳过，移除本机覆盖或点「恢复继承」可恢复个人默认。命令显式提供的普通变量优先于本机和个人值。删除一条配置时保留需要的其他条目，保存后启动实例。修改、移除均在下一次启动才生效。运行中已有网卡可「编辑出站规则」。首次添加网卡须先停机，保存后再启动。

### pip 配置示例

```ini
[global]
index-url=http://pypi.easystack.cn/pypi/simple
extra-index-url=https://mirrors.nju.edu.cn/pypi/web/simple
trusted-host=pypi.easystack.cn
```

以上内容含末尾一个换行时为 146 字节。平台不改写索引地址，不为该文件增加网络权限，不下载软件包。使用 HTTP 及 trusted-host 时缺少 HTTPS 的传输保护。请自行核实源是否适合业务用途。

可让有执行权限的 Agent 在沙箱中运行 `python -m pip config debug` 和 `python -m pip config list`，核对实际读取来源及目标键。检查 tox 时还需在真实子环境里再次执行同样的检查。虚拟环境、`PIP_CONFIG_FILE`、`PIP_*` 变量及命令参数都可能改变生效值。只核对本次非敏感配置，不公开其他配置或环境。配置读取成功不能证明源可达。

### 文件限制与冲突

- 仅使用普通 UTF-8 非敏感配置。最多 8 件，每件 16 KiB，合计 64 KiB。相对路径最长 160 字节，至多 4 段，限字母、数字、点、下划线和连字符。除上述 .gitconfig 外，扩展名限小写 `.ini .conf .cfg .toml .yaml .yml .json .properties .txt`。JSON 须能解析。
- 拒绝危险路径、大小写重复、父子冲突和常见凭据或执行入口。识别规则不能检测任意私密值。禁止填入账号秘密、私钥、令牌、脚本或命令。配置会保存在项目所在平台数据库，沙箱内有执行或读文件权限的用户也可能读到内容。
- 管理接口只显示文件路径、字节数和摘要。**冲突保护只检查本次注入的目标盘**。同盘已有同名文件且未托管时，即使内容一致也拒绝接管。已托管文件的实际摘要与上次确认值不一致时，拒绝覆盖或删除并报告 `GUEST_CONFIG_CONFLICT`。在有权访问原文件的环境中先另存手改内容，恢复上次确认的内容，或将未托管的同名文件移走，再重新应用。冲突未消除时不会宣布注入成功。
- 无持久卷的独立沙箱冷启动通常使用新临时盘。重新下发配置时看不到上次临时盘上的手改，关机或重启也不会为此弹出冲突确认。**请在关机前保存需要保留的修改**，例如由本人通过 MCP [保存沙箱产物](V4_SANDBOX_ARTIFACTS.md)。要在以后启动时沿用新配置，请同步更新个人设置，或确认停机后编辑本机覆盖。参考[闲置关机与临时盘边界](V4_SANDBOX_INACTIVITY.md)。

## 管理出站授权

管理员进入「网络策略」→「项目网络授权」，选择项目并新增或编辑授权，核对受影响实例数后确认。项目没有显式策略时默认启用业务网络（允许公网 IPv4），等价于引用 `outpol_public`；管理员可改为引用其他共享/内置配置、旧内联规则、仅白名单、停用或撤销；停用会保留项目规则，撤销将清空或指向 `outpol_offline`。两者都会阻断出站，原有连接可能被中断。查看待确认数量及实例应用状态。应用失败或超时应先排查 Host 和授权，再刷新状态。仅有保存回执不能证明网络已可用。

| 模式 | 含义 |
| --- | --- |
| 断网 | 禁止业务出站 |
| 仅白名单 | 至少一条允许规则，仍受黑名单和平台边界限制 |
| 业务网络（排除黑名单） | 默认项目上限（无策略行时引用 `outpol_public`）；允许合法公网 IPv4，私网仍限节点明确批准的业务 CIDR。管理员可收紧或停用项目授权，拒绝规则始终优先；需要全部协议和端口时使用此模式 |

允许范围取项目和沙箱的交集，任一拒绝优先。每层的允许、拒绝列表各最多 32 项。直接目标为 IPv4 或规范 masked 网络地址 CIDR；支持 `0.0.0.0/0` 作为 IPv4 通配目标，规则仍按协议和端口匹配，不接受 IPv6、映射地址、非规范 CIDR 或其他 `/0`。TCP、UDP 指定一个 1–65535 端口，ICMP 不填端口。`0.0.0.0/0` 只匹配平台安全边界允许的公网 IPv4，不会放开管理网、宿主、其他租户、元数据、保留地址或未获准私网；`deny` 中的 `0.0.0.0/0` 对该协议和端口拒绝全部允许的公网 IPv4。TCP 域名使用精确名称，经沙箱内部通用 HTTP 或 CONNECT 显式代理 `http://192.0.2.1:18081` 访问，客户端须自行选用代理；白名单含对应端口和协议的 `0.0.0.0/0` 时允许进入解析流程，解析后的每个 IPv4 仍须通过安全边界、拒绝规则和规则匹配，精确域名拒绝规则优先。域名白名单不授予 IP 直连。业务模式或另列的 IPv4 规则可能允许直接连到合规 IP。按端口拒绝域名时会拦截当前解析出的对应地址，可能连带阻止共享地址的其他站点。域名策略不能识别任意连接中的应用内容。若只希望访问个别域名，在项目与沙箱均选「仅白名单」，只列精确域名和端口，勿同时开放宽泛的 IP 范围。域名和实际解析地址均受约束。两层均为白名单时须分别允许匹配该端口的相同目标。节点管理面、隔离区、保留地址以及未获准的私网不可通过添加规则放行；IPv6 不支持。

外层 QEMU 使用独立的第二张网卡承载 Host 出站流量，管理网络不添加默认路由。每台获准实例使用单独的 Firecracker 网卡和网络命名空间。管理网、宿主及其他租户使用的网络不得划入业务范围，站点须配置保留地址。应用升级与外层网络配置须分别验证和回退，参见[单节点手册](V4_SINGLE_NODE.md)。

网卡要求单节点 Host 明确启用且镜像内核和工具兼容。策略按代际下发，运行中由 Worker 复核权限和续租。正常租期 60 秒，约每 20 秒续租，Host 收到新代际时撤销旧转发，失联租约到期后拒绝转发。Worker 停止或控制面失联时，需结合最后一次已确认租约判断撤销时间。Host 重启前应先停稳业务，重启后重新核对实例和网卡状态。不要依赖重启保留运行进程、原连接或租约。项目停用期间无网卡冷启动的实例需要在项目重新启用后再次冷启动。

会话沙箱、测试托管实例、已绑定工作区、卷或快照的实例不可启用。存在受管 HOME 文件或变量时，仍阻止暂停、休眠、快照和恢复；仅配置出站网络（默认公网、白名单、断网及网卡/网关，包括默认 `outpol_public`）的独立 Native 沙箱可直接创建 `vm_full` 快照、休眠/恢复和取消休眠。恢复时按当前项目和账户出站策略及新租约重新下发到新网关，不沿用快照中的旧策略或旧租约，平台安全边界保持不变；旧无网络快照继续兼容。克隆（fork）或另挂持久存储仍须先清除包括出站请求（设为断网或引用 `outpol_offline`）在内的全部受管设置，启动确认已移除，必要时再次停机再操作。

## REST 与 MCP

| 目标 | REST | MCP |
| --- | --- | --- |
| 个人配置 | GET、PUT `/api/v1/me/guest-settings` | `personal_settings_get`、`personal_settings_set` |
| 出站配置库 | GET、POST `/api/v1/outbound-policies`；GET、PUT、DELETE `/api/v1/outbound-policies/{id}` | `outbound_policy_list`、`outbound_policy_get`、`outbound_policy_create`、`outbound_policy_update`、`outbound_policy_delete` |
| 项目授权 | GET、PUT `/api/v1/projects/{id}/outbound` | `project_outbound_get`、`project_outbound_set` |
| 沙箱配置 | GET、PATCH `/api/v1/sandboxes/{id}/settings` | `sandbox_settings_get`、`sandbox_settings_set` |
| 创建 | POST `/api/v1/sandboxes` | `sandbox_create` |

项目写者可读取上限，项目授权写入仅限租户管理员。读取沙箱配置须有沙箱读取权限，非管理者不会收到配置清单和实际策略。项目没有显式策略时返回 `enabled=true`、`outbound_policy_id="outpol_public"`、`outbound.mode=business` 和 `version=0`，管理员可通过 REST `If-Match: "0"` 或 MCP `expected_version: 0` 更新默认项目上限并推进版本。写入授权、出站配置或沙箱设置须先读取对应资源版本，未配置时为 0。REST 使用 `If-Match: "0"` 和唯一 `Idempotency-Key`。MCP 在参数中补充对应 `project_id`、`sandbox_id` 或 `outbound_policy_id`、`expected_version` 和 `idempotency_key`。重试相同请求沿用同键。遇版本冲突需重读后确认，新的提交使用新键。

出站配置 REST 创建/更新请求体为 `{"name":"...","description":"...","outbound":{"mode":"...","allow":[],"deny":[]}}`；DELETE 成功返回 `{"outbound_policy_id":"...","deleted":true}`。`GET /api/v1/outbound-policies` 返回 `{ "items": [...], "next_cursor": null }`。配置权限不足返回 403，不可见或不存在的个人配置返回 404，内置配置删除或内置断网修改返回 `OUTBOUND_POLICY_BUILT_IN` 409，被引用删除返回 `OUTBOUND_POLICY_IN_USE` 409。项目授权 PUT 和沙箱创建/设置可使用 `outbound_policy_id` 引用配置，或保留旧内联 `outbound` 字段；同时提供两者会被拒绝。项目与沙箱响应新增 `outbound_policy_id`（沙箱设置还包含 `project_outbound_policy_id`），旧内联记录的该字段为空字符串。

个人配置 PUT 示例。调用 MCP 时增加 `expected_version` 和 `idempotency_key`，不传用户名。填写数组会替换对应集合，传空数组清空，省略集合保留其内容。保留原值可用名称或路径及当前 `sha256` 代替 `value` 或 `content`。停止继承不会删除个人配置。

```json
{
  "enabled": true,
  "home_files": [{"path": ".gitconfig", "content": "[init]\ndefaultBranch = main\n", "enabled": true}],
  "variables": [{"name": "LANG", "value": "C.UTF-8", "enabled": true}]
}
```

以下是沙箱设置 PATCH 请求体示例。创建时同名字段可随项目和模板或计划一并提交。仅示意域名规则，实际使用时改为经批准的目标。

```json
{
  "inherit_personal": true,
  "exclude_files": [".gitconfig"],
  "variables": [{"name": "LANG", "value": "C"}],
  "home_files": [{"path": ".config/runisle/sample.json", "content": "{\"sample\":1}\n"}],
  "outbound": {
    "mode": "allowlist",
    "allow": [{"protocol": "tcp", "target": "packages.example.test", "port": 443}],
    "deny": []
  }
}
```

PATCH 省略一项保持原值。提供 `home_files` 时替换集合，保留旧文件用 `path` 和上次 `sha256` 代替正文，空数组清空。设置 `outbound.mode` 为 `disabled` 时清空允许和拒绝列表。也可用 `outbound_policy_id` 引用配置，例如把上面的 `outbound` 替换为 `"outbound_policy_id": "outpol_public"`。项目 PUT 采用 `enabled` 加 `outbound_policy_id` 或完整旧内联 `outbound`，停用时传 false 并保留原策略或引用，撤销时传 false 以及 disabled 策略或 `outpol_offline` 引用。

详情 `applied_state` 可为 pending、applied、offline、expired 或 failed。网络接口对已确认且租约有效的受管网卡显示 restricted 或 disabled，待确认或失效时返回 GUEST_NETWORK_UNVERIFIED。原有隔离检查不能替代受管网卡的授权修改。

沙箱配置返回的 `home_files` 与 `variables` 只代表本机条目。通过 `exclude_files` 和 `exclude_variables` 分别列出要跳过的路径或名称，不能同时覆盖及排除同一项。本人用 `personal_version`、`applied_personal_version` 查看当前与上次启动应用的个人版本，0 表示无对应版本。本人可查看 `blocks_snapshots` 判断受管 HOME 文件或个人环境变量是否阻止快照、休眠和恢复操作；仅出站网络策略配置不再阻止。最终能否执行还取决于实例状态与运行时能力。
