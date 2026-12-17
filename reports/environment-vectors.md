# 会话切换与环境选择复验

2026-12-12。隔离 PostgreSQL 17.12，REST、MCP 真实入口，专用临时对象目录。环境执行用例使用测试进程内的 E2B 协议夹具，自动检查点使用带真实临时文件的 Native 接口夹具。单独列出的 Chromium 用例使用构建后的控制台。这里不把测试提供方当成真实来宾。

| 向量 | 实际验收 |
| --- | --- |
| PE-014 | REST 上传草稿并持租约编辑，MCP 以旧绑定版本切换主项目，版本仅前进一次。重用旧版本被拒。核对替换与绑定两条审计、工作副本代次与内容摘要。Chromium 在切换后显示“有变更”和“未保存”，确认未隐式创建检查点，390 像素无横向滚动，解绑和关闭可用。 |
| PE-016 | 同一项目的单测工作副本选择 Go，端到端测试运行器选择 Node。此后执行 Python 分析成功，原两条绑定和选择来源均未变，保留六条历史。 |
| PE-021 | 发布八次锁文件变更，逐次比对实际依赖指纹。旧成功记录无法覆盖变更，自动选择返回 `needs_revalidation`，无新执行历史。 |
| PE-024 | 已获授权的成员成功解析并打开固定方案，再在专用库撤销该成员的项目权限。REST 读取旧方案返回 404。以原键重放、新键打开已失权方案、打开不存在方案均返回 HTTP 200 和 `blocked`，MCP 状态均为 `needs_selection`。剔除会话与解析请求标识后逐字段一致，未增加操作、沙箱、计划或工作副本。 |
| PE-029 | 单工具继续使用独立探测。多命令工具要求同一镜像探测中记录确切的版本、绝对路径和执行回执。当前联合命令固定为 `/usr/bin/node /usr/bin/pnpm --version`。主版本、路径或探测不一致，以及仅各自安装但未验证组合的 Node 与 Python 均不能自动执行。旧镜像缺少联合证据时需重新探测再选择环境。固定 Playwright 引擎由独立浏览器探测验证，不作为另一条 CLI 工具加入。 |
| PE-040 | 使用不同请求标识和幂等键，向同一个操作重投同一终态。核对私有和共享工作副本各自的完整历史行与绑定版本快照，重投不改首条事实，不推导默认环境。此项直接覆盖服务写入层和数据库唯一约束。 |
| PE-042 | 在自动保存导出中故意阻止回执，等到期限后检查 Native 停机回执、保留的最新未确认文件、`SAVE_FAILED_RETAINED`、MCP 与审计。对旧检查点实际导出 TAR，仅包含旧字节，排除敏感样本。保存级别为 `saved_local`，未证明跨节点复制。另见[自动保存实机证据](automatic-checkpoint.md)。 |

[环境场景](../internal/httpapi/environment_vectors_integration_test.go)及[会话切换](../internal/httpapi/sessions_integration_test.go)与关联回归首轮 `-race` 七项通过，平台包 1.565 秒，HTTP 包 32.238 秒。加强工具路径检查和[保存失败时的字节核对](../internal/httpapi/automatic_checkpoint_integration_test.go)后，复测三项通过，平台包 1.045 秒，HTTP 包 20.576 秒。`pnpm --dir frontend typecheck`、构建和 Chromium 定向测试通过，单项 2.3 秒。构建仍有入口分块和混合导入提示。

仅在专属测试数据库设置 `RUNISLE_TEST_DATABASE_URL` 后复验。浏览器脚本自行创建临时 PostgreSQL 和测试用户。

~~~bash
go test -race -count=1 -p 1 ./internal/platform ./internal/httpapi \
  -run '^(TestVerifiedToolCombinations|TestPostgresEnvironmentHistoryPrivateScopeAndTie|TestPostgresEnvironmentHistoryRanksVerifiedBuilds|TestPostgresEnvironmentSelectionVectors|TestPostgresEnvironmentDirectoryExecutionAndRevocation|TestPostgresSessionOpenLaunchesAndContinuesWorkspace|TestPostgresSessionRESTMCP|TestPostgresAutomaticCheckpointRecovery)$'
bash scripts/test-console.sh tests/management-console.spec.ts -g 'open, continue, rebind and close a business session'
~~~
