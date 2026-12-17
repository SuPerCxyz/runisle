# 单机 HTTPS 登录

适用于已按[单机安装说明](V4_SINGLE_NODE.md)部署本版 API 和管理台的 Rocky 单机。已启用登录的站点按[单机升级](V4_SINGLE_NODE.md)选择对应版本。工作站 HTTPS 代理单独更新，保留原凭据与有效证书，跳过下方首次设置。早于 0065 的旧版数据库须停机备份，升级程序和静态资源，确认迁移后才能重新开放访问。旧程序无法读取新迁移，回退需要同一时间点的旧程序、配置、数据库和对象。禁止对存量环境重复执行安装。

## 工作站准备

使用受信 Linux 工作站、systemd 用户服务、cgroup v2 和已核验主机密钥的 SSH 配置别名 `runisle-node`。工作站用户和虚拟机管理员必须可信。代理在 IPv4 所有接口监听 18899，仅在已有访问限制的专用网络使用。保持 SSH 转发只监听 127.0.0.1 的 18898 端口。浏览器使用独立主机地址，勿与不受信任服务共用域名或 IP，Cookie 的作用域不含端口。

在源码根目录执行下列命令。新装默认加入工作站主路由对应的私网 IPv4。安装前核对目标，若有 VPN、多网卡、多个等权默认路由或缺少合适的默认路径，在 lan-origins.py 后传 `--ip <工作站私网 IPv4>`。脚本拒绝未分配、公网或不唯一的自动候选。确认 origins 中只有受信地址后再签发证书。已有受控隧道可通过构建参数 `-ldflags '-X main.tunnel=已验证的服务名.service'` 指定其真实用户单元名，勿重复建立。

```bash
set -euo pipefail
umask 077
ulimit -c 0
web=$(mktemp -d "$HOME/runisle-https.XXXXXXXX")
CGO_ENABLED=0 go build -mod=readonly -buildvcs=false -trimpath -o "$web/console-proxy" ./scripts/single-node/https
python3 -IB scripts/single-node/lan-origins.py >"$web/origins"
cd "$web"
cat origins
./console-proxy issue
systemd-run --user --collect --unit=runisle-console-tunnel.service --service-type=exec \
  -p Restart=on-failure /usr/bin/ssh -NT -o BatchMode=yes -o StrictHostKeyChecking=yes \
  -o ExitOnForwardFailure=yes -L 127.0.0.1:18898:127.0.0.1:8080 runisle-node
```

## 启用和验收

先确认无活动连接、任务、租约和运行实例。暂停其他客户端访问，停止 API 和 worker，按单机手册完成一致性备份并验证可恢复性。保持原生 Host 运行。下例假定来宾源码位于 `/opt/runisle-src`，管理账号具有相应免交互管理权限。脚本仅供首次启用，选择唯一的初始 studio 管理员，生成一次性密码及独立代理密钥。已有配置、文件或账户冲突时停止排查。勿将文件内容输出到终端、历史、日志或源码包。

```bash
set -euo pipefail
set -C
umask 077
ssh -T runisle-node 'sudo -n systemctl start runisle-postgres && sudo -n bash /opt/runisle-src/scripts/single-node/web-login.sh --enable-studio' <origins
ssh -T runisle-node 'sudo -n cat /var/lib/runisle/private-web/proxy.hex' >proxy.hex
ssh -T runisle-node 'sudo -n cat /var/lib/runisle/private-web/admin.json' |
  python3 -IB -c 'import json,sys; d=json.load(sys.stdin); assert d["tenant_id"]=="studio" and d["username"]=="admin"; open("admin-password","x").write(d["temporary_password"]+"\n")'
ssh -T runisle-node 'sudo -n systemctl start runisle-worker runisle-api'
systemd-run --user --collect --unit=runisle-console-https.service --service-type=exec \
  -p "WorkingDirectory=$PWD" -p Restart=on-failure -p UMask=0077 -p NoNewPrivileges=true \
  -p LimitCORE=0 "$PWD/console-proxy" serve
curl -q --noproxy '*' --cacert identity/runisle-local-ca.crt --fail --max-time 5 https://127.0.0.1:18899/readyz
```

只将公开的 `identity/runisle-local-ca.crt` 经可信渠道交给指定浏览器并核对指纹。私钥和代理密钥不能离开受控目录。证书有效期 30 天，提前安排轮换，在新私有目录使用相同 origins 签发并验证新证书后切换。不得忽略证书错误。浏览器访问 https://127.0.0.1:18899/ 或已配置的私网地址，用 admin 和私有文件内的临时密码登录，首次改密后重新登录并验证资源管理权限。按既定凭据保管流程处理已失效的临时密码副本。服务重启不需重新初始化账号。

代理只为原生 MCP 客户端开放精确路径 `/mcp`。临时 systemd 用户单元在用户管理器退出后需要用原目录、原身份和相同命令重建。停用时先停止 HTTPS 单元，再按需停止专属隧道。替换代理密钥时同步更新来宾文件与工作站文件并重启 API 和代理。

## 内网 MCP

1. 工作站运维人员通过可信渠道提供公开文件 `identity/runisle-local-ca.crt`，另行核对 `sha256sum identity/runisle-local-ca.crt`。在原生 MCP 客户端配置该 CA 或使用其受信证书库，严禁跳过 TLS 检查。不要复制整个证书目录。
2. 新增 Streamable HTTP 连接，地址使用证书覆盖的私网 IPv4，例如 `https://192.168.100.170:18899/mcp`。工作站本机还可以使用 `http://127.0.0.1:18898/mcp`。客户端的 `127.0.0.1` 只指向客户端自身。
3. 从本人的 API 密钥管理页签发专用、短期且权限合适的 Key，在客户端安全存储中设置 Bearer 认证。每次请求均核对 Key、租户、角色和项目权限。连接页示例缺省不含真实密钥。不得把密钥填入 URL、浏览器地址栏、共享配置、命令历史或日志。
4. 用客户端执行初始化、列举工具，再读取本人有权限的项目。使用 MCP Streamable HTTP，保留协议头和 `Accept: application/json, text/event-stream`。订阅心跳刷新写入期限；不要求独立 SSE 地址。服务器不接受浏览器跨域预检、Origin、Cookie、控制台头、查询串、尾斜线或编码别名。代理只按实际 TCP 对端接受回环和 RFC 1918 私网 IPv4，不使用转发头授权。不得把内网反向代理当作公网来源校验。
5. 可在另一台受信内网机器无凭据运行下列检查。期望 401 和 Bearer 认证提示。403 先检查代理版本、来源、Host、路径及浏览器头。TLS 失败核对 CA、地址和有效期；502 检查原 SSH 用户单元和隧道，不要把 18898 改成对外监听。

```bash
curl -q --noproxy '*' --cacert runisle-local-ca.crt --max-time 5 -sS -o /dev/null -w '%{http_code}\n' https://192.168.100.170:18899/mcp
```

若客户端处于已批准的内网调试阶段，参见[独立 HTTP 调试入口及关闭方法](V4_MCP_DEBUG.md)。该入口不会在其他部署上自动启用。

## 仅升级工作站代理

既有站点的 origins、证书 SAN 和原控制面必须已包含目标私网地址。仅有回环证书的旧站先统一规划新增可信来源和换证，不可跳过校验。核对原工作站服务名、启动目录和 SSH 用户单元。使用下方同版构建方式绑定原单元。暂停新请求，待运行中请求与订阅退出后，仅停止原 HTTPS 用户单元。原隧道、来宾服务和数据库不作变更。

使用同卷全新 0700 私有目录保存原可执行文件、代理源码、原清单与版本摘要。核对候选 SHA-256 和 UID，按原文件权限安装到独立临时文件，再在同一目录逐个重命名。更新清单中仅本次变化的条目，保留证书、控制脚本和其他校验项，先完整复核再由原控制器启动。控件无持久单元的站点按上文原 systemd-run 命令重建该 HTTPS 单元。核验新旧入口、匿名挑战、管理台和私网客户端。若失败，仅停新版 HTTPS 单元，先核备份恢复原文件与清单，再以原控制器启动并核验原入口。没有必要回滚业务数据库。旧代理恢复后仍可在工作站使用原回环 MCP。

## 升级边界与恢复

以下历史步骤只适用于原 0065 版，禁止用于 0066。从 0061.1 升级时，先校验 0065 源码包和同版离线清单。在管理入口关闭、业务写入停止且服务无运行实例与写租约后执行一致备份。保留升级前数据库、对象、Host 绑定、管理台完整目录、API 和服务配置。确认磁盘空间和 inode 足够容纳备份、候选及回退副本。将新 API 与静态目录作为同一批变更，替换完整 assets 目录，避免继续提供旧工作台。不得重复运行全新安装脚本或覆盖持久目录。

启动数据库后由首次启用脚本调用 `runisle init-web-admin studio <原管理员ID> <新私有文件绝对路径>`。命令按服务账号运行并执行待应用迁移。目录须由该账号持有且权限 0700，文件以独占创建方式写入，权限 0600。先验证 schema_migrations 的新版本、原租户成员和密钥、项目与存储记录，再验证服务就绪、首个管理员绑定及 HTTPS 代理。按实际站点独立保管密钥与临时密码。重复引导失败时检查已有绑定与文件，不覆盖原密码文件。

若升级前中止，核对仍是原始版本再恢复服务。若已经开始迁移，先保持入口关闭，使用完整备份回退并重新核对机器与业务状态。开放业务后已有新增写入时，禁止直接覆盖式回退。恢复过旧备份可能重新激活旧会话、旧账号或已撤销的密钥。保持隔离，按当前有效的授权记录核对成员、吊销历史会话和已失效密钥并重新配置网页凭据，完成复核再恢复入口。

## 复现受验工作站版本

本版新增原生 MCP 内网入口，沿用工作站已有的 SSH 用户单元 `runisle-v4-r2-check.service`。以下命令仅为复现该版本的二进制摘要。在全新部署环境应使用上文的默认隧道，或绑定实际已验证的服务名。代理不包含在来宾离线运行目录中。交付根目录的独立文件 `RunIsle-v4-single-0071-console-proxy-linux-amd64` 仅适用于上述工作站服务绑定。需核对独立 SHA-256、原隧道服务和运行账户，使用私有工作目录和权限 0700。需提前准备本地 Go 1.26.8 工具链，在解压后的源码根目录执行。

```bash
set -euo pipefail
umask 077
out=$(mktemp -d)/console-proxy
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOTOOLCHAIN=local GOPROXY=off GOFLAGS='' GOWORK=off GOENV=off
go build -mod=readonly -buildvcs=false -trimpath -ldflags '-X main.tunnel=runisle-v4-r2-check.service' -o "$out" ./scripts/single-node/https
sha256sum "$out"  # 与同版交付清单的 console-proxy 条目核对
```

HTTPS 对外入口为工作站端口 18899，仅接受已配置的主机。代理固定连接该工作站回环上的 SSH 监听端口 18898，并检查套接字与对应用户单元。隧道再转入管理虚拟机的 127.0.0.1:8080。Web 和内网原生客户端共用 18899，本机可继续使用 18898 的 /mcp。不要将回环端口直接转为外部监听。
