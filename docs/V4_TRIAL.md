# 历史试用版 0061 使用说明

本文仅记录旧试用机。新版 0061.1 请看[单机快速上手](V4_QUICKSTART.md)和[部署说明](V4_SINGLE_NODE.md)，不要混用入口、用户身份和工作副本。

此版本为 0061 与第二版控制台。试用机只向本工作站开放数字回环地址。浏览器访问 [新版管理台](http://127.0.0.1:18896/)，在“登录控制台”输入由该租户单独签发的 API Key。不要在查询参数、命令参数、截图或聊天中传递凭据。原入口 18084 为已打开的页面保留。两个页面共用一份项目和计算资源，切换页面不需要重新建项目，也不能重复投递已受理的操作。回环端口仅适用于此次试用，普通安装运行一个 API 即可。

## 从项目到沙箱

1. 在“总览”选择“Go 开发示例”。点“工作副本”核对项目和写租约。若已有运行中的沙箱，打开它查看状态和工作目录，无需再占一个槽位。新用户看不到这个项目时，请核对当前租户和项目成员权限。
2. 要独立试写，请先从自己的项目版本新建工作副本，进入副本选择“启动沙箱”。试用模板为 `go-git-v4-local`。没有活动版本的目录项目需要先同步，已绑定写者的副本不可同时挂载。启动会占用计算额度。等“操作”显示成功，再到沙箱详情核对就绪状态。
3. 在执行页填写命令 `/bin/sh` 和 JSON 参数 `["-c","id -u"]`，运行目录为 `/workspace`，本次实测输出为 `1000`。也可用 `["-c","go version && git --version"]`。本机 Guest 只配置回环网络，不要依赖公网下载、SSH、映射端口、VNC 或浏览器预览。
4. 在自己的副本写入一个新的相对路径并读回，返回工作副本查看差异并保存检查点。待状态变成 `saved_local` 后核对检查点、版本和未保存变更。该状态仅证明本地保存，后续改动需要重新保存。整盘故障仍可能丢失本地版本。
5. 在自己的沙箱停止计算后，检查操作详情、沙箱终态及写租约。遇到 `PROVIDER_TERMINATION_UNVERIFIED` 时保留当前资源和操作 ID，等待核对，不得据此重挂原盘。确认释放后从检查点启动新会话并检查字节。试用机已有的示例沙箱无需删除。

详细支持范围、当前失败及截图见[同版验收记录](../reports/v4-single-0061.md)。冷编译受普通命令资源上限约束，当前不能承诺 Go 从零编译。当前用于试用的 Native 模板是运维方固定并实测的运行资产，普通用户无法自行登记基础镜像。完整模板库、配方、注入、长任务及多机验收尚未交付。V4 的 152 项是协议目录，实际客户端按认证和运行能力发现工具。

## 复验源码和本地控制面

解压源码后进入 `microvm-studio-v3`，使用同一交付包里的 `DELIVERY_SHA256SUMS`。旧的 `CHECKSUMS.sha256` 仅对应 V3 原始资料。复验需要 Linux amd64、Go 工具链、Node.js、锁定 pnpm 及已获授权的软件源或缓存。

```bash
sha256sum -c DELIVERY_SHA256SUMS
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o runisle ./cmd/runisle
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o runisle-native-host ./cmd/runisle-native-host
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o runisle-guest ./cmd/runisle-guest
pnpm --dir frontend install --frozen-lockfile
pnpm --dir frontend build
./runisle openapi | cmp - contracts/openapi.json
```

以下仅针对已准备好的**空白专用 PostgreSQL 和新对象目录**。请先将数据库连接串保存到仅运行用户可读的私有文件，设置 `RUNISLE_DATABASE_URL_FILE` 为该文件的绝对路径。不要复用正在使用的试用库。脚本创建独立目录防止覆盖既有登录材料。

```bash
set -eu
umask 077
: "${RUNISLE_DATABASE_URL_FILE:?set an absolute private database URL file}"
export RUNISLE_DATABASE_URL_FILE
state="$(mktemp -d "$HOME/runisle-v4.XXXXXXXX")"
mkdir -m 700 "$state/objects"
export RUNISLE_OBJECT_DIR="$state/objects"
export RUNISLE_LISTEN=127.0.0.1:8080 RUNISLE_WEB_ROOT="$PWD/frontend/dist"
./runisle migrate
./runisle init-admin local-trial "Local trial" "Administrator" > "$state/admin.json"
printf 'Private state directory: %s\n' "$state"
./runisle serve
```

浏览器打开 [本机控制台](http://127.0.0.1:8080/)，只在受信本机私下读取 `admin.json` 中的 `token` 用于首次登录。初始化凭据有效期为一天，请在过期前通过“API 密钥”签发所需的后续凭据并妥善保管。独立启动时内置 Worker，控制面未连接运行时时不会创建 VM。再次启动时复用相同私有配置、数据库和对象目录，仅执行 `./runisle serve`。管理台首页在服务启动时加载，更新静态包需保留旧哈希资源并安排 API 维护。API 退出仅等待 5 秒，长连接可能断开。

[Native Host 安装说明](NATIVE_SYSTEMD.md)介绍基础设施条件。演示机额外准备了同盘的内核、Jailer、根盘及工作盘、受限账户和版本匹配的 Guest Agent。源码不包含虚拟磁盘、部署私参、密钥或初始化口令。0061 仅提供已验证的演示路径与源码。历史 V3 资料中涉及预览网关、公开端口及跨虚拟机路由的步骤已停用，切勿执行。V3 数据升级须先隔离、备份、核对数据根，并下线独立预览组件和旧配置，再应用 0061。旧预览映射和票据会失效，历史记录仍可用于审计。
