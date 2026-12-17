# 快速开始

## 启动并登录

在 Linux 上准备本机 Docker、Compose 和 Python 3.12+，进入解压后的 `microvm-studio-v3` 目录。以下首次安装示例适用于根分区、Docker 与新状态目录在同一块 ext4 或 XFS 本地盘的主机。若使用其他挂载点、已有安装或同机运行时，先按[单盘操作手册](SINGLE_DISK.md)核实范围。

```bash
bash scripts/check-environment.sh
export RUNISLE_DISK_ANCHOR=/
bash scripts/check-environment.sh --single-disk ../runisle-state
bash scripts/control-plane.sh up ../runisle-state 8080
bash scripts/control-plane.sh check-disk ../runisle-state
bash scripts/control-plane.sh init-admin ../runisle-state demo 'Demo' 'Administrator'
```

打开 `http://127.0.0.1:8080`，使用初始化命令打印的文件中的 `token` 登录。远程访问使用受信任的 HTTPS 域名。 [部署与 HTTPS](DEPLOYMENT.md)

## 导入项目并保存一个可恢复版本

1. 在「项目」中创建目录项目或 Git 项目。记录项目 ID。
2. 在源码所在电脑编译并运行 Connector 的 `inspect`，确认采集范围。目录项目用 `sync` 发布内容，Git 项目用 `git-archive` 和 `git-stage` 暂存后再发布。记下返回的聚合版本 ID。 [Connector 导入命令](CONNECTOR_USAGE.md)
3. 从项目打开「会话」，选择「从保存版本创建副本」。默认使用刚发布的当前项目版本。配置了获准的 Runtime 和已核验镜像时，可在同一流程启动 Guest。 [环境选择与会话](CONTROL_PLANE_USAGE.md#业务-session)
4. 在工作副本中选择「保存检查点」，等待保存操作完成，并记下检查点 ID 和保存代次。从新会话填写这个检查点 ID，可恢复为独立的可写副本。需要续用原副本时，选择「继续工作副本」。 [工作区恢复与导出](CONTROL_PLANE_USAGE.md#备份恢复与导出工作区)

## 连接 Runtime 和 MCP

- 使用 E2B 时，在专用环境安装锁定版 Embed，构建固定模板并验证环境。[同机 Embed 连接和停启](SINGLE_NODE_EMBED.md)使用私有桥和两次显式启动。 [E2B 部署](DEPLOYMENT.md#暂存和启动-e2b-embed)
- 使用 Native 时，配置专用 Linux KVM 节点上的 Host Agent，登记私有 socket、镜像制品和 Guest Agent 摘要，然后在控制台检查提供方能力。 [Native Host 安装](NATIVE_RUNTIME.md#专用-host-agent)
- Streamable HTTP 客户端使用 `http://127.0.0.1:8080/mcp` 或对应 HTTPS 地址及 Bearer 凭据。stdio 客户端运行 `runisle mcp-stdio`，将数据库、对象目录及凭据文件路径配置给进程。用 `tools/list` 确认可用工具。 [两种传输的配置](CONTROL_PLANE_USAGE.md#mcp-客户端接入)

控制面、Guest 实机和部署测试的复验入口见 [验收记录](../reports/acceptance.md)。
