# E2B 私有别名移动验收

此项检验 E2B Embed 上的同一临时私有模板先后生成 A、B 两个真实构建。控制面接收的运行配置始终是模板 ID、固定构建 UUID 和 Guest 标记的 SHA-256。别名只用于独立验收控制器。操作员需要独占一次性测试团队、隔离的 Embed 主机和一次性 PostgreSQL。不要在正式部署、共享团队或既有别名上运行。

## 操作步骤

先执行 `python3 -B scripts/test-e2b-alias-offline.py`。七项保护检查覆盖双代标记链、凭据文件、歧义回执、额外别名、换绑、公开状态、构建代次、其他模板和运行中实例。这个入口不连接 E2B。

实际验收由两个终端配合。以下示例在同一台隔离主机执行，使用绝对路径和项目锁定的 SDK。验收前按 [E2B 部署手册](../docs/DEPLOYMENT.md) 准备专属测试团队的密钥文件和已固定的私有基础构建。密钥仅以本用户拥有、单硬链接、权限 0600 的文件读取。测试账户目录和交接目录均为 0700。运行时须独占团队，禁止在两个构建之间部署其他资源。

1. 终端一设置 `SDK_PYTHON`、`TEAM`、`KEY_FILE`、`BASE_BUILD`、`HELPER` 和 `HELPER_SHA256`。基础版本采用 `templateID:buildUUID`，并须与当前清单一致。使用已校验的锁版 Linux helper。以下命令创建随机临时别名，仅访问此主机回环端口 3000 和 3002 上的 Embed 客户端接口。

```bash
umask 077
export TEST_DIR="$(mktemp -d)"
mkdir -m 700 "$TEST_DIR/control"
trial() {
    local action=$1
    shift
    "$SDK_PYTHON" -I scripts/test-e2b-alias.py "$action" "$TEST_DIR/state" \
        --isolated-team --team "$TEAM" --key-file "$KEY_FILE" "$@"
}
trial create --base-build "$BASE_BUILD" --helper "$HELPER" --helper-sha256 "$HELPER_SHA256"
install -m 600 "$TEST_DIR/state/a.json" "$TEST_DIR/control/a.tmp" && mv -T "$TEST_DIR/control/a.tmp" "$TEST_DIR/control/a.json"
```

2. 终端二复用相同目录和团队参数。使用预先注入的 `RUNISLE_TEST_DATABASE_URL`，仅连接本轮专用的临时数据库。不得在命令行中直接填写凭据。同机运行也要通过单独的 0700 目录交接回执。若服务端测试在其他机器上运行，必须使用受控隧道。只需将 A、B 两份构建回执分别用临时文件加原子重命名传入，在控制器侧确认服务端已生成 `queued` 后才移动别名。

```bash
export RUNISLE_TEST_E2B_ALIAS_CONTROL="$TEST_DIR/control"
export RUNISLE_TEST_E2B_API_ORIGIN=http://127.0.0.1:3000
export RUNISLE_TEST_E2B_PROXY_ORIGIN=http://127.0.0.1:3002
export RUNISLE_TEST_E2B_API_KEY_FILE="$KEY_FILE"
export RUNISLE_TEST_E2B_TEAM_ID="$TEAM"
export RUNISLE_TEST_E2B_HELPER_SHA="$HELPER_SHA256"
go test -count=1 -v -run '^TestPostgresLiveE2BAliasChange$' ./internal/httpapi
```

3. 确认 `queued` 存在后，在终端一执行下列命令。此时创建 A 的请求已入库，第一次 API 会话已关闭，worker 尚未消费创建请求。

```bash
test -f "$TEST_DIR/control/queued" && trial advance --helper "$HELPER" &&
  install -m 600 "$TEST_DIR/state/b.json" "$TEST_DIR/control/b.tmp" && mv -T "$TEST_DIR/control/b.tmp" "$TEST_DIR/control/b.json"
```

4. 终端二须出现 `--- PASS: TestPostgresLiveE2BAliasChange`。核实三项 `provider_absent=true` 后在终端一执行 `trial retire`。控制器仅在模板身份、唯一别名、私有状态、构建数、末次构建、无活动实例和其他模板清单均符合时，才删除本轮创建的那一个模板。它要求收到 HTTP 204，再次检查别名已消失、原清单摘要相同和活动实例为空。保留私有回执供审计。任何一步失败，请保留现场、按照 `trial.json` 对账并核查团队资源。已存在 `*.started` 而缺少完成回执时不可重发。不能安全证明资源归属时保持原状。禁止删除嵌套虚拟机宿主原盘、原始模板、底层共享缓存或其他团队的文件。

## 证据边界

本次按 HTTP 204、模板清单与活动实例数确认退役。Embed 底层缓存空间不会随 API 清单即时等量返还，未逐块检查或手工清理共享缓存。

测试使用同一 PostgreSQL 与业务对象目录重建 API 和 worker，复用原请求幂等键，对照数据库固定版本和 MCP Guest 实测字节。该流程检查的是服务重建后的任务恢复，完整部署栈的重启与备份演练另见部署报告。测试通过真实运行 API 与 MCP 触发执行，不依赖手改数据库中的任务状态。

2026-12-12 在 kvm2 的专属 Ubuntu 24.04.5 虚拟机上，锁版 helper 的 SHA-256 为 `38af9b1f6c1d05749ab91db06a705eafed187295e84f6a50bd2d57f3e13aa2f3`。早期控制器首次执行时 MCP 工作目录误用绝对路径，按合同改为相对根目录 `.` 后重新创建独立的临时别名，31.74 秒通过。两轮临时模板均得到 HTTP 204，原清单恢复，活动实例为零。随后首次运行交付脚本时原虚拟机可用容量为 19 GiB，未达到 Embed 的 20 GiB 预检要求。该次没有创建模板或启动数据库，已关闭测试虚拟机。

## 交付入口实测

本轮从原停机测试盘建立 64 GiB 的临时子层，专属测试账户沿用原来宾配置。启动后通过 QEMU 的文件描述符核实原测试盘、基础镜像和引导盘均为只读，仅子层可写。来宾可用 37 GiB，容量预检通过。两次运行使用不同的随机私有别名。

首次实测 A 和 B 的 Guest 标记均正确。错版用例原先预期 MCP 工具会返回实例未就绪。实际此时 A 和 B 都已销毁，租户没有任何已验证的在线 PTY，MCP 在能力检查处先返回 `UNSUPPORTED_CAPABILITY`，该次测试失败。专属资源已回收。补充 REST 直达检查和数据库副作用检查后，使用新别名、新 PostgreSQL 和新控制目录重验。

| 检查 | 2026-12-12 交付脚本结果 |
|---|---|
| `TestPostgresLiveE2BAliasChange` | 31.80 秒通过。第一次服务入队 A 后关闭，同一私有别名移动至 B。第二次服务只登记 B，旧请求重放得到相同操作和实例，仍使用 A，新的创建请求使用 B。 |
| 身份和执行 | 无 UUID 的别名被拒绝，A 的模板修订不可改绑到 B。A 和 B 经 MCP 读取的实际 Guest 标记各自命中固定摘要，跨租户查询返回 404。 |
| 错版拒绝 | B 构建配 A 摘要时创建失败，错误为 `GUEST_BUILD_MISMATCH`。MCP PTY 返回 `UNSUPPORTED_CAPABILITY`，REST 执行和 PTY 均返回 409 `GUEST_NOT_READY`。该实例没有执行记录或 PTY 记录。 |
| 回收 | 三个实例各自完成 kill、reconcile、控制面 KILLED 终态和 provider 查询 404。两轮均仅退役各自的临时模板，确认无活动实例、其余模板清单摘要恢复原值、已清理本轮暂存目录。 |

关机前复查团队中有 0 个活跃沙箱，Compose 停止后剩余 0 个容器。关机脚本和 QEMU 均正常退出，SSH 隧道因来宾关闭返回 255，核对管理端口和两个隧道端口已释放，PID 文件已消失。关机后对原测试盘、基础镜像和引导盘逐字节重新计算 SHA-256，结果与开机前一致。仅在验证路径、文件类型、单链接和设备号与 inode 后移除本轮临时子层。
