# TestRun 工作区隔离与分配验证

2026-12-12 在独立 PostgreSQL 17.12 上验证迁移 `0033` 和 Native 分配事务。TestRun 创建者拥有各 attempt 的工作区和派生环境计划。项目成员仍可按现有项目权限读取运行及其产物。每次预留 Sandbox 写租约时，从已保存的 run、cell、attempt 和 component 确认所选计划、工作区及 checkpoint。工作区提交、租约预留与首次启动分别使用当前授权、项目状态及固定的计划和目标版本。升级时用服务端记录回填历史所有者，无法唯一证明的归属会使迁移回滚。

| 验收 | 结果 |
| --- | --- |
| 所有者 | 通过 REST 读取文件、checkpoint 和派生计划，取得并释放写租约。三引擎 Native 协议夹具、重试、取消和回收通过。 |
| 项目成员及外租户 | 同项目编辑者与同租户其他管理员不能读取或租用 attempt 工作区，也不能读取派生计划。外租户不可读。项目授权仍允许下载 TestRun 产物。 |
| 归档先提交 | PostgreSQL 确认写事务因项目行锁等待。TestPlan 归档提交后返回 `ENVIRONMENT_REVALIDATION_REQUIRED`。新增工作区数为零。 |
| 目标更新先提交 | 更新提交在 Sandbox 预留前时，新增 Sandbox 和写租约数为零。更新提交在预留后、Guest 派发前时，子操作失败，释放未使用的写租约，Provider 未收到创建。 |
| 撤销先提交 | 运行创建者的凭证被撤销后，Sandbox 预留返回 `AUTH_REQUIRED`，TestRun 报受阻，写租约数为零。已预留但尚未派发时同样阻止启动并释放租约。 |
| 旧库升级 | 用 `0031` 源码生成实际运行和产物后迁移两次。14 个历史 attempt 工作区按运行操作所有者回填，1 个普通工作区保持共享，37 条原产物记录校验一致。 |
| 冲突与重试 | 已有所有者不同、派生计划缺失、同一旧工作区由两个运行声明的三种情况均回滚，迁移版本和工作区权属保持原值。普通私有工作区保持原所有者。移除测试冲突记录后连续运行两次通过。 |
| 在途恢复 | 由 `0031` 服务生成两个持久化的子创建操作，一个仍待派发，一个已派发且未记录回执。`0032` + `0033` 升级后新 worker 使用原创建身份分别完成工作区物化、对账和清理，Provider 未重复创建，两个写租约均释放。 |
| 累计预算 | 真实 `0032` 数据升级到 `0033` 后历史计时值一致。组合回归覆盖在途当前 TestRun 保活、已过期尝试、操作恢复、REST/MCP 预算策略及旧定时删除。 |

```bash
go test -race -p 1 -count=1 -v ./internal/platform ./internal/httpapi \
  -run '^TestPostgres(TestRunAllocationCAS|TestRunLeaseExhaustionAndFencing|NativeMatrixProduct|BrowserProviderProduct|NonGitTestMatrix|RuntimeBudget|ScheduledDeletionRESTMCP)'
```

上述定向验收使用独立的 `RUNISLE_TEST_DATABASE_URL`。Native 和远端浏览器使用协议夹具，数据库、授权、队列和 REST/MCP 走真实产品路径。真实多镜像与三引擎的 KVM 既有证据见 [Native 多镜像测试](native-dag.md)。迁移只回填可由同租户、项目、固定版本和派生计划唯一核对的历史记录。
