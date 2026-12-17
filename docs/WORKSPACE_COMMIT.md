# 在工作副本中提交 Git 修改

使用需要项目编辑权限及该工作副本的访问权限。执行前先保存当前代数的检查点并释放写入租约。如果沙箱仍在写入，先在沙箱结束前完成检查点并确认保存成功。项目基线、其他仓库、其他工作副本以及外部 Git remote 均保持不变。

## 管理台

1. 从“工作副本”进入 Git 或混合项目的工作副本，查看“Git 工作分支”中的挂载目录、仓库 ID、当前分支与 HEAD。未初始化仓库显示“尚无提交”。
2. 在目标仓库下点击“提交到工作分支”。默认只提交保存的 Git index。可切换到“指定路径的文件或删除记录”，逐行输入带挂载目录的工作副本相对文件路径。该模式使用检查点中对应文件的实际内容和模式，保留其他路径上未提交的暂存修改。文件名含换行符时使用 REST 或 MCP 的 JSON 字符串数组。
3. 输入提交说明并核对目标分支、检查点与 HEAD，确认后可通过“查看提交操作”查看状态、取消或检查错误。成功后 HEAD、当前代数与最近检查点同时更新。
4. “导出 Git Bundle”下载最近检查点对应的仓库历史。用 Git 校验 bundle 后，可在独立空仓库中按返回的完整分支名读取历史。未提交的工作树文件和 index 仍由工作副本检查点保存，恢复至新副本时一并恢复。

## REST 与 MCP

读取 `GET /api/v1/workspaces/{id}/status` 的 `git_repositories`、`last_checkpoint_id` 和 `version`。MCP 使用 `workspace_status` 的 `per_source_revisions`，按 `source_type=git` 和 `repository_id` 选择具体来源。仅有一份 Git 来源时还会返回已知的当前分支名。

`POST /api/v1/workspaces/{id}/commits` 要求请求头 `Idempotency-Key`，可用 `If-Match` 发送带引号的工作副本版本号。以下字段中的仓库 ID、路径和 HEAD 按实际读取值替换。

```json
{
  "repository_id": "repo_example",
  "expected_head": "cp_example",
  "message": "修正请求参数校验",
  "paths": ["app/src/check.go", "app/src/check_test.go"]
}
```

MCP 工具 `workspace_commit` 增加 `workspace_id` 与 `idempotency_key`，可选 `expected_version`。同一组参数和同一幂等键可以跨 REST、MCP 重试。禁止将 Git 分支名、Git 表达式或项目聚合 manifest 作为预期 HEAD。可指定当前 Git 对象 ID、最近检查点 ID，或者未出现本地 Git 状态改动时的原始来源版本 ID。空仓库首次提交使用当前检查点 ID。省略 `paths` 或传空数组提交暂存区，零改动返回 `GIT_NOTHING_TO_COMMIT`。显式路径必须来自选定仓库，禁止绝对路径、越界路径、重复项与默认排除的密钥路径。

接受请求后 REST 返回 HTTP 202 和操作位置，MCP 返回 `accepted`。通过 `GET /api/v1/operations/{id}` 或 `operation_get` 读取结果。成功时 `resource_id` 为新提交 OID，`result_checkpoint` 同时给出新检查点、固定项目基线和各来源版本。提交目标固定为 `refs/heads/runisle/{workspace_id}`，作者采用已认证的用户名称和平台用户 ID 生成，提交与检查点均有审计追踪。入口仅支持平台本地分支，不接受 remote 或任意目标分支。

版本或 HEAD 变化后重新核对内容再提交。出现 `WORKSPACE_BUSY` 时检查当前写入租约，出现 `CHECKPOINT_REQUIRED` 时先保存，遇到 `GIT_INDEX_CONFLICT` 时先解决冲突并重新保存。打包、校验或存储失败时原检查点仍可恢复。当前支持无 delta 的已验证 SHA-1 与 SHA-256 来源包，遵循既有大小、路径与配额限制。Git LFS、submodule 和远端推送不在此动作中执行。
