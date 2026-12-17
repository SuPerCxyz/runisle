# 工作站 HTTP MCP 调试入口

此入口只在指定调试工作站显式启用。其他新装、升级和正常 HTTPS 客户端无需启用。推荐优先使用[带证书验证的 HTTPS](V4_WEB_LOGIN.md#内网-mcp)。

**明文风险**  局域网内被动监听或篡改可能导致 API Key、项目及工具结果泄露。仅在受控网络中使用专用、最小权限、短期 Key，不使用管理员 Key 或私密数据。测试结束后手动关闭入口并撤销测试 Key。客户端若强制非回环 TLS，请使用 HTTPS。

原生 MCP 客户端选择 Streamable HTTP，填写 `http://192.168.100.170:18897/mcp`，在私有凭据设置中使用 Bearer 认证。默认接受真实来源在 `192.168.100.0/24` 的客户端。工作站机主可单独指定来源范围。精确匹配工作站 IPv4 和端口，拒绝查询、尾斜线、浏览器 Origin 与 Cookie。该端口不提供管理台、REST 或其他页面。内网端口不做公网映射。工作站本机原 `http://127.0.0.1:18898/mcp` 与 `https://192.168.100.170:18899/mcp` 不变。

支持 `type/url/headers` 的客户端可使用以下单服务模板。圆点仅为占位符。用客户端的私密配置替换占位符，确保 `Bearer` 后为一个半角空格再接本人短期 Key。勿把填入真实值的文件发给他人。

```json
{
  "type": "http",
  "url": "http://192.168.100.170:18897/mcp",
  "headers": { "Authorization": "Bearer ••••••" }
}
```

## 工作站机主

在工作站原用户下操作专用私有目录。入口启用后持续运行，直到显式关闭。查看、关闭、再次启用分别执行下列命令，不要把三条当作一个步骤。

```bash
~/.local/state/runisle-v4-single-00611/mcp-debug/control status
```

```bash
~/.local/state/runisle-v4-single-00611/mcp-debug/control disable
```

```bash
~/.local/state/runisle-v4-single-00611/mcp-debug/control enable
```

`stop` 临时停止并保留 0600 启用标记。`disable` 清除标记并停止专属服务。原管理台控制器的 stop 先停调试端口，start 和 restart 仅在启用标记有效时恢复。工作站重启后按[原入口恢复顺序](V4_QUICKSTART.md#本次试用工作站机主)先恢复 SSH，再启动 HTTPS。停止时最多等待 45 秒，长订阅可能中断。没有修改系统开机策略。调试进程核对每一条上游连接所属 SSH 单元和实际接收套接字。原隧道不可用时不能转发至其他进程。请根据 502 检查隧道，根据 401 检查 Key，根据 403 检查路径、来源和浏览器头。

## 设置 IPv4 来源

本次站点选择 `0.0.0.0/0`，任何能路由到该私网地址的 IPv4 客户端均可进入认证，包括经 NAT 转入的客户端。仍只监听 `192.168.100.170:18897`，不修改防火墙、路由、公网映射、18898 或 18899。按实际 TCP 对端判断，忽略转发头里的来源。HTTP 明文可被沿途读取或篡改。请在可信链路内使用，优先选择 HTTPS。

调试目录缺少 `source-cidr` 时沿用 `192.168.100.0/24`。文件必须为工作站机主独占的普通单链接文件，权限 0600，只有一行标准 IPv4 网络前缀，末尾恰好一个 LF。权限、内容或链接异常均拒绝启动，运行期间发现异常则拒绝新请求。每次请求重新读取，已有长连接上的进行中请求不会被配置更新中止。仅在确认调试流量已结束后停服更新，保留启用状态。

```bash
set -eu
umask 077
cd "$HOME/.local/state/runisle-v4-single-00611/mcp-debug"
./control source
./control stop
tmp=$(mktemp .source-cidr.XXXXXXXX)
printf '%s\n' '0.0.0.0/0' > "$tmp"
chmod 0600 "$tmp"
mv -T -- "$tmp" source-cidr
./control source
./control start
./control status
```

恢复原范围时，把上述前缀换成 `192.168.100.0/24`。也可以停服后移走该配置并核对默认输出。配置与启用标记独立，`disable` 不删除来源配置。服务停用后再次 `enable` 仍按该范围开放。

### 从已安装的 0072 调试入口升级

在专用目录外同卷建私有备份，核验原清单、服务归属和静默状态。备份 `control`、`debug-proxy`、`SHA256SUMS` 及已有来源配置或记录其缺失。仅执行原调试控制器的 `stop`，确认 18897 已释放。用下面构建出的调试程序与控制器分别以 0700 安装，并将两件的 SHA256SUMS 和已授权来源文件以 0600 安装。逐件同卷原子替换，保留原 `enabled`。在该目录执行 `sha256sum -c SHA256SUMS`、`./control source`、`./control start`、`./control status`，核对原 SSH 和 HTTPS 进程未变。失败时停止调试，按备份恢复原三件和配置有无状态，校验后再启动。

本补丁复用原站 HTTPS 启停联动。不要重装联动、替换 18899 的程序、源码或改清单。共享代理代码抽取了来源判断，使用补丁源码重新编译正常 HTTPS 程序会改变摘要。保留 0072 的 HTTPS 实物及其匹配源码。后文首次联动步骤仅适用于尚未安装调试入口的受控工作站。

## 分发

该调试构建与 HTTPS 可执行文件分开。默认构建不包含调试入口。工作站代码见 `scripts/single-node/https/debug_mcp.go` 和 `scripts/single-node/mcp-debug-control`。只有明确授权的工作站管理员可启用，用同一版本的 Linux Go 工具链在源码根目录构建到新的私有目录，绑定原站 SSH 单元。不会在管理虚拟机内安装此调试服务。

```bash
umask 077
out=$(mktemp -d)
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOENV=off GOFLAGS='' GOWORK=off GOTOOLCHAIN=local GOPROXY=off \
  go build -mod=readonly -tags=mcpdebug -buildvcs=false -trimpath \
  -ldflags '-X main.tunnel=runisle-v4-r2-check.service' -o "$out/debug-proxy" ./scripts/single-node/https
```

## 受控工作站的联动和恢复

此步骤仅适用于既有专用工作站。确认原 SSH 单元、IP 和端口，本机 18897 空闲，现有 HTTPS 清单校验通过。先保存原控制器和原清单的独立副本。选用同卷、新建的 0700 私有目录，安装调试二进制和控制器，并用独立清单核验。控制器只接受上述工作站的专用路径。以下命令从源码根目录执行，仅在临时构建目录生成待安装件。

```bash
base="$HOME/.local/state/runisle-v4-single-00611"
mkdir -m 700 "$out/mcp-debug"
install -m 0700 "$out/debug-proxy" "$out/mcp-debug/debug-proxy"
install -m 0700 scripts/single-node/mcp-debug-control "$out/mcp-debug/control"
(cd "$out/mcp-debug" && sha256sum control debug-proxy > SHA256SUMS)
python3 -IB scripts/single-node/mcp-debug-hook.py "$base/https/control" "$out/control.next"
bash -n "$out/control.next"
```

生成器只接受已核实的原控制器，拒绝覆盖已存在的输出。新控制器只在原 start 成功后恢复调试、在 stop 前停止调试、在 restart 时按相同顺序处理。安装时不要覆盖已有调试目录。将待安装件暂存到同卷，先安装专用目录，再原子替换 HTTPS 控制器和对应清单（只改 `control` 一行），复核两个目录各自的清单。此时调试默认仍然关闭。获得明确授权后单独执行 `enable`，核对实际来源、监听和两个原服务的 PID。不因启用调试而重启原服务。回退时先执行 `disable`，确认 18897 已关闭，再恢复原控制器与原清单，复核并保留这次独立目录备查。先完成恢复，才可移走原控制器仍需调用的调试目录。
