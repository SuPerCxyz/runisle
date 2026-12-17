import { useState } from "react";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ApiError, queryPath, resource, type Project, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

export type RepositoryAlias = {
  alias_id: string;
  identity_id: string | null;
  repository_id: string;
  provider_instance_id: string;
  provider_repo_id: string;
  repository_url: string;
  source: "admin_mapping" | "provider_api";
  addresses: string[];
  state: string;
  recorded_at: string;
  expires_at: string | null;
  superseded_at: string | null;
  revoked_at: string | null;
  conflict_at: string | null;
};

export function useAliasList(project: string, cursor?: string, repository?: string) {
  const { api, actor } = useApi();
  return useQuery({
    queryKey: ["repository-aliases", actor.tenant_id, actor.user_id, project, cursor, repository],
    queryFn: ({ signal }) => api.read<Page<RepositoryAlias>>(queryPath(resource("projects", project) + "/repository-aliases", { cursor, limit: 10, repository_id: repository }), signal),
    refetchInterval: 10000, gcTime: 0,
  });
}

type AliasProps = { project: Project; current?: RepositoryAlias; reload: () => Promise<void> };

function EditAlias({ project, current, reload }: AliasProps) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [repo, setRepo] = useState(current?.repository_id ?? "");
  const [instance, setInstance] = useState(current?.provider_instance_id ?? "");
  const [provider, setProvider] = useState(current?.provider_repo_id ?? "");
  const [url, setURL] = useState(current?.repository_url ?? "");
  const [ssh, setSSH] = useState(current?.addresses.slice(1).join("\n") ?? "");
  const [until, setUntil] = useState("");
  const path = resource("projects", project.project_id);
  const complete = Boolean(repo && instance && provider && until && url);
  return <ActionDialog trigger={current ? t("更新地址", "Update address") : t("登记自托管仓库", "Register self-hosted repository")}
    title={t("确认可信映射", "Confirm trusted mapping")} variant="outline" version={project.version}
    description={t("仅登记已由管理员核实的地址。更新后旧地址立即停止匹配。此操作不连接 SSH，也不授予推送权限。",
      "Register only addresses verified by an administrator. Updating retires the old addresses immediately. No SSH connection or push permission is involved.")}
    submitDisabled={!complete}
    fields={<>
      <label className="grid gap-2">{t("本项目的仓库 ID", "Repository ID in this project")}
        <Input required value={repo} readOnly={!!current} onChange={(event) => setRepo(event.target.value)} maxLength={128} /></label>
      <label className="grid gap-2">{t("自托管实例 ID", "Self-hosted instance ID")}
        <Input required value={instance} readOnly={!!current} onChange={(event) => setInstance(event.target.value)} maxLength={127} /></label>
      <label className="grid gap-2">{t("服务端稳定仓库 ID", "Stable provider repository ID")}
        <Input required value={provider} readOnly={!!current} onChange={(event) => setProvider(event.target.value)} maxLength={64} /></label>
      <label className="grid gap-2">{t("准确的 HTTPS 地址", "Exact HTTPS URL")}
        <Input type="url" maxLength={2048} required value={url} onChange={(event) => setURL(event.target.value)} /></label>
      <label className="grid gap-2">{t("SSH 别名，每行一个（可选）", "SSH aliases, one per line (optional)")}
        <textarea className="min-w-0 rounded-md border bg-background p-2" rows={2} value={ssh} onChange={(event) => setSSH(event.target.value)} /></label>
      <label className="grid gap-2">{t("截止时间（本地）", "Expires (local time)")}
        <Input type="datetime-local" required value={until} onChange={(event) => setUntil(event.target.value)} /></label>
    </>}
    onSubmit={async (_, version) => {
      const destination = new URL(url);
      const aliases = ssh.split("\n").map((v) => v.trim()).filter(Boolean);
      if (destination.protocol !== "https:" || destination.username || destination.password || /[?#%]/.test(url)
        || aliases.some((alias) => !/^(ssh:\/\/)?git@[a-zA-Z0-9.-]+[:/][a-zA-Z0-9_/.:\-]+$/.test(alias))) {
        throw new ApiError(400, "INVALID_ARGUMENT", t("请去除凭据、查询参数与无效别名。", "Remove credentials, URL parameters and invalid aliases."));
      }
      await api.write("POST", path + resource("repositories", repo) + "/aliases", {
        previous_alias_id: current?.alias_id, provider_instance_id: instance, provider_repo_id: provider, repository_url: url, ssh_aliases: aliases, expires_at: new Date(until).toISOString(),
      }, version);
      await reload();
    }} />;
}

function AliasEntry({ current: item, project, reload }: Required<AliasProps>) {
  const { actor, api } = useApi();
  const { date, t } = usePreferences();
  const states: Record<string, string> = {
    active: t("生效中", "Active"), expired: t("已过期", "Expired"), revoked: t("已撤销", "Revoked"),
    superseded: t("旧地址", "Previous address"), disabled: t("目标未启用", "Origin disabled"),
    registered: t("已登记，按个人探测凭证匹配", "Registered, requires a fresh personal probe"),
    unbound: t("待绑定项目身份", "Project identity required"), conflict: t("地址指向不同仓库", "Address belongs to a different repository"),
  };
  const check = useMutation({ mutationFn: async () => {
    const data = await api.write<{ remote_check_status: string }>("POST", "/repositories/probe", { repository_id: item.repository_id,
      repository_url: item.repository_url, check_remote: true });
    return data.remote_check_status;
  }, onSettled: reload });
  const old = Boolean(item.superseded_at);
  return <li className="grid min-w-0 gap-3 py-4 text-sm">
    <div className="flex flex-wrap items-center gap-2">
      <strong>{item.source === "provider_api" ? t("GitHub API 核验", "Verified by GitHub API") : t("管理员登记", "Administrator mapping")}</strong>
      <span className="rounded-md bg-muted px-2 py-1 text-xs">{states[item.state] ?? item.state}</span>
    </div>
    <Facts items={[
      [t("仓库", "Repository"), <code className="break-all">{item.repository_id}</code>],
      [t("稳定身份", "Stable identity"), <code className="break-all">{item.provider_instance_id}:{item.provider_repo_id}</code>],
      [t("登记时间", "Registered"), date(item.recorded_at)],
      [t("截止时间", "Expires"), item.expires_at ? date(item.expires_at) : "—"],
      [t("地址版本", "Address revision"), <code className="break-all text-xs">{item.alias_id}</code>],
    ]} />
    <ul>{item.addresses.map((address) => <li key={address}><code className="break-all">{address}</code></li>)}</ul>
    {item.conflict_at && <p role="alert">{t("远端 ID 已变更，已停止使用此地址匹配项目。请核实仓库归属。", "The remote ID changed. Matching is disabled for this address. Check ownership.")}</p>}
    {!old && project.state === "active" && <div className="flex flex-wrap gap-2">
      {item.source === "admin_mapping" && actor.role === "admin" && <EditAlias project={project} current={item} reload={reload} />}
      {!item.revoked_at && (item.state === "active" || item.source === "provider_api") &&
        <Button variant="outline" disabled={check.isPending} onClick={() => check.mutate()}>{t("复核远端", "Recheck remote")}</Button>}
    </div>}
    {check.data && <p role="status">{t("远端状态", "Remote status")} · {check.data}</p>}
    {check.error && <ErrorPanel error={check.error} />}
  </li>;
}

export function RepositoryAliases({ project }: { project: Project }) {
  const { actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const [cursors, setCursors] = useState<string[]>([]);
  const aliases = useAliasList(project.project_id, cursors.at(-1));
  async function reload() {
    await Promise.all(["repository-aliases", "project", "projects", "audit"].map((name) => cache.invalidateQueries({ queryKey: [name] })));
  }
  return <Section title={t("仓库地址与历史", "Repository addresses and history")}
    description={t("只用有效证据匹配项目。服务商地址变更须重新验证，管理员映射可在项目身份中撤销。", "Only valid evidence can identify a project. Reverify provider URL changes. Revoke administrator mappings in Project identities.")}>
    {actor.role === "admin" && project.state === "active" && <div className="w-fit"><EditAlias project={project} reload={reload} /></div>}
    {aliases.isError ? <ErrorPanel error={aliases.error} retry={() => void aliases.refetch()} /> :
      <DataState query={aliases}>{(data) => <>
        {data.items.length === 0 && <Empty>{t("尚未登记仓库地址。", "No registered addresses.")}</Empty>}
        <ul aria-label={t("仓库地址历史", "Address history")} className="grid min-w-0 divide-y">
          {data.items.map((item) => <AliasEntry key={item.alias_id} current={item} project={project} reload={reload} />)}
        </ul>
        <Pager page={cursors.length + 1} next={data.next_cursor} onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
      </>}</DataState>}
  </Section>;
}

type ProviderProof = {
  project: string;
  repository: string;
  remote: string;
  proof: string;
  connection?: string;
};

export function VerifyProvider({ project, repository, remote, proof, connection }: ProviderProof) {
  const { t } = usePreferences();
  const { api } = useApi();
  const cache = useQueryClient();
  const history = useAliasList(project, undefined, repository);
  const [saved, setSaved] = useState("");
  if (!/^github\.com:[1-9][0-9]*$/.test(proof)) return null;
  if (history.isError) return <ErrorPanel error={history.error} retry={() => void history.refetch()} />;
  if (!history.data) return null;
  const current = history.data.items.find((item) => !item.superseded_at);
  if (current && current.provider_instance_id + ":" + current.provider_repo_id !== proof) {
    return <p role="alert">{t("稳定 ID 不一致。请复核仓库地址与历史，或使用另一个仓库。", "Stable IDs differ. Review the address history or choose a separate repository.")}</p>;
  }
  if (saved) return <p role="status" className="break-all">{t("已验证", "Verified")} {saved}
    {!current?.identity_id && " · " + t("请在项目身份中绑定已核验 Git 仓库。", "Bind this verified Git repository in Project identities.")}</p>;
  return <ActionDialog key={current?.alias_id ?? "new"} trigger={t("验证仓库身份", "Verify repository identity")}
    title={t("登记已验证身份", "Register verified identity")} variant="outline"
    description={t("重新核对 GitHub 实例和仓库 ID。更新后旧地址立即停止匹配，不会修改同步策略。", "Recheck the GitHub instance and repository ID. Replacing an address retires it immediately. Synchronization settings stay unchanged.")}
    fields={<Facts items={[
      [t("当前地址", "Current address"), <code className="break-all">{current?.repository_url ?? "—"}</code>],
      [t("目标地址", "Destination"), <code className="break-all">{remote}</code>],
      [t("本项目的仓库 ID", "Repository in this project"), <code className="break-all">{repository}</code>],
      [t("核验身份", "Verified identity"), <code className="break-all">{proof}</code>],
    ]} />}
    onSubmit={async () => {
      await api.write("POST", resource("projects", project) + resource("repositories", repository) + "/verify", {
        repository_url: remote, credential_connection_id: connection, previous_alias_id: current?.alias_id, expected_provider_repo_id: proof.split(":")[1],
      });
      setSaved(proof);
      await Promise.all(["repository-aliases", "project", "projects", "audit"].map((name) => cache.invalidateQueries({ queryKey: [name] })));
    }} />;
}
