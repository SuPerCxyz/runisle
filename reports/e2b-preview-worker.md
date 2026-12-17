# E2B 单 worker 私有预览验收

2026-12-12，基于 0052 的独立副本。此项沿用 0039 的端口、策略和票据结构，无数据库迁移。复测使用项目锁定版本、非 root 服务账号、独立 PostgreSQL 和 `kvm2` 上获授权的 Ubuntu 24.04.5 测试来宾。E2B 固定模板使用 0052b helper，SHA-256 为 `38af9b1f6c1d05749ab91db06a705eafed187295e84f6a50bd2d57f3e13aa2f3`。

## 验收范围

| 路径 | 结果 |
|---|---|
| Go 竞态检查 | `go test -race ./internal/platform ./internal/guestpreview -run '^TestPreview' -count=1` 通过。含错误密钥、方向、上下文摘要、密文篡改、重放、超长、失效时间、替换套接字和同 UID 未授权对端。 |
| PostgreSQL 与受控 E2B 协议夹具 | `TestPostgresPreviewAuthorization` 6.26 秒，`TestPostgresPreviewDelegation` 13.69 秒。HTTP MCP 和 REST 检查策略、映射、拒绝其他租户和同用户的第二把 key、到期、执行退出、在途吊销及无流量权限的 worker。委托密钥变化使读取失败，已经消费的票据在恢复原密钥后仍被拒绝。检查业务、映射、幂等与审计六张表，未找到明文票据、已知夹具流量凭据和委托密钥。 |
| 真实 Embed、API 与 worker 各自容器、两个独立 TLS 站点 | `scripts/test-preview-deployment.py` 最终 72.825 秒，退出码 0。默认部署未初始化预览，显式启用后验证 0600 套接字和密钥。真实 Python HTTP Guest 校验未收到管理头、Cookie、Origin 和流量凭据，网关拒绝错误来源、Cookie、编码路径和重复票据。 |
| 服务停启和权限 | API 正常重启后旧票据首次可取指定静态资源。撤销和执行退出后拒绝。暂停 worker 时请求超时拒绝，恢复后用新票据成功，停止并重启后旧请求被拒绝。读取前后 Provider 截止时间与最后活动时间不变。 |
| 备份恢复 | 检查 API、worker 日志、经 pg_restore 解码的备份和对象归档，未发现两把控制台测试密钥、测试团队凭据、委托密钥和已签发票据原文。恢复到独立目录后获得不同的委托密钥和新的监听器。未采集真实流量凭据进行比对，其持久化检查使用上一行所列协议夹具的已知值。 |
| 收尾 | 已核验 KILLED、对账和团队沙箱清单为零。两套 Compose 临时部署均移除。来宾 Embed 容器为零，关机脚本和 QEMU 均退出 0，SSH 隧道随关机断开，相关 PID 文件和三处转发端口已释放。模板和原凭据保持原样。 |

首轮验证用时 57.383 秒，随后发现同一映射的两张连续票据会使前一张失效。最终验证改为暂停 worker 时单独兑换唯一有效票据。增加备份恢复时，第一次恢复的独立容器网络无法访问旧测试网络的 Embed 代理，运行时拒绝启动。最终只将测试代理通过同名内部别名接入这两套临时网络，保留原站点和租户身份校验。

## 独立复验

使用空的专用 E2B 测试团队和已授权的回环 API 与代理转发。Linux 本机需预先有版本锁中的 Nginx 镜像、Docker Compose、Python、OpenSSL 和构建依赖。构建信息文件只需 `guest_user`、`build_ref`、`marker_sha256`、`workspace_helper_sha256` 四项。由测试账号通过权限为 0600 的文件提供团队凭据。不要指定生产团队或任意第三方服务。

```sh
python3 scripts/test-preview-deployment.py --isolated-embed \
  --build "$TEST_BUILD_JSON" --key-file "$TEST_TEAM_KEY_FILE" \
  --team-id "$TEST_TEAM_ID" --api-port "$TEST_API_PORT" --proxy-port "$TEST_PROXY_PORT"
```

在已有独立 PostgreSQL 和 `RUNISLE_TEST_DATABASE_URL` 的环境中，先按项目测试入口构建并指定 `RUNISLE_TEST_BINARY`，再执行以下用例。

```sh
go test -race -p 1 -count=1 -run '^TestPostgresPreview(Authorization|Delegation)$' ./internal/httpapi
```

本轮验证为实际 HTTPS 请求，未使用浏览器自动化。支持单机单 worker 的受控 HTTP 页面和静态资源。跨主机 worker、横向扩容、任意转发、WebSocket 和自动恢复流量权限均未开放。详见 [部署和轮换](../docs/GUEST_PREVIEW.md)。
