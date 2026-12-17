# 受控 Git 推送专项验收

本轮在隔离工作目录运行真实 PostgreSQL、RunIsle REST、MCP Streamable HTTP、Chromium 和独立的 Git 2.53.0 接收端。测试仓库由 Go 测试在专属临时目录创建，输入是合成 SHA-256 Git 对象。测试使用临时 TLS 服务和 Git 自带的 `receive-pack --stateless-rpc`。仅测试进程持有该回环 TLS 服务的信任配置。生产服务没有测试路径或 TLS 覆盖。没有对任何用户仓库、项目 Git 历史或外部仓库执行推送。

| 场景 | 实测结果 |
| --- | --- |
| 协议解析 | `TestGitReceivePackets` 通过，校验恶意长度、重复字段、非法对象格式与分支结果 |
| PostgreSQL 与 worker | `TestPostgresRepositoryPush` 的 13 个子场景通过，合计 3.10 秒 |
| API 与 MCP | `TestPostgresRepositoryPushTransports` 通过，4.10 秒。在 API 预览和批准，MCP 发起推送，API 以相同幂等键取回同一操作，服务端只执行一次更新 |
| 管理台 | `TestPostgresRepositoryPushConsole` 通过，8.88 秒。其中 Chromium 1 项通过，Playwright 4.6 秒。覆盖重新登录、撤销、390 像素宽度、执行、状态恢复、操作详情和 Git 分支核验 |
| 竞态检测 | 以上全部在一次 `go test -race` 运行，包总耗时 17.151 秒，无竞态报告 |
| 前端 | 类型检查和生产构建通过。既有大体积入口分块与环境配置页面混合导入警告仍存在 |

13 个场景分别覆盖确认发布、丢回执后凭据轮换和只读复核、入队取消、派发标记提交后进程中断、目标提交变化、凭据撤销、授权到期、远端拒绝、存储配额、入队后轮换、审批后轮换、成员降权、worker 租约耗尽。核验了 Git 分支提交、暂存对象未发送、未知状态防重发、项目回收阻断、审批摘要、审计、密钥隔离、多个授权地址不得猜测、模板外参数、越租户访问和跨入口重放。

首次内部自测中，负向断言的预期错误被测试代码沿用，造成后续 5 个场景误报。修复测试变量后，先验证了 8 个场景，再合入 0046 实际内部接口及新增场景执行本轮验收。

## 复验

准备只供本次验收使用的临时空 PostgreSQL 数据库，并从私有环境提供 `RUNISLE_TEST_DATABASE_URL`。需要本机 Git 支持 SHA-256，前端依赖及 Chromium 已安装。

```bash
pnpm --dir frontend build
RUNISLE_TEST_PUSH_UI=1 go test -race -count=1 -v \
  -run '^Test(PostgresRepositoryPush(Transports|Console)?|GitReceivePackets)$' ./internal/platform
```

验收未连接外部 GitHub 账户、部署方的自托管服务或用户凭据，也未验证超大包、所有网络设备和外部托管服务端钩子的行为。生产 DNS 过滤和证书策略未因本次测试放宽。部署注意事项、状态含义与未确认分支的恢复边界见[使用说明](../docs/REPOSITORY_PUSH.md)。
