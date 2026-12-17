import { useEffect, useState } from "react";
import { Link } from "react-router-dom";
import { useQueryClient } from "@tanstack/react-query";
import { Download, GitCommitHorizontal } from "lucide-react";
import { ActionDialog } from "@/components/action-dialog";
import { ErrorPanel, Facts, Section, State } from "@/components/page";
import { resource, watchOperation, type Workspace, type Operation } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useOperation } from "./operations";
import { WorkspacePush } from "./workspace-push";

type Repository = NonNullable<Workspace["git_repositories"]>[number];

function CommitRepository({ repository, workspace, disabled, accept }: {
  repository: Repository; workspace: Workspace; disabled: boolean; accept: (operation: Operation) => void;
}) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [message, setMessage] = useState("");
  const [mode, setMode] = useState("index");
  const [names, setNames] = useState("");
  const paths = mode === "paths" ? names.split(/\r?\n/).filter(Boolean) : [];
  const valid = mode === "index" || paths.length > 0 && paths.length <= 10_000 && new Set(paths).size === paths.length &&
    paths.every((name) => (repository.mount_path === "." || name.startsWith(repository.mount_path + "/")) &&
      name.length <= 4096 && name.split("/").every((part) => part && part !== "." && part !== ".." && part.toLowerCase() !== ".git"));
  const title = t("提交到工作分支", "Commit to workspace branch");
  return <ActionDialog trigger={<><GitCommitHorizontal aria-hidden="true" />{title}</>} title={title}
    version={workspace.version} disabled={disabled} submitDisabled={!message.trim() || !valid}
    description={t("仅更新此工作副本，生成新检查点。项目基线和远端保持不变。", "Update this workspace and create a new checkpoint. The project baseline and remote stay unchanged.")}
    fields={<>
      <Facts items={[
        [t("仓库", "Repository"), <code className="break-all">{repository.repository_id}</code>],
        [t("工作分支", "Target branch"), <code className="break-all">runisle/{workspace.workspace_id}</code>],
        ["HEAD", <code className="break-all">{repository.head_oid || t("首次提交", "Initial commit")}</code>],
        [t("检查点", "Checkpoint"), <code className="break-all">{workspace.last_checkpoint_id}</code>],
      ]} />
      <label className="grid min-w-0 gap-2 text-sm">{t("提交内容", "Commit contents")}
        <select value={mode} onChange={(event) => setMode(event.target.value)}>
          <option value="index">{t("仅已暂存的修改", "Staged changes only")}</option>
          <option value="paths">{t("指定路径的文件或删除记录", "Files or deletions at selected paths")}</option>
        </select>
      </label>
      {mode === "paths" && <div className="grid min-w-0 gap-2">
        <label className="grid gap-2 text-sm">{t("工作副本相对路径（每行一个）", "Workspace-relative paths (one per line)")}
          <textarea className="min-h-20 w-full rounded-md border bg-background p-2 font-mono text-sm" required
            placeholder={(repository.mount_path === "." ? "" : repository.mount_path + "/") + "README.md"}
            value={names} onChange={(event) => setNames(event.target.value)} />
        </label>
        <p className="text-xs text-muted-foreground">{t("采用检查点中的文件内容，保留其他已暂存的修改。", "Use saved file contents and preserve other staged changes.")}</p>
        {names && !valid && <p role="alert" className="text-sm text-destructive">
          {t("请输入仓库挂载目录内互不重复的完整文件路径。", "Enter distinct file paths inside this repository mount.")}
        </p>}
      </div>}
      <label className="grid gap-2 text-sm">{t("提交说明", "Commit message")}
        <textarea className="min-h-20 w-full rounded-md border bg-background p-2 text-sm" required maxLength={16_384}
          value={message} onChange={(event) => setMessage(event.target.value)} />
      </label>
    </>}
    onSubmit={async (_, version) => {
      const result = await api.write<Operation>("POST", resource("workspaces", workspace.workspace_id) + "/commits", {
        repository_id: repository.repository_id, message: message.trim(), expected_head: repository.head_oid || workspace.last_checkpoint_id,
        paths: mode === "paths" ? paths : undefined,
      }, version);
      accept(result);
      setMessage("");
      setMode("index");
      setNames("");
    }} />;
}

export function WorkspaceCommits({ workspace, writable, historical }: {
  workspace: Workspace; writable: boolean; historical: boolean;
}) {
  const { t } = usePreferences();
  const { actor, api } = useApi();
  const cache = useQueryClient();
  const [operationID, setOperationID] = useState("");
  const operation = useOperation(operationID);
  const result = operation.data;
  const tenant = actor.tenant_id;
  const id = workspace.workspace_id;
  const checkpoint = workspace.last_checkpoint_id;
  const pending = !!operationID && (operation.isPending || watchOperation(result));
  useEffect(() => {
    if (!result || watchOperation(result)) return;
    void cache.invalidateQueries({ queryKey: ["workspace", tenant, id] });
    void cache.invalidateQueries({ queryKey: ["workspaces", tenant] });
    void cache.invalidateQueries({ queryKey: ["events", tenant] });
  }, [cache, id, result, tenant]);
  const disabledReason = historical ? t("切回最近的检查点后再提交。", "Return to the latest checkpoint before committing.")
    : !checkpoint || workspace.checkpoint_generation !== workspace.current_generation
      ? t("请先保存当前代数的检查点。", "Save the current generation before committing.")
      : workspace.writer_lease_owner
        ? t("请先保存修改并释放写入租约。", "Save changes and release the writer lease before committing.") : "";
  if (!workspace.git_repositories?.length) return null;
  return <Section title={t("Git 工作分支", "Git workspace branches")}
    description={t("每次只更新选中的仓库。提交后可导出包含提交历史的 Git Bundle。", "Each commit updates one repository. Export a Git bundle to take the history offline.")}>
    {writable && disabledReason && <p className="mb-3 text-sm text-muted-foreground">{disabledReason}</p>}
    {operationID && <div className="mb-3 flex flex-wrap items-center gap-2 text-sm" role="status">
      <Link className="console-link" to={resource("operations", operationID)}>{t("查看提交操作", "View commit operation")}</Link>
      {result && <State value={result.state} />}
      {result?.state === "succeeded" && <code className="break-all">{result.resource_id}</code>}
      {result?.error_message && <p role="alert" className="text-destructive">{result.error_message}</p>}
      {operation.isError && <ErrorPanel error={operation.error} retry={() => void operation.refetch()} />}
    </div>}
    <ul className="divide-y">
      {workspace.git_repositories.map((repository) => <li key={repository.repository_id} className="grid min-w-0 gap-3 py-3 first:pt-0 last:pb-0">
        <Facts items={[
          [t("挂载目录", "Mount"), <code className="break-all">{repository.mount_path}</code>],
          [t("仓库 ID", "Repository ID"), <code className="break-all text-xs">{repository.repository_id}</code>],
          [t("当前分支", "Current branch"), <code className="break-all">{repository.branch_ref?.replace(/^refs\/heads\//, "") || "Detached HEAD"}</code>],
          ["HEAD", <code className="break-all text-xs">{repository.head_oid || t("尚无提交", "No commits")}</code>],
        ]} />
        <div className="flex flex-wrap gap-2">
          {writable && <CommitRepository workspace={workspace} repository={repository} disabled={!!disabledReason || pending}
            accept={(value) => {
              cache.setQueryData(["operation", tenant, value.operation_id], value);
              setOperationID(value.operation_id);
            }} />}
          {checkpoint && repository.head_oid && !historical && <ActionDialog variant="outline"
            trigger={<><Download aria-hidden="true" />{t("导出 Git Bundle", "Export Git bundle")}</>}
            title={t("下载 Git Bundle", "Download Git bundle")}
            description={t("导出最近检查点的提交历史。未提交内容仍保存在检查点中。", "Export the latest checkpoint’s commit history. Uncommitted contents remain in the checkpoint.")}
            onSubmit={async () => {
              const path = resource("workspaces", id);
              const artifact = await api.write<{ artifact_id: string }>("POST", path + "/exports", {
                format: "git_bundle", repository_id: repository.repository_id, checkpoint_id: checkpoint,
              });
              await api.download(path + resource("exports", artifact.artifact_id), repository.repository_id + ".bundle");
            }} />}
        </div>
        {actor.role === "admin" && repository.head_oid && !historical && <WorkspacePush key={workspace.version}
          workspace={workspace} repository={repository} disabled={!writable || !!disabledReason || pending} />}
      </li>)}
    </ul>
  </Section>;
}
