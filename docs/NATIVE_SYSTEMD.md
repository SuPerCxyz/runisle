# 通过 systemd 运行 Native Host Agent

适用范围是已获授权的专用 Linux x86_64 节点。Host Agent、工作盘、控制面的对象目录与 PostgreSQL 数据放在同一台机器的本地盘上。这里单独安装 Host Agent。控制面使用直连 Unix socket 的[进程方式](NATIVE_RUNTIME.md#控制面接入与重启)，不向浏览器或容器开放该 socket。

## 在受信构建机准备制品

从已核对外层 SHA-256 的源码包解压，在源码根目录执行。需要 Bash、Go、e2fsprogs、Python 3、静态 BusyBox 及[本机复验列出的工具](NATIVE_RUNTIME.md#本机复验)。目标目录必须全新。修订后的脚本在私有暂存树中新建最小测试镜像的 `/bin` 和 `/etc`，权限固定为 `0755`，`/bin/busybox` 固定为 `0555`。旧脚本保留构建账号对 `/bin` 的独占权限，使用旧包时仅限 UID 1000 构建该测试镜像。脚本读取锁定版本并使用最小测试 Guest。生产模板另行审批、构建、登记和探测，不能把测试的 marker 当成生产镜像证据。

```bash
set -euo pipefail
umask 077
sha256sum --quiet -c DELIVERY_SHA256SUMS
bundle=$(mktemp -d)
bash scripts/test-native-jailer.sh --prepare "$bundle/assets"
cp deploy/runisle-native-host.service "$bundle/"
(cd "$bundle" && sha256sum runisle-native-host.service assets/SHA256SUMS > BUNDLE.SHA256)
sha256sum "$bundle/BUNDLE.SHA256"
```

将整个 `$bundle` 经受信通道传入新节点上 root 独占的空目录。若使用 tar，从受信归档解包时以 `tar --no-same-owner -xzf ...` 保留接收端身份。先核对接收目录和文件均为 root 所有，禁止沿用发送端的用户编号。通过独立受信渠道记录最后一行显示的 64 位摘要。文件名旁的清单本身不能替代这一信任步骤。保留原发行物、许可和 NOTICE。

## 核实实际 Guest Agent

在节点上进入接收目录，后续命令使用同一 root Bash。将 `EXPECTED_BUNDLE_SHA256` 设置为已确认的摘要。先核对工件再用只读方式访问镜像，临时目录中提取的两个文件不会写回 ext4。

```bash
set -euo pipefail
umask 077
[[ "$EXPECTED_BUNDLE_SHA256" =~ ^[0-9a-f]{64}$ ]]
printf '%s  BUNDLE.SHA256\n' "$EXPECTED_BUNDLE_SHA256" | sha256sum --quiet -c -
sha256sum --quiet -c BUNDLE.SHA256
(cd assets && sha256sum --quiet -c SHA256SUMS)
GUEST_SHA256=$(
    set -euo pipefail
    image="$PWD/assets/root.ext4"
    marker="$PWD/assets/marker"
    tmp=$(mktemp -d)
    trap 'rm -f -- "$tmp/agent" "$tmp/marker"; rmdir -- "$tmp"' EXIT
    cd -- "$tmp"
    debugfs -R 'dump /sbin/runisle-guest agent' "$image"
    debugfs -R 'dump /usr/local/share/runisle-build marker' "$image"
    test -s agent && test -s marker || exit 1
    cmp marker "$marker"
    sha256sum agent | cut -d' ' -f1
)
[[ "$GUEST_SHA256" =~ ^[0-9a-f]{64}$ ]]
printf 'Guest Agent SHA-256 %s\n' "$GUEST_SHA256"
```

将核实的 `GUEST_SHA256` 传入控制面的 `RUNISLE_NATIVE_GUEST_AGENT_SHA256`，对多镜像目录填写对应条目的 `guest_agent_sha256`。Host 配置中的 `RootFS.SHA256` 取整张 `root.ext4` 的摘要，`MarkerSHA256` 取 `assets/marker` 的摘要。这三个值分别对应不同内容。

测试 Guest 以 UID 1000 运行命令。使用 `debugfs -R 'stat /bin' assets/root.ext4`、`debugfs -R 'stat /etc' assets/root.ext4` 和 `debugfs -R 'stat /bin/busybox' assets/root.ext4` 核对上述权限。旧镜像如不可访问，请在独立目录重新构建并重新登记新摘要。合成账号文件保持私有，使用 `id -u` 验证数字身份，不依赖用户名解析。不能通过授予 Host 目录公共写权限解决 Guest 内部的权限问题。

## 在专用节点准备启动条件

先对照[Host 配置示例](NATIVE_RUNTIME.md#专用-host-agent)在接收目录中准备 `native-host.json`，由 root 所有，权限 `0600`。采用示例中的所有绝对路径。`ClientUID` 和 `ClientGID` 为同机控制面实际非 root 服务账号，API 与 worker 共用这个身份。为 Jailer 预留从 `FirstUID`、`FirstGID` 起各 `MaxVMs` 个专用编号，起始值至少 65536。核查本机账户、目录服务、容器、现有进程及其他 Host Agent 都未使用这段范围。核对所有路径的父目录归 root 所有，无符号链接，普通用户不可写。

以下检查只读取现有上级控制器，专用父组缺失时仅在已分配该组的节点创建。已有父组必须确认属于本服务且无残留写入者。控制器不足、设备异常、身份不明或仍有子组时停止操作，先完成维护与归属核实。

```bash
test "$(id -u)" = 0
test "$(uname -m)" = x86_64
test -c /dev/net/tun
test -c /dev/kvm && test -r /dev/kvm && test -w /dev/kvm || exit 1
test "$(stat -fc %T /sys/fs/cgroup)" = cgroup2fs
for c in cpu memory pids; do
    grep -qw "$c" /sys/fs/cgroup/cgroup.subtree_control
done
cg=/sys/fs/cgroup/runisle-native
test ! -L "$cg"
if [[ ! -e "$cg" ]]; then
    mkdir -m 0700 -- "$cg"
    printf '%s\n' '+cpu +memory +pids' > "$cg/cgroup.subtree_control"
fi
test "$(stat -c %u "$cg")" = 0
test -z "$(cat "$cg/cgroup.procs")"
test -z "$(find "$cg" -mindepth 1 -type d -print -quit)"
for c in cpu memory pids; do
    grep -qw "$c" "$cg/cgroup.subtree_control"
done
```

cgroup v2 层级位于内核提供的文件系统中。宿主重启后，先挂载原状态盘并核实 `/var/lib/runisle-native/host.id`、同一配置和受信制品，再恢复已授权的父组及其三个控制器。若原状态或身份不见了，应暂停恢复，避免在空盘上产生新的 Host 身份。随包单元只创建状态和运行目录，`Restart=on-failure` 无法恢复磁盘挂载或父组。只有宿主已有启动顺序保障这两项时才允许开机自动启动。否则使用下节手动启动并在每次开机复核。

## 安装和验收

仅在全新专用节点执行首次安装。以下检查拒绝覆盖已有单元、二进制、配置、运行目录或任何旧 Host 状态。原服务升级走下一节。保留 SELinux Enforcing，本机策略拒绝时核实路径、标签及授权后再继续。

```bash
unit=runisle-native-host.service
file=/etc/systemd/system/$unit
exe=/usr/local/bin/runisle-native-host
conf=/etc/runisle/native-host.json
sock=/run/runisle-native/control.sock
root=/var/lib/runisle-native
[[ "$(systemctl show -p LoadState --value "$unit")" == not-found ]]
for p in "$file" "$exe" /etc/runisle /opt/runisle "$root" /run/runisle-native; do
    [[ ! -e "$p" && ! -L "$p" ]]
done
[[ -f native-host.json && ! -L native-host.json ]]
[[ "$(stat -c %u:%a:%h native-host.json)" == 0:600:1 ]]
mkdir -m 0700 /opt/runisle /etc/runisle
install -m 0500 assets/{firecracker,jailer} /opt/runisle/
install -m 0400 assets/{vmlinux,root.ext4,work.ext4} /opt/runisle/
install -m 0500 assets/runisle-native-host "$exe"
install -m 0600 native-host.json "$conf"
install -m 0644 "$unit" "$file"
if command -v restorecon >/dev/null; then
    restorecon "$file" "$conf" "$exe" /opt/runisle/*
fi
systemd-analyze verify "$file"
systemctl daemon-reload
systemctl start "$unit"
```

已由宿主管理入口保证启动顺序时，最后一条可用 `systemctl enable --now "$unit"`，再执行 `systemctl is-enabled "$unit"`。在本机执行下列核验。套接字归属应为 `root:ClientGID`。服务对每条连接再检查实际对端 UID 是否等于 `ClientUID`，私有状态权限为 `0700`。Host 的身份文件不应随服务重启改变。

```bash
for attempt in {1..30}; do
    if [[ -S "$sock" ]] && systemctl is-active --quiet "$unit"; then break; fi
    sleep 1
done
systemctl is-active --quiet "$unit"
test -S "$sock"
[[ "$(stat -c %a "$sock")" == 660 ]]
[[ "$(stat -c %u "$sock")" == 0 ]]
gid=$(python3 -I -B -c 'import json,sys;print(json.load(open(sys.argv[1]))["ClientGID"])' "$conf")
[[ "$gid" =~ ^[1-9][0-9]*$ && "$(stat -c %g "$sock")" == "$gid" ]]
[[ "$(stat -c %u:%a "$root")" == 0:700 ]]
[[ "$(stat -c %u:%a:%h "$root/host.id")" == 0:600:1 ]]
[[ ! -e installed.sha256 && ! -L installed.sha256 ]]
sha256sum "$file" "$exe" "$conf" "$root/host.id" /opt/runisle/{firecracker,jailer,vmlinux,root.ext4,work.ext4} > installed.sha256
```

让控制面以约定身份[连接 Host](NATIVE_RUNTIME.md#控制面接入与重启)。在节点详情执行探测，核对 Host 身份、KVM、Firecracker、Jailer、模板摘要以及实时可用容量。使用授权的模板创建最小来宾，确认就绪、工作区可读写、实际执行身份及清理结果。若身份不匹配、套接字不可访问或服务反复退出，暂缓接入，检查 `systemctl show -p Result,ExecMainStatus,ActiveState "$unit"` 及本机受限日志。不要扩大 socket 权限。

## 重启、回滚与停止

1. 在节点页进入维护，停止接收新任务。确认正在使用的工作区已保存或已保留故障恢复资产，原有沙箱的清理已核实，父组中无活动 Guest。重启 Host Agent 会对仍由它登记的旧 Guest 执行清理，不能将重启当成透明迁移。
2. 在原接收目录核对 `sha256sum --quiet -c installed.sha256`。执行 `systemctl restart "$unit"`，重做启动后的就绪检查，比较原 `installed.sha256`，再次核对控制面探测、测试来宾和回收结果。使用原清单复核，不能在比对前用新值覆盖它。
3. 升级前在维护窗口保存原二进制、单元、配置、对应资产、工作区及停机状态备份。若新安装未通过核验，保持维护，执行 `systemctl stop "$unit"`。核实无残留写入者后按原文件清单、属主、权限和标签恢复匹配的版本，重新验证摘要，执行 `systemctl daemon-reload` 后按原启动流程核验。已有新版本写入的数据须先评估兼容性，在隔离副本验证旧版恢复。不得原地回滚新数据或跨格式恢复内存快照。确认原 Host 身份和实际来宾均可用后才解除维护。
4. 退役时仅对已核实归属的单元执行 `systemctl disable --now "$unit"`，确认 `systemctl show -p ActiveState --value "$unit"` 返回 `inactive`，socket 消失，专用父组无子组和进程。卸下本次安装的单元文件后执行 `systemctl daemon-reload`，确认 `LoadState=not-found`。仅本次新建且确认无引用的空 cgroup 可用 `rmdir "$cg"` 释放。保留原始 Host 根、`host.id`、恢复盘、快照及数据库和工作区对象，交由各自保留策略处理。

[Rocky 10.3 独立安装与服务重启验收](../reports/native-systemd.md)记录了实际构建、部署、鉴权、清理和未覆盖情形。
