import { useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, ErrorPanel, Facts, Section } from "@/components/page";
import { VerifyProvider } from "./repository-aliases";
import { Button } from "@/components/ui/button";
import { resource, type Operation, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import type { Connection } from "./repository-secrets";

type Probe = { remote_check_status: string; canonical_identity: string | null; checked_at: string };

function ReadConnection({ item, project }: { item: Connection; project: Project }) {
  const { api } = useApi();
  const { t, date } = usePreferences();
  const cache = useQueryClient();
  const [imported, setImported] = useState<Operation>();
  const path = resource("projects", project.project_id);
  const check = useMutation({ mutationFn: () => api.write<Probe>("POST", "/repositories/probe", {
    repository_id: item.repository_id, credential_connection_id: item.credential_connection_id, check_remote: true,
  }) });
  const status: Record<string, string> = {
    accessible_with_refs: t("远端可访问，已有 Git 引用。", "Reachable with Git refs."),
    accessible_empty: t("远端可访问，仓库为空。", "Reachable, empty repository."),
    auth_required_or_not_found: t("需要授权或仓库不存在。", "Authorization required or repository not found."),
    forbidden: t("远端拒绝访问。", "The server denied access."),
    unknown: t("未取得可验证的 Git 响应。", "No verifiable Git response."),
    unreachable: t("无法访问远端，请核对网络策略或服务状态。", "Unreachable. Check network policy or service health."),
  };
  const proof = check.data?.canonical_identity;
  return <div className="grid min-w-0 gap-3 border-t pt-4 first:border-0 first:pt-0">
    <Facts items={[
      [t("仓库", "Repository"), <code className="break-all">{item.repository_id}</code>],
      [t("远端", "Remote"), <code className="break-all">{item.remote_name} · {item.repository_url}</code>],
      [t("连接 ID", "Connection ID"), <code className="break-all">{item.credential_connection_id}</code>],
      [t("凭据版本", "Credential version"), item.version],
      [t("到期时间", "Expires"), date(item.expires_at)],
    ]} />
    <div className="flex flex-wrap gap-2">
      <Button variant="outline" disabled={check.isPending} onClick={() => check.mutate()}>
        {check.isPending ? t("探测中", "Checking") : t("探测私有远端", "Check private remote")}
      </Button>
      {(project.project_kind === "git" || project.project_kind === "mixed") && <ActionDialog
        variant="outline" trigger={t("导入远端源码", "Import remote source")}
        title={t("核验并导入 Git", "Verify and import Git")}
        description={t("需要管理员另外批准此连接的拉取策略。确认后读取策略指定的分支，把核验过的提交发布为项目版本。已有工作副本和远端不会改变。",
          "A separate fetch grant is required. This reads the approved branch and publishes the verified commit as a project revision. Existing workspaces and the remote stay unchanged.")}
        fields={<code className="break-all text-xs">{item.repository_url}</code>}
        version={project.version}
        refreshVersion={async () => (await api.read<Project>(path)).version}
        onSubmit={async (_, version) => {
          const operation = await api.write<Operation>("POST", path + "/import", {
            source_type: "git_remote", project_kind: project.project_kind, repository_url: item.repository_url,
            credential_connection_id: item.credential_connection_id,
          }, version);
          setImported(operation);
          await Promise.all(["project", "projects", "events", "audit", "project-revision"].map((name) =>
            cache.invalidateQueries({ queryKey: [name] })));
        }} />}
      {proof && item.repository_url.startsWith("https://github.com/") && check.data?.remote_check_status.startsWith("accessible_") &&
        <VerifyProvider key={check.data.checked_at} project={item.project_id} repository={item.repository_id} remote={item.repository_url} proof={proof} connection={item.credential_connection_id} />}
    </div>
    {imported?.result_source_import && <p role="status" className="break-all text-sm">
      {t("已核验项目版本", "Verified project revision")} <code>{imported.result_source_import.project_revision_manifest_id}</code>{" "}
      <Link className="console-link" to={resource("operations", imported.operation_id)}>{t("查看导入记录", "View import")}</Link>
    </p>}
    {check.isError && <ErrorPanel error={check.error} />}
    {check.data && <p role="status" className="break-all text-sm">{status[check.data.remote_check_status] ?? check.data.remote_check_status}
      {" "}{date(check.data.checked_at)} {proof}</p>}
  </div>;
}

export function RepositoryConnections({ project }: { project: Project }) {
  const projectID = project.project_id;
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const connections = useQuery({
    queryKey: ["repository-connections", actor.tenant_id, actor.user_id, projectID],
    queryFn: ({ signal }) => api.read<Connection[]>(resource("projects", projectID) + "/repository-connections", signal),
    refetchInterval: 5000, gcTime: 0,
  });
  if (connections.isError) return <ErrorPanel error={connections.error} retry={() => void connections.refetch()} />;
  if (!connections.data?.some((item) => item.purpose === "repository_probe")) return null;
  return <Section title={t("我的私有仓库连接", "My private repository connections")}
    description={t("使用当前用户获准的读取凭据。探测不会修改远端。", "Use your approved read credentials. A probe leaves the remote unchanged.")}>
    <DataState query={connections}>{(items) => items.filter((item) => item.purpose === "repository_probe")
      .map((item) => <ReadConnection key={item.credential_connection_id} item={item} project={project} />)}</DataState>
  </Section>;
}
