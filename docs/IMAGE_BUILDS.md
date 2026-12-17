# 模板构建、验证与发布

管理员在「模板构建」`/templates` 选择运维预先批准的配方。核对适用实例、许可声明、二进制摘要及基线，填写名称后发起构建。详情页提供操作、阶段日志、兼容性证据和目录链接。名称只用于展示。未部署构建器时该租户没有可选配方，已有记录仍可按权限查询。

## 部署边界

执行数据库迁移 `0043` 前备份数据库并排空旧 worker。该迁移增加构建记录，原沙箱探针继续关联沙箱，构建探针关联对应构建。用同版 `runisle serve`、`runisle worker`、`runisle mcp-stdio` 和探针配置。以下命令针对 Linux x86_64 上的独立二进制部署。标准 Compose 配置默认不挂载构建器。容器化时另行将配方清单和每个 RPC 目录以相同路径只读挂入 API 与 worker，核对用户映射及 Unix peer 身份，不挂载 Docker socket、部署槽私有目录、Guest 盘或 Host 文件系统。

每个部署槽只接受一种固定配方，拥有独立资产目录、私有状态和 Unix socket。部署者控制脚本、`versions.lock.json` 和所有父目录。使用独立、不可被其他用户替换的文件，禁止软链接，代码与资产由服务执行者拥有并关闭组及其他用户写入权限。保留原构建脚本及 SDK 版本，更新脚本、资产、基础 build 或许可时建立新槽与新配方 ID。许可字段按来源记录部署者的声明，发布者另行核对依赖清单和分发许可。

`configure` 用显式参数初始化全新的槽，已初始化时拒绝覆盖。`serve` 由同一用户以受监管进程持续运行。以服务管理器为每个槽设置独立 cgroup、内存和磁盘配额。部署清单 `deployment.json` 仅含公开配方及私有 socket 路径，按租户拼接为 1–64 项的单个 JSON 数组，复制至 API 和 worker 用户拥有的 0600 常规文件。以 `RUNISLE_IMAGE_BUILDERS_FILE` 指向该清单，文件上限 128 KiB。不要将清单、私钥或凭证文件放入源码、镜像、截图或构建日志。启动 API/worker 前核实配置实例、配方和摘要一致。

### Native Firecracker

在专用 KVM 节点准备独立槽。将 `SLOT` 设为绝对路径，全长不超过 20 个字符，目录名只使用字母、数字和横线。槽由 root 拥有，允许控制面用户穿越目录但不能写入，`assets` 权限 0700。预建与槽同名的专用 cgroup v2，按 [Native 部署](DEPLOYMENT.md) 启用 CPU、内存和进程数控制器。选择未被占用且不与控制面 UID、GID 冲突的 `JAILER_UID`，范围 65536 至 2147483600。使用正整数 `CLIENT_UID` 和 `CLIENT_GID` 指定 API/worker 的非特权用户。`INSTANCE` 必须是新的独立实例，不能复用已注册 Host。

在受信任的离线构建环境编译 Guest 与 Host。将两个输出与静态 BusyBox、固定的 `vmlinux`、`firecracker`、`jailer` 交给部署者，校验来源和文件权限。六个文件放入槽内的 `assets`，执行文件保留可执行位。版本锁会复核 VMM、Jailer 和内核的 SHA-256。

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -o runisle-guest ./cmd/runisle-guest
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -o runisle-native-host ./cmd/runisle-native-host
```

用受信任安装路径中的脚本执行以下命令。

```bash
python3 -I scripts/image-builder.py configure "$SLOT" \
  --kind native_firecracker --tenant "$TENANT" --instance "$INSTANCE" \
  --recipe "$RECIPE" --license "$LICENSE" --client-uid "$CLIENT_UID" \
  --client-gid "$CLIENT_GID" --jailer-uid "$JAILER_UID"
python3 -I scripts/image-builder.py serve "$SLOT"
```

配方固定生成带 Guest Agent、BusyBox 和只读标记的 ext4 根盘及独立工作盘，各 32 MiB。专属 Host 仅允许一个并发 VM、1 vCPU、192 MiB。临时验证完成后该 Host 继续承载已发布的同一构建。该最小配方不声明附加的调试器、浏览器或卷能力。不要在槽位仍有活跃实例时停止构建器。

### E2B Embed

先完成[固定基础模板配置](DEPLOYMENT.md#构建并验证-runisle-模板)。控制面须已配置同一运行实例、团队、基础模板修订及不可变 build，Guest 用户为 `runisle`。在 Embed 主机上以控制面同一非特权 UID 运行专用服务，使用锁定的 Python SDK。远端服务可经运维已认证的私有 Unix socket 转发到同一控制面 UID，清单只改 `builder_socket`。基础模板须仍在目录启用。将固定的 `runisle-workspace` 放入本槽 `assets`，其 SHA-256 应与运行实例设定一致。`KEY_FILE` 指向该服务 UID 私有的常规凭证文件，不能把凭证值传到命令行。

```bash
"$SDK_PYTHON" -I scripts/image-builder.py configure "$SLOT" \
  --kind e2b_runtime --tenant "$TENANT" --instance "$INSTANCE" \
  --recipe "$RECIPE" --license "$LICENSE" --client-uid "$CLIENT_UID" \
  --client-gid "$CLIENT_GID" --base-template "$BASE_REVISION" \
  --base-build "$BASE_BUILD" --key-file "$KEY_FILE"
"$SDK_PYTHON" -I scripts/image-builder.py serve "$SLOT"
```

构建器仅连接同主机 Embed 回环服务。它先记录派发标识和每任务唯一别名，再用锁定基础版本及 helper 调用 `e2b-embed.py build-template`。SDK 验证非 root 来宾、标记、权限和 helper 哈希。控制面独立按新 `template_id:build_uuid` 启动临时沙箱。新的 build 不替换原部署的默认绑定。

## 调用及验收

路径均以 `/api/v1` 为前缀。管理操作使用租户管理员凭证。写入含独立 `Idempotency-Key`，按版本修改使用 `If-Match`。MCP 使用对应的 `idempotency_key` 和 `expected_version`。

| 操作 | 入口及约束 |
| --- | --- |
| 选择配方 | `GET /image-build-recipes` 返回实例、来源、许可和摘要。仅登记的配方可用。 |
| 开始 | `POST /image-builds` 或 `image_build_start`，提交 `name`、`runtime_instance_id`、`recipe_artifact_id`、`recipe_sha256`。E2B 可包含匹配的 `base_template_revision_id`。不接受命令、URL、凭证明文或自选凭证引用。 |
| 历史与进度 | `GET /image-builds?cursor=…&limit=20`、`GET /image-builds/{id}` 或 `image_build_get`。`GET /operations/{operation_id}` 返回操作错误。 |
| 核验证据 | `GET /image-builds/{id}/artifacts/{artifact}` 查询阶段日志或启动验证。构建探针由管理员通过 `GET /environments/evidence/{id}` 查询。 |
| 取消 | `POST /operations/{operation_id}/cancel` 或 `operation_cancel`。已派发时等待取消和回收结果。 |
| 发布或退役 | 读取 `GET /image-catalog/{template_revision_id}` 后，按其 `image_id` 和版本调用 `PATCH /image-catalog/{image_id}/status`，提交 `catalog_status`、`reason`。MCP 对应 `image_catalog_set_status`。 |

构建成功后仅进入 `quarantined`。检查运行时版本、内核或代理、平台、规格、工具各安装路径与默认路径、探针时间、校验摘要及回收记录。模板兼容性仅覆盖 `runisle/image-smoke/1` 的实测组合。探针在来宾中按固定绝对路径查询版本，另按实际 PATH 解析工具名。仅路径相符或已证实映射相同的安装可标为默认；选用其他版本时仍用环境计划固定的绝对执行路径。缺失的属性与未经运行的业务测试组合不具有验证效力。管理员明确发布后方可新建。退役保留历史绑定和现有实例，拒绝新分配。

探针有效期 24 小时。过期后受管模板不能新分配。可在现有固定修订的运行中沙箱执行 `POST /sandboxes/{id}/image-probe` 复验。没有该修订可验证的运行实例时部署新槽和新配方。已接受的旧构建须保留原始清单、资产和 worker 直到任务收敛，变更前先排空任务。

## 失败和恢复

构建总期限 15 分钟，固定编译进程上限 12 分钟，验证来宾 120 秒硬期限。健康轮询仅返回结构化阶段和经过约束的事实，不能从平台获取编译器 stderr 或 Guest 原始输出。成功必须有构建回执、实际启动、标记和能力探测以及来宾回收确认。相同幂等键重放原受理响应，最新状态以查询接口为准。新键及同配方复用正在进行或仍可用的已验证版本。已确认取消或确定失败后在详情页「重新构建」，保留原操作和证据。槽内已有产物时复验同一产物，不覆盖已存在的 build。

`BUILD_CLEANUP_UNKNOWN` 会阻断相同配方再次派发。先核查构建器 `private/active.json`、`private/dispatched.json` 与 `private/bundle/receipt.json`、提供方个体归属及实例终止记录，禁止删除回执或直接重放上游写请求。Native Host 中断时先确认 cgroup、历史引用和私有根目录归属，再用同一受信任槽恢复服务。不能证明唯一归属时保留原槽并隔离，在核实资源和上游状态后启用独立新配方。上游模板、回执及历史引用由运维按保留策略核对，不自动删除上游别名或旧 build。

[实机结果与复验步骤](../reports/image-builds.md)

