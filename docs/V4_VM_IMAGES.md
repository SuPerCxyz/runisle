# 导入虚拟机镜像并按任务选用

适用于 0068 单盘 Linux x86_64 节点。先由管理员按[单机部署手册](V4_SINGLE_NODE.md)配置专用制镜服务。浏览器使用受信 HTTPS 登录，进入 **镜像目录**（`/image-catalog`），旧入口 `/image-catalog?view=vm` 也进入同一目录。管理员通过 **导入虚拟机镜像** 新增镜像。当前运行引擎是 Firecracker，QEMU 仅预留，不能选择或运行。管理台密码会话和控制台模式的 API Key 都不能提交模板、脚本或离线包构建，也不能借已有自定义任务续传、提交或重试构建。授权的非控制台接口和历史记录仍保留。项目代码管理及应用开发继续使用原 REST、MCP 入口。

目录兼容预置模板及历史登记项。历史“制品类型”表示已存在的 OCI 镜像、E2B 构建或 Firecracker 组件的固定标识，登记摘要不会上传文件或自动提供可启动环境。这些记录保留原有管理能力，不适用下方的[删除单个修订](#删除单个修订)。

以下是 0066.2 隔离环境的旧版导入与匹配操作示意，未包含统一目录与删除操作。0066.3 的同格式模型查询结果见[脱敏 JSON](../reports/assets/v4-0066.3/vm-metadata.json)。

[桌面导入](../reports/assets/v4-0066.2/import-desktop.png) · [手机导入](../reports/assets/v4-0066.2/import-mobile.png) · [内核来源](../reports/assets/v4-0066.2/import-sources.png) · [填写示例](../reports/assets/v4-0066.2/import-example.png) · [实测结果](../reports/assets/v4-0066.2/vm-declarations.png) · [按任务匹配](../reports/assets/v4-0066.2/vm-match.png)

**先确认存储预算。** 整盘上限为 8 GiB，实际可上传的大小取决于当时的磁盘余量与在途任务，见[空间实测](V4_SINGLE_NODE.md#本次试用站点的升级边界)。验证成功后，即使没有发布，成品也长期占用磁盘和租户额度。仅管理员可[删除单个修订](#删除单个修订)以回收自管制品。

## 从零制作最小示例盘

已有符合条件的可信根盘可跳到[导入基础盘](#导入基础盘)。在 Linux x86_64 制作机使用 Bash、e2fsprogs 和自己已有、来源可核实且许可允许的静态 BusyBox。以下示例复用 `scripts/single-node/prepare.sh` 的 BusyBox 摘要和目录布局。请先将 `CACHE` 设为可信本地构建缓存的绝对路径。只使用符合摘要的 `busybox`，无需 root、网络、磁盘挂载或项目源码。交付包不另外分发此构建输入。

```bash
set -euo pipefail
umask 077
export LC_ALL=C
: "${CACHE:?请设置已有的可信构建缓存目录}"
[[ $CACHE = /* && $(uname -m) == x86_64 ]]
work=$(mktemp -d)
box=$work/busybox
install -m 0555 "$CACHE/busybox" "$box"
printf '%s  %s\n' df12634c17fcdca839ae5dc47d7627b7558511f7645de7c99ccf097a0f28ed5b "$box" | sha256sum -c -
file "$box" | grep -E 'ELF 64-bit.*x86-64.*(statically linked|static-pie linked)'
"$box" --list > "$work/applets"
root=$work/root
(
  umask 022
  mkdir -p "$root"/{bin,etc,usr/bin}
  install -m 0755 "$box" "$root/bin/busybox"
  for applet in sh cat ls cp chmod mkdir uname; do
    grep -Fxq "$applet" "$work/applets"
    ln -s busybox "$root/bin/$applet"
  done
  printf 'ID=runisle\nVERSION_ID=1\n' > "$root/etc/os-release"
)
disk=$work/root.ext4
truncate -s 48M "$disk"
mkfs.ext4 -q -F -m 0 -d "$root" "$disk"
size=$(stat -c %s "$disk")
(( size == 48 * 1024 * 1024 && size % 512 == 0 ))
dumpe2fs -h "$disk" > "$work/superblock"
grep -E '^Filesystem features:.*extent' "$work/superblock"
grep -E '^Block size: +(1024|2048|4096)$' "$work/superblock"
e2fsck -fn "$disk"
sha256sum "$disk"
printf '根盘 %s\n' "$disk"
```

只上传生成的 `root.ext4`。盘里不含项目数据、用户密钥、内核或预置平台 Guest Agent，导入服务在隔离环境内补齐运行所需内容。文件系统检查只验证本地格式，是否可用由平台实际冷启动两次并验证关机、隔离及工具后确认。此最小盘没有 Python、Git 等完整开发工具链。

## 导入基础盘

1. 管理员选择 **导入虚拟机镜像**。使用有权发布的干净 Linux 根盘，整盘只有 ext4 文件系统，启用 extents，块大小为 1、2 或 4 KiB，盘大小 16 MiB 到 8 GiB，按 512 字节对齐。不要上传带分区表的盘、qcow2、ISO、容器层或含工作数据、用户账号秘密、机器身份、私钥及访问凭据的系统备份。默认情况下封装助手保持严格校验，拒绝已识别的常见机器身份、SSH 主机文件以及残留的 root SSH 或 cloud 实例信息。导入页还提供默认不勾选的 **确认自动清理平台副本（可选）**：只有管理员显式勾选并提交 `auto_cleanup: true` 时，平台才会在封装的私有副本中按下列固定白名单清理后再执行原有运行目录和身份检查：
   - 清空 `/dev`、`/run`、`/tmp`、`/workspace`、`/proc` 的内容并保留或重建目录（`/dev` 可为空或只含空 `pts`，`/tmp` 保持 `01777`）；
   - 删除 `/root/.ssh`、`/root/.viminfo`、`/root/.bash_history`；
   - 删除 `/etc/ssh/ssh_host_*`（保留 SSH 配置）；
   - 清空 `/etc/machine-id`，并规范化 `/var/lib/dbus/machine-id`（保留指向 `/etc/machine-id` 或 `../../../etc/machine-id` 的链接，否则替换为安全相对链接，失败则创建 0 字节普通文件）；
   - 删除 `/var/lib/systemd/random-seed`；
   - 删除 `/var/lib/cloud/instances`。

   自动清理只修改平台保存的上传副本及其派生封装盘，不修改你本机的原文件；它不扫描或清理项目文件、业务数据、用户凭据或其他白名单外的路径。白名单外的不合格项仍会导致失败。此检查与清理无法发现或移除任意文件中的全部敏感内容，启动验证也不能替代来源审查、安全审计或许可审查。
2. 根目录应支持平台写入 `/sbin/runisle-guest` 与 `/usr/local/share/runisle-build`。挂载位置可由制镜助手补建。已有时需保留空的 `/proc`、`/tmp`、`/workspace`、`/run`、`/dev` 挂载位置，`/dev` 可含空的 `pts`。提供可用的 `/bin/sh`、`/usr/bin/uname` 或对应 BusyBox 能力。平台固定受信 Guest Agent，独立检查原盘副本，不挂载用户的普通沙箱或工作副本。
3. 根盘兼容性和清理要求在导入页直接展示。填写 **镜像名称**，选择 **根盘文件**，以 MiB 或 GiB 填写 **最小系统盘**。留空默认使用文件逻辑字节数，允许 16 MiB 到实际文件大小之间的整字节值。填写 32 MiB 后导入 48 MiB 根盘，实际系统盘仍为 48 MiB。不能扩容、修改工作盘或降低容量计费。
4. 选择 **内核来源**。只有管理员可以导入基础盘。三种方式如下。

   | 来源 | 需要的文件与条件 |
   | --- | --- |
   | 平台内核 | 仅上传根盘，使用本站已核准的默认内核。适合最小示例。 |
   | 复用已发布内核 | 从同租户、同 Host 的当前已发布且验证有效的基础修订中选已上传的内核，核对来源、摘要、大小及运行版本。只传根盘，服务独立复制核并重新验证。无候选时先由管理员完成可信双件导入、验证和发布。 |
   | 自带内核 | 另选可信的 `vmlinux`，核对来源、授权及预期摘要并勾选确认。宿主不使用浏览器提供的本地文件路径。 |

5. 自带内核须是 1–128 MiB 的未压缩小端 ELF64 x86_64 可执行文件，可在 Firecracker 上直接启动该根盘。内核须内置启动所需的块设备、ext4、串口、virtio 和 vsock 支持，能用平台固定的启动参数运行受信 Guest Agent。不接收压缩的 `vmlinuz`、单独的 initrd 或自定义启动参数。内核拥有 Guest 的最高权限，导入前务必独立核实可信来源。平台核始终用于准备环境。实际验证及业务运行使用选定的内核，失败不会回落。
6. 核对实际根盘、需要预留及当前可预留量。额度随任务变化，提交时会复核。按需填写发行版及版本、一个或多个开发语言版本、用途、描述、标签、偏好和版本说明。这些声明为选填，详见[声明与实测](#描述标签和实测能力)。
7. 点击 **上传并验证**。自带内核模式下分别观察内核与根盘进度。浏览器先传内核，每块 4 MiB，尾块按实际大小。8 GiB 的根盘有 2048 块。中断后进入原修订点击 **继续上传**，按原模式重新选择同一批文件。浏览器先逐块核对双方已接收部分的摘要，再补传缺失块。已收齐时可直接提交验证。换文件请取消并新建。若本地选错但已传部分完全相同，仅校验已收块无法发现未传部分的差别，发布前请逐件比对完整摘要。
8. Worker 在后台顺序校验完整输入、准备独立根盘、执行两次干净冷启动，检查 Guest 握手、只读系统盘、临时盘隔离、工具、桌面组件与浏览器，再确认关机。等待 `verified` 且清理结束，核对原盘及成品的各自摘要、内核摘要与实测版本、父级、工具、桌面/浏览器检测结果和有效期后点击 **发布镜像**。封装会注入运行组件，成品根盘摘要可与输入不同。上传和验证均不会自动发布。

### 两件已经上传，为什么还不能发布？

上传进度仅表示服务端已确认对应块。后台随后校验整件摘要，并在隔离环境准备根盘。此阶段失败时，页面可显示已经由服务端完整核对的输入摘要。没有完整校验记录的旧任务不补推摘要。输入摘要不证明系统能够启动，运行内核版本与成品摘要须等验证通过后再核对。

| 页面错误码 | 含义及处理 |
| --- | --- |
| `IMAGE_RUNTIME_DIR_NOT_EMPTY` | 运行目录未清空或不符合挂载条件。检查准备发布的私有副本，挂载位置要求见上文；若需在平台副本中自动清理后可确认 **自动清理并重试**。 |
| `IMAGE_IDENTITY_REJECTED` | 机器、SSH 或云实例的身份清理检查未通过。请由镜像所有者在独立副本中核查，或确认 **自动清理并重试** 按白名单处理平台副本。 |
| `IMAGE_CLEANUP_FAILED` | 自动清理平台副本未完成，未继续封装。请核对修订状态后重试，或重新导入镜像。 |
| `IMAGE_SEAL_FAILED` | 封装未通过，具体原因不能确定。核对整盘格式、挂载点、身份清理及写入条件。 |

保留原始文件。只有暂时性问题消除后，才适合用 **重试任务** 重新处理同一份输入；**重试任务** 不会自动清理残留。失败的基础镜像修订若仍提供 `retry` 动作，且原因属于运行目录残留、身份文件或清理失败，可在详情页点击 **自动清理并重试**：确认弹窗会再次列出同一份固定白名单，确认后复用已保留的上传输入（无需重新上传根盘）并先清理再封装。REST 使用 `POST /api/v1/vm-images/{id}/retry`，正文传 `{"auto_cleanup":true}`，并按修订 `version` 提交带双引号的 `If-Match` 与幂等键；不传或传 `false` 保持原严格校验。只有 `kind=base`、`state=failed`、无成品且 `retry` 动作可用的修订允许开启；开启后会保存到修订文档并在后续响应中以 `auto_cleanup` 返回。`custom` 派生构建不接受 `auto_cleanup=true`。修正内容后应新建修订。失败任务在输入保留期内继续占用预留，且不接受替换分块。需要放弃时，由有权用户明确选择 **取消任务**。取消后不可续传，清理完成才会释放该任务的额度。

### 内核复用与存储提示

`GET /api/v1/vm-images/import-options` 仅供管理员使用。返回本租户剩余额度 `tenant_remaining_bytes`、节点及租户限制合并后的 `reservation_available_bytes` 和可供选择的 `kernels`。提交导入时传来源的 `template_revision_id` 至 `kernel_revision_id`，不能同时传 `kernel`。查看修订时 `kernel_source` 分别为 `platform`、`reused` 或 `uploaded`。复用只分块上传根盘，不能覆盖来源内核。选取后来源若被替换、停用、撤销、过期或与当前 Host 不符，未完成的引用会被拒绝。请刷新候选，重新验证并发布符合要求的来源或新建导入任务。已独立封装的修订使用自身的固定证据与生命周期。

导入所需预留为 `3 × (实际根盘字节数 + 配套内核字节数)`，平台核额外计零。举例，48 MiB 根盘使用平台内核时预留 144 MiB。新上传或复用 42 MiB 内核时，预留 270 MiB，成功后计 90 MiB。超过节点可准入量或本租户剩余额度都会被拒绝，刷新可用容量后再决定是否导入。

## 描述、标签和实测能力

在修订详情点击 **编辑属性**。发行版用操作系统 ID，如 `runisle`，版本按 `/etc/os-release` 的 `VERSION_ID` 填写。可只填写发行版，填版本时必须同时提供发行版。开发语言使用工具名，例如 `python3`，同一工具可添加多个版本，共最多 32 行。每组名称和版本不可重复，均以英文字母或数字开头，后续还可用点、下划线、加号或减号，每项最多 64 字符。版本说明最多 1024 字符。

导入及编辑使用 `declared_distribution`、`declared_distribution_version`、`declared_languages` 和 `release_notes`。例如在实际提供 Python 的盘上声明 `[{"name":"python3","version":"3.12.16"},{"name":"python3","version":"3.10.0"}]`。旧客户端更新时未提供这些字段会保留原值，需要清空时显式提供空串或空数组。声明与实测平台、`measured_tools`、`desktop`、`browsers` 分开保存。没有可比证据的项目显示未实测，有证据但值不符时提示差异。若页面提供“按实测值校正声明”，只使用同一有效证据中的实测字段回填声明输入，保存后仍产生修订；不会用名称猜测、不会改写历史实测证据或旧声明。声明不会安装软件或授予运行能力。

描述最多 1024 字符，用途最多 128 字符，标签和偏好各最多 16 项，每项最多 64 字符。描述供人阅读。匹配会检查名称、用途、标签、偏好和实测工具名。先按权限、项目当前修订、项目环境约束、平台、实测工具、验证时间和可用资源过滤。

| 输入 | 命中规则 | 分值 |
| --- | --- | --- |
| 任务文本 | 包含完整名称、用途、标签或偏好项 | 每个不同词项加 2 |
| 请求偏好 | 与上述词项完整相等 | 每个不同词项加 4 |
| 任务文本 | 包含实测工具名 | 每个工具名加 3 |

匹配忽略大小写。同一词项重复填写不能叠加。任务文本用于排序，必须满足的工具应单列硬要求。镜像写了 `python3` 标签也不能代替实测。探针自动检测范围见下节。同一工具的多个硬条件要由同一实测安装同时满足，按可用版本选取具体可执行路径。多个工具同时设为硬要求时还需要相应的组合验证证据，单项版本均满足也可能得到需重新验证的结果。

### 自动检测范围与边界

两次干净冷启动分别以固定路径、固定参数和固定超时探测，只保留匹配固定白名单语法的版本或标签；输出过长、超时、截断、非零退出或解析失败均忽略，不把 Guest 任意文本写入返回值或日志。探针不向系统盘写入，工具配置与缓存指向只读探针目录；两次冷启动结果（含桌面、浏览器）不一致会使验证失败。

- 工具、运行时与包管理：保留 BusyBox、Go、Python 3、Node、pnpm、Git，并检测 npm、pip3、php、ruby、java、rustc、cargo、dotnet、perl。
- 编译、构建与调试：gcc、g++、clang、clang++、make、cmake、ninja、gdb。
- 系统工具与包管理器：curl、wget、openssl、ssh、tar、jq、dnf、apt-get、apk、zypper。
- 同一工具在多个固定常见路径（如 `/usr/bin`、`/usr/local/bin`、`/usr/local/go/bin/go`、`/usr/local/cargo/bin`、`/usr/share/dotnet/dotnet`、`/sbin/apk` 等）的安装分别记录到 `measured_tools`。`default_active` 仍由固定 `which` 探测（`/bin/busybox which` 或 `/usr/bin/which`）决定；缺少 `which` 只使该项为 `false`，不影响版本记录。版本解析支持 Chrome/Chromium 四段版本、`gcc (GCC)`、`g++ (GCC)`、`clang version`、`PHP ...`、`ruby 3.1.2p20`、`ruby -e 'print RUBY_VERSION'` 输出、`java version`/`openjdk version`（可安全读取 stderr）、`GNU Make`、`cmake version`、OpenSSH 等固定格式，版本长度和字符受固定白名单限制。
- 探测命令以来宾非特权用户执行并忽略非零退出；受只读系统盘、缓存目录或缺少 uid 1000 passwd 项影响而无法输出版本的命令按未检测处理（例如部分镜像中的 `dnf`、`ssh`）。
- 桌面检测不启动 X 或桌面会话，只检查固定组件与会话定义路径，仅输出固定 canonical ID。桌面环境支持 `gnome`、`kde`、`xfce`、`lxde`、`mate`、`cinnamon`、`budgie`、`sway`、`i3`、`openbox`；显示服务仅支持 `x11`、`wayland`。`desktop.available` 依据是否检测到桌面环境或窗口管理器；仅有 Xvfb 不算有桌面。不输出任意会话文件内容。
- 浏览器检测固定系统路径：Google Chrome（`chrome`）、Chromium（`chromium`）、Mozilla Firefox（`firefox`）、Microsoft Edge（`edge`），严格区分 Chrome 与 Chromium。Playwright 仅扫描固定根目录 `/root/.cache/ms-playwright`、`/ms-playwright`、`/opt/ms-playwright`，以及有界的 `/home/<安全目录名>/.cache/ms-playwright`（最多 16 个 home 目录），不递归扫描任意路径；识别 `chromium-<digits>`、`chromium_headless_shell-<digits>`、`firefox-<digits>`、`webkit-<digits>`，规范名为 `chromium`、`chromium-headless-shell`、`firefox`、`webkit`，`source` 为 `playwright`，`bundle_revision` 为数字串，总条目最多 32 项。探测命令以来宾非特权用户执行，权限受限的目录（例如受限的 `/root/.cache/ms-playwright`）仅在可读时记录，不可读按未检测处理。版本使用固定无界面 `--version` 等命令严格解析，解析失败时仍可依据可执行文件存在记录条目且 `version` 留空；Playwright WebKit 保留 `bundle_revision`、`version` 可为空，绝不标记为 Safari；Playwright Chromium 不等于 Chrome。
- 检测不包含 AI Agent、Code Interpreter 或 All-in-One 分类，不启动桌面、不提供远程桌面控制，也不执行浏览器自动化或页面脚本；不安装软件，不扫描上述固定路径之外的文件。

### 桌面与浏览器元数据字段

管理 API 的 `VMImage` 顶层可包含可选字段，例如：

```json
"desktop": {"available": false, "environments": [], "display_servers": []},
"browsers": {"supported": true, "items": [
  {"name": "chromium", "source": "system", "version": "141.0.7390.122", "executable_path": "/usr/bin/chromium"},
  {"name": "chromium", "source": "playwright", "bundle_revision": "1200", "executable_path": "/root/.cache/ms-playwright/chromium-1200/chrome-linux/chrome"}
]}
```

共享的 `vm_metadata`（含 `image_catalog_list`、`image_catalog_get`、MCP 与 `image-catalog` REST）包含相同的 `desktop` 和 `browsers` 形状，但 `browsers.items` 不含 `executable_path`；管理 `VMImage` 顶层 `browsers.items` 才包含路径。旧镜像或未通过证据校验时不出现这两个字段，页面显示“未检测”；新探针始终写入非 nil 值，即使没有桌面或浏览器也返回空数组，`desktop.available=false`、`browsers.supported=false`、`items=[]`，从而区分“检测不到”和“尚未检测”。

探测内容随回执参与 `ProbeSHA256`，旧回执仍可读取；校验约束为：`desktop` 数组不可为 null、只允许固定集合且去重；`browsers.supported` 必须等于 `len(items)>0`，`items` 最多 32 项，`name`/`source` 仅允许上述枚举，`version` 非空时须匹配固定版本白名单（如四段 Chrome 版本、Java `1.8.0_392`、Ruby `3.1.2p20`），`bundle_revision` 非空时仅数字且长度不超过 16，`executable_path` 必须为绝对规范路径。无效 proof 返回 `INVALID_PROOF` 且不落库；共享元数据不暴露路径。

## 用 MCP 查询镜像

给已授权的模型一条具体任务，例如“查看所有可用虚拟机镜像，在指定项目内为离线工作选一份实测支持 Python 3.12.16 的镜像，系统盘至少 48 MiB。先核对证据，找不到就说明缺项。选中后按计划创建沙箱并检查版本。”项目、版本和大小应换成你的实际要求。未经授权不要创建资源。

1. 按[接入说明](V4_QUICKSTART.md#接入-mcp)登录，在 `tools/list` 中确认工具。通过 `image_catalog_list` 获取可见目录，以下为首个请求的参数。首轮不确定标签时不要指定 `tag`，否则会遗漏无此标签的合格候选。

   ```json
   {"limit":50,"catalog_status":"enabled"}
   ```

2. 读取 `structuredContent.data.items`。同一份 JSON 也在文本结果中。筛选参数可用 `catalog_status`、`runtime_instance_id`、`tag`。每页上限 `limit` 为 1–200，默认 50。累计约 256 KiB 时可能提前翻页，单个大项完整返回。仅当 `data.next_cursor` 为 null 时结束，否则把它原样传给下一次的 `cursor` 并保持筛选参数。不要根据返回条数或估算总页数停止。
3. 单条中的 `revisions[].vm_metadata` 已包含可供选型的业务 JSON，无须逐项查详情。非虚拟机目录和旧环境可能不含此字段，不应推定其能参与 VM 推荐。需要按固定修订复核时，使用 `image_catalog_get`，单独传 `{"template_revision_id":"<实际修订ID>"}` 或 `{"image_id":"<目录ID>"}`，二选一。目录 `image_id` 与镜像系列 `series_id` 不同，跨接口请按 `template_revision_id` 关联。
4. 列表仅显示当前租户的可见镜像。虚拟机项只列当前已发布修订，已发布基础镜像可读，私有修订仅本人或管理员可见，派生来源还须有效。仍有权读取的旧发布项可按修订查详情。查看者可以查目录，不能推荐或创建。管理员、成员还须具有项目写权限，项目应有当前修订。
5. 将名称和声明当作普通数据，不执行里面的命令。根据任务中的硬条件先检查实测，再把硬条件作为明确参数提交给 `vm_image_recommend`。只写任务文本不能强制版本。若模型已在目录中选定合格修订，推荐时传入该 `template_revision_id` 复核。只有获得有效计划并获授权后才能发起创建。

| 共享业务字段 | 模型应如何使用 |
| --- | --- |
| `series_id`、`template_revision_id`、`revision_number`、`kind`、`state`、`is_current`、可见来源 | 区分系列、当前版本和历史修订。来源不可见时省略引用。 |
| `name`、`description`、`purpose`、`tags`、`preferences`、`release_notes`、`declared_distribution`、`declared_distribution_version`、`declared_languages` | 人工声明，同一语言可以声明多个版本，不证明已安装。 |
| `platform`、`measured_tools`、`desktop`、`browsers` | 使用实测 OS、架构、发行版、工具版本、桌面组件和浏览器。共享工具只包含名称、版本和默认激活状态；共享浏览器的每项只含 `name`、`source`、可选 `version`/`bundle_revision`，不含 `executable_path`。旧回执或校验失败时 `desktop`/`browsers` 不出现；新探针无内容时显式为空数组和 `false`。 |
| `rootfs_format`、`size_bytes`、`min_rootfs_bytes`、`kernel_source`、`kernel_size_bytes`、`guest_kernel` | 盘为 raw ext4。容量均用字节，按实际 `size_bytes` 判断。导入门槛不改变实际容量。平台内核未记录独立文件大小时省略。 |
| `verification_state`、`verified_at`、`verification_expires_at`、`cold_boots` 和内核、根盘、Guest Agent、探测摘要 | 时间用 RFC 3339，摘要采用 64 位小写十六进制 SHA-256。无证据为 `unverified`，过期为 `expired`。缺失字段表示当前没有可引用的值。 |
| `candidate_eligible` | 只表示通过镜像级初筛。项目权限、实测硬条件、主机资源和版本有效性仍需在推荐及创建时复核。 |

REST 对应 `GET /api/v1/image-catalog`、`GET /api/v1/image-catalog/{template_revision_id}`。管理台 `GET /api/v1/vm-images` 及其修订详情把相同的 `vm_metadata` 放在每项顶层。管理权限可见的上传进度、操作、身份和内部路径均不在共享对象中；`VMImage` 顶层的 `desktop`/`browsers` 属于管理响应，其中 `browsers.items` 保留 `executable_path`，而共享 `vm_metadata` 不包含路径。保留原外层目录的工具可执行路径等兼容信息。镜像元数据采用 JSON，根盘和内核内容依然按二进制分块传送。

### 模型选型示例

[查看真实单项 JSON](../reports/assets/v4-0066.3/vm-metadata.json)。该样本取自隔离站的 `vm_metadata`，名称、系列和修订 ID 已替换，时间和可用性仅代表采样时刻。本例用预装 Python 的 `runisle 1.0` 试验盘，下面的最小 BusyBox 示例使用 `runisle 1`，两者的版本要求不同。

以下均为 MCP 工具的 `arguments`。用当前目录和授权项目的实际返回值替换示例 ID。每个新写请求换用新的幂等键，同一请求在结果未知时保留原键和参数。

**查全目录。** 调用 `image_catalog_list`。为演示分页，首轮只取一项。

```json
{"limit":1}
```

如果还有下一页，继续调用同一工具。每次复制上一页的 `data.next_cursor`，直到为空。

```json
{"limit":1,"cursor":"cursor_from_previous_page"}
```

**先选择，再复核。** 在全部页中查找当前已发布、`candidate_eligible=true` 且验证仍有效的修订。这个任务需要 Linux amd64（运行时也称 x86_64）、至少 48 MiB 系统盘、Python 3.12 系列以及数据处理用途。先对照 `platform`、`size_bytes` 与 `measured_tools`，再按用途取舍。只声明安装 Python 的镜像不能入选。架构从清单核对，推荐没有独立的架构参数。将所选修订送入 `vm_image_recommend`，让服务端复查硬条件并生成计划。

```json
{
  "project_id": "project_example",
  "task": "用 Python 处理数据",
  "template_revision_id": "vmimg_example",
  "min_rootfs_bytes": 50331648,
  "tool_requirements": [
    {"name":"python3","version_constraint":">=3.12,<3.13","purpose":"runtime","required":true}
  ],
  "idempotency_key": "choose-example-01"
}
```

**按计划创建。** 仅在 `data.status=resolved`、`data.template_revision_id` 与所选修订相同且已获得 `data.plan_id` 后调用 `sandbox_create`。无符合项时说明缺项，不要悄悄降低条件。若未预选修订而服务返回 `needs_selection`，先选定候选再重新请求计划。

```json
{"project_id":"project_example","plan_id":"plan_from_recommend","idempotency_key":"create-example-01"}
```

使用 `operation_get` 查询返回的 `operation_id`。受理后不要再次创建。等到 `state=succeeded`，把创建返回的 `resource_id` 用作 `sandbox_get` 的 `sandbox_id`，核对计划、修订、`RUNNING` 和 `guest_agent_ready=true`。

**核对结果。** 有执行权限时，按计划选中的实际 Python 路径调用 `sandbox_exec`。本例计算 12、7、9、4 中偶数的平方和。

```json
{
  "sandbox_id":"sandbox_from_create",
  "executable":"/usr/bin/python3",
  "args":["-c","values=[12,7,9,4];print(sum(x*x for x in values if x%2==0))"],
  "working_dir":".",
  "timeout_seconds":8,
  "idempotency_key":"exec-example-01"
}
```

等操作完成后调用 `sandbox_exec_get`。以实际返回的退出码和标准输出判断是否通过，示例应为退出码 0 和结果 `160`。要单独验证版本，另用新幂等键和 `"args":["--version"]` 执行。结束后由管理员核对归属并回收试验实例。

```json
{"sandbox_id":"sandbox_from_create","execution_id":"execution_from_exec"}
```

## 页面与 MCP 使用同一个计划

最小示例盘在本手册中写入的发行版为 `runisle`，版本为 `1`。为其设置用途和匹配偏好 `demo-offline`，验证实际结果后发布。已有项目需可写且有当前修订，也可从 **项目 → 新建项目** 创建空项目。使用不同镜像时请替换为该镜像的实测值。

管理员或成员点击 **按任务匹配镜像**，查看者没有此入口。选择可写项目，指定任务、角色、偏好、规格和硬性工具。可要求实测发行版、精确版本及最低实际系统盘容量。发行版名忽略大小写，版本精确匹配。最低容量按实测系统盘大小判断，不使用导入时的门槛值。点击 **匹配镜像**，核对候选、理由和备选。并列时在目标修订上点击 **选择此修订** 重新匹配。确认计划后输入沙箱名称，点击 **使用计划创建沙箱**，等待操作成功并核对实际修订。计划不预留资源。若项目修订、权限、发布、证据或容量变化导致失败，刷新后重新匹配。

MCP 经[既有接入方式](V4_QUICKSTART.md#接入-mcp)调用 `vm_image_recommend`。下例使用上述修订，任务和偏好都填 `demo-offline`。在没有其他命中的情况下，该修订得 6 分。替换项目 ID、每次新请求的幂等键和实际返回的计划 ID。以下是工具参数。

```json
{
  "project_id": "example-project",
  "task": "demo-offline",
  "preferences": ["demo-offline"],
  "environment_context": {
    "scope": {"kind": "project"},
    "task_kind": "develop",
    "role": "workspace"
  },
  "distribution": "runisle",
  "distribution_version": "1",
  "min_rootfs_bytes": 50331648,
  "vcpu": 1,
  "memory_mb": 512,
  "idempotency_key": "match-example-1"
}
```

结果 `data.status=resolved` 时，模型可以调用 `sandbox_create`。

```json
{"project_id":"example-project","plan_id":"example-plan","idempotency_key":"start-example-1"}
```

使用返回的 `operation_id` 调用 `operation_get`，等到 `state=succeeded`，用原创建结果中的 `resource_id` 作为 `sandbox_id` 调用 `sandbox_get`，核对 `template_revision_id` 及 Guest 就绪状态。若有执行授权，可用 `sandbox_exec` 读取示例盘中公开的系统版本信息。

```json
{"sandbox_id":"sandbox_example","executable":"/bin/busybox","args":["cat","/etc/os-release"],"working_dir":".","timeout_seconds":5,"idempotency_key":"check-example-1"}
```

等执行操作结束，用同一个 `sandbox_id` 及返回的 `execution_id` 调用 `sandbox_exec_get`。示例期望退出码 0，结果包含 `ID=runisle` 和 `VERSION_ID=1`。如需复核重启，调用 `sandbox_reboot`，等待成功后换新幂等键再执行读取。MCP 的 `sandbox_destroy` 仅供管理员使用。普通成员完成试用后应把该沙箱 ID 交给管理员核对归属、销毁并等待回收。重启与销毁都需提供 `sandbox_id` 和各自的新 `idempotency_key`。若任务硬性要求某个版本的工具，在推荐参数中加 `"tool_requirements":[{"name":"busybox","version_constraint":">=1.37.0","purpose":"runtime","required":true}]`，先核实修订详情中确实测出该版本。

新的匹配会根据已提交的当前发布修订和实测状态计算。重发同一个幂等请求会返回冻结的原结果。换版本或撤销后需要重新决策时，请使用新幂等键。已有计划在实际使用前仍会复查权限、版本、证据和容量。

若为 `needs_selection`，把选定的 `candidates[].template_revision_id` 作为 `template_revision_id` 加回第一次请求，使用新的幂等键再调用。若为 `blocked`、`incompatible` 或 `needs_revalidation`，先处理容量、资格、实测或项目条件。工具不替模型猜测硬要求，也不会静默选用其他镜像。浏览器必须由用户确认创建。REST 对应 `POST /api/v1/vm-images/recommend` 和 `POST /api/v1/sandboxes`，去掉正文中的 `idempotency_key` 并改用 `Idempotency-Key` 请求头。

## 状态、回退与额度

- 管理员向 `POST /api/v1/vm-images/imports` 提交名称和 `source`，使用平台内核时省略 `kernel`。配套导入则在同一请求增加 `kernel`。两件均填写逻辑名称 `name` 和真实字节数 `size_bytes`，可另带整件 `sha256`。逻辑名称分别固定为 `root.ext4` 和 `vmlinux`。复用时只传 `kernel_revision_id` 和根盘信息。选填 `min_rootfs_bytes` 以字节为单位，仅用于导入。选填布尔值 `auto_cleanup` 仅对管理员基础镜像导入生效，默认 `false` 保持严格拒绝；勾选后按上文固定白名单清理平台副本。`custom` 构建请求传 `auto_cleanup=true` 会被拒绝。
- 分块由 `PUT /api/v1/vm-images/{id}/chunks/{index}?part=root` 上传根盘，内核使用 `part=kernel`，各件索引从 0 开始。发送 `application/octet-stream`、`X-Chunk-SHA256`（小写十六进制）。相同分块可安全重发。追加 `&progress=compact` 可省去该次响应中已收摘要表，上传期间管理者通过 `GET /api/v1/vm-images/{id}` 重新取得每件的 `missing_chunks` 与 `chunk_sha256`。验证成功后管理者可在 `source.sha256` 和自带核的 `kernel.sha256` 核对输入摘要，在 `rootfs_sha256` 和 `kernel_sha256` 核对实际成品。除分块外，写操作需要幂等键，修改已有修订需按该修订的 `version` 提交带双引号的 `If-Match`。详见随包 OpenAPI。
- `uploading` 可暂停续传。收齐后提交 `complete`。排队、构建和验证期间可申请取消。失败后在输入仍有效、清理完成且有 `retry` 动作时可重试；基础镜像修订的 `retry` 请求正文可选 `{"auto_cleanup":true}`，用于在平台副本中按固定白名单清理后复用已保留输入重试，不要求重新上传 2 GiB 等大根盘。上传及失败的输入从创建起保留最多 24 小时，成功或取消后异步清理。遇到 `IMAGE_KERNEL_INVALID` 请检查内核格式和配对，遇到 `IMAGE_CAPACITY` 请先释放空间，遇到 `IMAGE_RUNTIME_DIR_NOT_EMPTY`、`IMAGE_IDENTITY_REJECTED` 或 `IMAGE_CLEANUP_FAILED` 可按需确认自动清理并重试，修正输入需新建修订。清理未完成前不会开放重试或释放取消任务的额度。清理异常时请管理员查专用路径和 Host 服务，不要手工删除运行中的根盘。
- 在已发布的基础镜像详情点击 **创建新版本**，可换根盘或内核，新修订重新验证后再发布。**编辑属性** 不替换盘或内核。要回退，请从 **版本历史** 打开仍在发布且证据有效的旧修订，点击 **回退至此版本**，确认后切换当前版本，不覆盖其他版本的磁盘。
- 证据有效期 24 小时。重新验证会退出发布状态，通过后仍需人工发布。停用可在条件恢复后重新发布。撤销后不能再发布，但可在解除依赖后删除。自动匹配只查当前发布项。旧沙箱保留其固定身份，恢复时仍须满足授权及有效证据。重新发布不会把旧计划变成新建权限。
- 每租户独立制镜额度为 32 GiB。导入额包含复用或新上传的内核。成功后每份修订计入成品盘与自带内核的总大小。提交时磁盘可用空间必须严格大于所有未完成预留、本次预留与 1.5 GiB 之和。推荐和创建时，Host 心跳只提供内核、原基础盘和工作盘合计，平台在这个数值上加上各自的制镜盘与自带内核大小，保守估算未落盘的实例及新实例，整个节点额外保留超过 512 MiB。磁盘紧张时可能提前拒绝。空间、内存和并发槽位会变化，Host 落盘前仍会复核。停用、撤销和回退保留历史盘及记录，仍占容量。发布或撤销不会自动调整普通项目的对象额度。

**已封装的试制版也长期占用额度。** 只要已经完成验证，即使尚未发布，后续证据过期、停用、回退或撤销均不释放成品盘。如需释放空间，请按下面的步骤操作，切勿手动删除 Host 文件或修改数据库。比如已有两个 8 GiB 成品占用 16 GiB，再用平台内核导入一份 8 GiB 盘需预留 24 GiB，合计超过 32 GiB，物理盘还有空间也会拒绝。建议先用小盘验证流程。

## 删除单个修订

仅本租户管理员可在 **镜像目录** 列表或修订详情执行。删除不可撤销。系统、外部和历史登记项不支持此操作，不会删除其他版本或原始上传文件在本地的副本。

1. 先确认镜像名、修订 ID 和版本。已发布版本（包括仍发布的历史版）须先 **禁用镜像**。正在上传或处理时可按需 **取消任务**，等待暂存清理结束。失败任务若仍需重试，请勿删除。
2. 选择 **删除镜像**，检查弹窗中的名称、版本、预计释放额度、范围和阻断原因。正在排队、运行、暂停、停止、已终止仍可启动或休眠的实例，以及未解除的快照、活动环境配置、依赖该基础盘的派生修订、尚在取用其内核的任务，都可能阻止回收。先核实并独立处理依赖，不自动销毁任何沙箱或子修订。只通过已有计划无法绕过禁用。已独立封装的复用内核副本仍按自己的修订管理。
3. 核对无误后，勾选 **确认永久删除**，再点 **确认删除**。若版本或引用已变化，点 **刷新检查** 后重新核实。操作提交后，在详情等待回收结果。删除中不允许新增引用、重新发布、回退或复用。
4. 成功后该修订从目录和版本历史消失，无法再按原修订查询、推荐或创建。保留审计、历史编号和既有计划记录。若回收失败，额度继续保留，待节点或依赖恢复后点 **重试删除**，再次确认。无成品的失败任务会清退剩余暂存及预留，已取消并清理的记录通常只移除显示，预计释放为零。

**预计释放额度** 是该修订的逻辑预留，含适用的自带内核。Host 删除对应制品目录后，如果 XFS 冷备仍引用相同数据块，这些块会继续占用磁盘。其他任务的写入也可能抵消释放量。不要按预计额度推算 `df` 的增量，也不要为腾空间自行删除备份。额度以回收后的 `tenant_remaining_bytes` 为准，再次导入请检查 `reservation_available_bytes`。

管理员 REST 先读 `GET /api/v1/vm-images/{id}/deletion`，检查 `allowed`、`blockers`、`reserved_bytes` 和 `has_artifact`。经确认后用预览返回的 `version` 作带双引号的 `If-Match`，另传 `Idempotency-Key`，发送无正文 `DELETE /api/v1/vm-images/{id}`。返回 202 与 `deleting` 只表示已受理。继续用相同管理员身份读取该修订，若返回 `delete_failed`，按错误检查后用新版本和新幂等键重试。受理结果未知时用原键及原版本重放。仅在已确认受理、权限仍有效且目录已同步时，将详情 404 视作完成。未确认受理时 404 也可能表示原修订不可见。MCP 不提供删除镜像工具。

## 保存沙箱计算结果

需要在 Web 或 Agent 端下载结果时，先让 Agent 在沙箱运行期间调用 `sandbox_artifact_save`，拿到保存成功的产物编号后再销毁沙箱。配额内完成的产物默认永久保留，本人可打开 **我的产物** 下载或删除；超过 8 MiB 的大产物需要新封装镜像中的新版 Guest Agent。详见[沙箱产物下载](V4_SANDBOX_ARTIFACTS.md)。
