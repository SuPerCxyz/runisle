# 本地 Connector 验证报告

0050 的[实例身份、目录改名与跨会话实测](connector-identity.md)补充了目录授权、重放、撤销和独立环境复用。

2026-12-10 在私有项目副本及合入后的项目目录运行 Go 测试。PostgreSQL 使用版本锁中的镜像和只绑定回环的临时容器；对象目录与各测试的本地文件树均为临时目录。

- 真 Git 测试覆盖 SHA-256 仓库、空分支、detached HEAD、不同 fetch/push 多 remote、本地 URL 改写、凭证脱敏、仅本地提交的 HEAD、stage 与 worktree 内容不同、staged 删除和重命名、未跟踪和忽略文件。测试拒绝未授权的 worktree metadata、配置 include 和对象 alternates。
- 目录预览覆盖 Unicode 和含换行的路径、二进制、可执行位、链接、排除及选择加入缓存文件、重复的清单摘要。HTTP 客户端拒绝跳转到其他 origin。
- `TestPostgresDirectoryConnectorRecovery` 经真实 REST/PostgreSQL/对象存储验证其他租户无法同步，凭证文件没有被写入对象存储，模拟已存块但丢 HTTP 回执后查询原上传并续传，以及重复幂等键取回同一次发布。第二次同步保持原版本和零上传；随后修改同一个分块文件尾部，仅上传 3 字节。显式删除生成 tombstone，改成排除规则的文件保留，在业务 Session 内从固定版本生成工作区、checkpoint 和 tar，核对字节、权限和链接。
- 测试数据库初次启动配置正确后，首轮接入测试暴露对象根权限及 Session client 注册的测试前置。采用服务创建的私有对象目录并注册客户端后，集成通过。

本机 Git 离线归档与恢复由 `TestOfflineGitArchiveRoundTrip` 覆盖。附着、detached 和未出生仓库均重建完整 HEAD、逐字节一致的 `git ls-files --stage -z` 和相同工作树 SHA-256。校验还覆盖私有权限、不复制 remote、拒绝损坏的 pack 并清除不完整目标。已删除但仍在祖先提交的凭证路径、未跟踪/已暂存/已提交的 LFS 指针均被拒绝。

本机归档和恢复在同一父目录私有暂存，通过原子且禁止覆盖的改名发布。`TestGitOutputPublishedOnlyAfterSuccess` 核验取消会清理暂存、最终目录在成功前不可见，以及并发创建的目的目录保持不变。

`bash scripts/test-control-plane.sh` 在合入后通过，测试覆盖 PostgreSQL 两次迁移、前述 Connector 核验，以及当时的控制面、Runtime 协议、Session、环境和矩阵测试。

本轮覆盖目录发布、Session checkpoint 和本机 Git 恢复。Git 对象入平台存储及 Guest 恢复、远端探测和 MCP repository sync 继续跟踪。
