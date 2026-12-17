import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { FolderKey, RefreshCw } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { Empty, Facts, Freshness, PageHeading } from "@/components/page";
import { useApi, usePreferences } from "@/lib/context";
import { readPages } from "@/lib/environments";
import type { Project } from "@/lib/api";
import { repositoryPath, type Directory, type Grant } from "./repository-model";
import { RepositoryDialog, type Edit } from "./repository-dialog";

export function RepositoryAccessPage() {
  const { actor } = useApi();
  const { t } = usePreferences();
  if (location.protocol !== "https:" || !window.isSecureContext) {
    return <Empty>{t("请通过受信的 HTTPS 管理台管理仓库授权。", "Open the trusted HTTPS console to manage repository access.")}</Empty>;
  }
  if (actor.role === "viewer") return <Empty>{t("查看者不能管理仓库授权。", "Viewers cannot manage repository access.")}</Empty>;
  return <RepositoryDirectory />;
}

function RepositoryDirectory() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [edit, choose] = useState<Edit>();
  const key = [actor.tenant_id, actor.user_id];
  const grants = useQuery({
    queryKey: ["repository-access", ...key], retry: false, gcTime: 0, refetchInterval: 15000,
    queryFn: ({ signal }) => api.read<Directory>(repositoryPath, signal),
  });
  const projects = useQuery({
    queryKey: ["projects", ...key, "repository-access"], retry: false, gcTime: 0,
    queryFn: ({ signal }) => readPages<Project>(api, "/projects", { state: "active" }, signal),
  });
  const available = grants.data?.available && !grants.isError;
  const atLimit = (grants.data?.items.length ?? 0) >= 16;
  const reload = () => { void grants.refetch(); void projects.refetch(); };
  return <div className="page">
    <PageHeading title={t("我的仓库授权", "My repository access")} description={t(
      "每条授权只允许读取一个指定仓库。通过 MCP 或 API 将仓库克隆到本人在该项目中的 Native 沙箱。",
      "Each grant allows read access to one repository. Use MCP or the API to clone into your own Native sandbox in this project.")}
      refresh={false}
      action={<>
        <Freshness at={grants.dataUpdatedAt} stale={grants.isError} />
        <Button variant="outline" asChild><Link to="/sandboxes">{t("全部沙箱", "All sandboxes")}</Link></Button>
          <Button disabled={atLimit || !available || projects.isError || !projects.data?.length}
            onClick={() => choose({ kind: "create" })}><FolderKey />{t("新增仓库授权", "Add repository access")}</Button>
          <Button variant="outline" onClick={reload} disabled={grants.isFetching || projects.isFetching}><RefreshCw />{t("刷新", "Refresh")}</Button>
      </>} />
    <section className="min-w-0" aria-label={t("SSH 只读授权", "Read-only SSH grants")}>
      <div className="grid min-w-0 gap-4">
        <div className="grid gap-1 rounded-lg border bg-muted/30 p-3 text-sm">
          <p className="font-medium">{t("启用或轮换后，需冷启动绑定新版本。", "Cold start the sandbox after enabling access or rotating credentials.")}</p>
          <p className="text-muted-foreground">{t(
            "已有沙箱请先保存工作，再停机并重新启动。绑定前无法使用新授权。沙箱内需要 Git，项目和沙箱出站规则均须允许目标 SSH 地址和端口。",
            "Save your work, stop the sandbox and start it again to bind the grant. Git must be installed. The project and sandbox must both allow outbound SSH to this host and port.")}</p>
          <p className="text-muted-foreground">{t(
            "沙箱仅绑定授权引用，不接收密码或私钥。停用或撤销会阻止后续访问，已克隆的副本仍保留。",
            "Only the grant reference reaches the sandbox. Pausing or revoking prevents future access and leaves existing clones intact.")}</p>
          <p className="text-muted-foreground">{t(
            "通过 MCP 导入时，使用授权 ID 和当前版本。指定 HEAD、完整分支或标签引用，以及单层新目录。每次 Git bundle 不得超过 8 MiB。",
            "For MCP imports, use the grant ID and current version. Choose HEAD or a full branch or tag ref and a new one-level directory. Each Git bundle must fit within 8 MiB.")}</p>
        </div>
        {atLimit && <p role="status">{t("已达 16 条授权上限。请先撤销不再使用的授权。", "Limit of 16 grants reached. Revoke an unused grant first.")}</p>}
        {projects.isError && <p role="alert">{t("项目列表不可用，请刷新后重试。", "Projects unavailable. Refresh and retry.")}</p>}
        {!projects.isError && projects.data?.length === 0 && <p>{t("请先取得活动项目的写权限。", "You need write access to an active project.")}</p>}
        {grants.isError ? <p role="alert">{t("无法读取个人授权，请刷新后核对权限。", "Cannot load your grants. Refresh and check access.")}</p>
          : !grants.data ? <p role="status">{t("正在加载…", "Loading…")}</p> : <>
            {!available && <p role="status" className="rounded-md bg-muted p-3 text-sm">{t(
              "仓库授权服务暂不可用。现有授权仍可停用或撤销。", "Repository access is unavailable. Existing grants can still be paused or revoked.")}</p>}
            {!grants.data.items.length ? <Empty>{t("暂无个人仓库授权。", "No repository grants yet.")}</Empty>
              : <div className="record-list divide-y rounded-md border" tabIndex={0}>{grants.data.items.map(row => <GrantRow key={row.access_id} row={row} choose={choose}
                project={projects.data?.find(p => p.project_id === row.project_id)} available={!!available} />)}</div>}
          </>}
      </div>
    </section>
    {edit && <RepositoryDialog edit={edit} projects={projects.data ?? []} available={!!available}
      dismiss={() => choose(undefined)} refresh={reload} />}
  </div>;
}

function GrantRow({ row, project, available, choose }: {
  row: Grant; project?: Project; available: boolean; choose: (choice: Edit) => void;
}) {
  const { t, date } = usePreferences();
  return <article className="flex items-center gap-4 px-3 py-2.5">
    <div className="flex items-center gap-2">
      <h3 className="break-all font-semibold">{row.name}</h3>
      <Badge variant={row.enabled ? "default" : "secondary"}>{row.enabled ? t("已启用", "Enabled") : t("已停用", "Paused")}</Badge>
      <span className="text-xs text-muted-foreground">{t("版本", "Version")} {row.version}</span>
    </div>
    <Facts className="flex items-center gap-4 [&>div]:flex [&>div]:items-baseline [&>div]:gap-2 [&_dd]:mt-0" items={[
      [t("项目", "Project"), project?.name ?? row.project_id],
      [t("SSH 目标", "SSH destination"), <code className="break-all">{row.username}@{row.host}:{row.port}</code>],
      [t("仓库路径", "Repository path"), <code className="break-all">{row.repository_path}</code>],
      [t("主机指纹", "Host fingerprint"), <code className="break-all text-xs">{row.host_key_sha256}</code>],
      [t("认证方式", "Authentication"), row.auth_type === "ssh_password" ? t("SSH 密码", "SSH password") : t("SSH 私钥", "SSH private key")],
      [t("最近更新", "Updated"), date(row.updated_at)],
      [t("授权 ID", "Grant ID"), <code className="break-all text-xs">{row.access_id}</code>],
    ]} />
    <div className="ms-auto flex gap-2">
      <Button size="sm" variant="outline" disabled={!row.enabled && (!available || !project)}
        onClick={() => choose({ kind: "toggle", row })}>{row.enabled ? t("停用授权", "Pause access") : t("启用授权", "Enable access")}</Button>
      <Button size="sm" variant="outline" disabled={!available || !project}
        onClick={() => choose({ kind: "rotate", row })}>{t("轮换凭据", "Rotate credential")}</Button>
      <Button size="sm" variant="destructive" onClick={() => choose({ kind: "revoke", row })}>{t("撤销授权", "Revoke access")}</Button>
    </div>
  </article>;
}
