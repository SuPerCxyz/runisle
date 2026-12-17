import { useId, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { queryPath, resource, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type Option = {
  source_id: string;
  user_id: string;
  project_id: string;
  repository_id: string;
  remote_name: string;
  repository_url: string;
  purpose: "repository_probe" | "repository_push";
  expires_at: string;
};
export type Connection = Option & {
  credential_connection_id: string;
  secret_ref: string;
  version: number;
  activated_at: string;
  closed_at: string | null;
  state: "active" | "expired" | "unavailable" | "rotated" | "revoked";
};

function sameScope(a: Option, b: Option) {
  return a.user_id === b.user_id && a.project_id === b.project_id && a.repository_id === b.repository_id
    && a.remote_name === b.remote_name && a.repository_url === b.repository_url && a.purpose === b.purpose;
}

function Scope({ value }: { value: Option }) {
  const { t, date } = usePreferences();
  return <Facts items={[
    [t("使用者", "Principal"), <code className="break-all">{value.user_id}</code>],
    [t("项目", "Project"), <Link className="console-link break-all" to={resource("projects", value.project_id)}>{value.project_id}</Link>],
    [t("仓库", "Repository"), <code className="break-all">{value.repository_id}</code>],
    [t("用途", "Purpose"), value.purpose === "repository_probe" ? t("读取远端身份和引用", "Read identity and refs") : t("审批后推送", "Push after approval")],
    [t("远端", "Remote"), <code className="break-all">{value.remote_name} · {value.repository_url}</code>],
    [t("到期时间", "Expires"), date(value.expires_at)],
  ]} />;
}

function SecretState({ item }: { item: Connection }) {
  const { t } = usePreferences();
  const labels = {
    active: t("已生效", "Active"),
    expired: t("已过期", "Expired"),
    revoked: t("已撤销", "Revoked"),
    rotated: t("已轮换", "Rotated"),
    unavailable: t("不可用，请核对凭据文件和授权", "Unavailable. Check files and permissions."),
  };
  return <span className="inline-flex rounded-md bg-muted px-2 py-1 text-xs font-medium">{labels[item.state]}</span>;
}

type SaveProps = { current?: Connection; options: Option[]; saved: (item: Connection) => Promise<void> };

function SourceChoice({ current, options, saved }: SaveProps) {
  const { api } = useApi();
  const { t } = usePreferences();
  const label = useId();
  const [id, choose] = useState("");
  const selected = options.find((item) => item.source_id === id);
  const action = current ? t("轮换凭据", "Rotate credential") : t("启用引用", "Activate reference");
  return <ActionDialog trigger={action} title={action}
    description={current
      ? t("轮换会立即使旧连接和相关审批失效。不能恢复旧版本。", "Rotation invalidates the previous connection and its approvals immediately. The previous version cannot be restored.")
      : t("请选择运维人员预先登记的凭据源，核对使用者、目的地和用途。", "Choose a source registered by your operator and verify its principal, destination and purpose.")}
    disabled={!options.length} submitDisabled={!selected} version={current?.version}
    fields={<>
      <label htmlFor={label}>{t("凭据源", "Credential source")}</label>
      <select id={label} value={selected?.source_id ?? ""} onChange={(event) => choose(event.target.value)}>
        <option value="">{t("选择已登记的来源", "Select a registered source")}</option>
        {options.map((item) => <option key={item.source_id} value={item.source_id}>{item.source_id}</option>)}
      </select>
      {selected && <Scope value={selected} />}
    </>}
    onSubmit={async (_, version) => {
      if (!selected) return;
      const path = current ? resource("secret-refs", current.secret_ref) + "/rotate" : "/secret-refs";
      await saved(await api.write<Connection>("POST", path, { source_id: selected.source_id }, version));
      choose("");
    }} />;
}

function SecretPages({ options, saved, history }: Omit<SaveProps, "current"> & { history?: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [cursors, setCursors] = useState<string[]>([]);
  const [expanded, expand] = useState<string>();
  const cursor = cursors.at(-1);
  const path = history ? resource("secret-refs", history) + "/versions" : "/secret-refs";
  const list = useQuery({
    queryKey: ["secret-refs", actor.tenant_id, actor.user_id, path, cursor],
    queryFn: ({ signal }) => api.read<Page<Connection>>(queryPath(path, { cursor, limit: 8 }), signal),
    refetchInterval: 10000, gcTime: 0,
  });
  if (list.isError) return <ErrorPanel error={list.error} retry={() => void list.refetch()} />;
  return <DataState query={list}>{(data) => <>
    {data.items.length === 0 && <Empty>{t("尚无凭据记录。", "No credential records.")}</Empty>}
    <ul className="grid min-w-0 divide-y" aria-label={history ? t("生效记录", "Version history") : t("凭据引用列表", "Credential references")}>
      {data.items.map((item) => {
        const choices = options.filter((candidate) => sameScope(candidate, item));
        const open = expanded === item.secret_ref;
        return <li key={item.credential_connection_id} className="grid min-w-0 gap-3 py-4 text-sm">
          <div className="flex flex-wrap items-center gap-2">
            <strong className="break-all">{item.source_id}</strong>
            <span className="tabular-nums text-muted-foreground">v{item.version}</span>
            <SecretState item={item} />
          </div>
          {!history && <Scope value={item} />}
          <Facts items={[
            [t("生效时间", "Activated"), date(item.activated_at)],
            [t("结束时间", "Ended"), item.closed_at ? date(item.closed_at) : "—"],
            [t("引用 ID", "Reference ID"), <code className="break-all text-xs">{item.secret_ref}</code>],
            [t("连接 ID", "Connection ID"), <code className="break-all text-xs">{item.credential_connection_id}</code>],
          ]} />
          {!history && <>
            <div className="flex flex-wrap gap-2">
              <Button variant="outline" aria-expanded={open} onClick={() => expand(open ? undefined : item.secret_ref)}>{t("版本历史", "Version history")}</Button>
              {!item.closed_at && <>
                <SourceChoice current={item} options={choices} saved={saved} />
                <ActionDialog trigger={t("撤销", "Revoke")} title={t("撤销引用", "Revoke reference")} variant="destructive"
                  description={t("撤销后此连接和关联审批立即失效，无法恢复。如需重新授权，应登记新凭据。", "Revocation immediately invalidates this connection and its approvals. It cannot be undone. Register a new credential for future access.")}
                  fields={<Scope value={item} />} version={item.version}
                  onSubmit={async (_, version) => saved(await api.write<Connection>("DELETE", resource("secret-refs", item.secret_ref), undefined, version))} />
              </>}
            </div>
            {!item.closed_at && !choices.length && <p className="text-muted-foreground">{t("轮换需要同一使用者、用途和目标的新凭据源。", "Rotation requires a new source for the same principal, purpose and destination.")}</p>}
            {open && <div className="grid min-w-0 gap-2 border-l-2 pl-3"><SecretPages options={[]} saved={saved} history={item.secret_ref} /></div>}
          </>}
        </li>;
      })}
    </ul>
    <Pager page={cursors.length + 1} next={data.next_cursor} onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
  </>}</DataState>;
}

export function RepositorySecretPanel() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const [notice, setNotice] = useState("");
  const sources = useQuery({
    queryKey: ["secret-refs", actor.tenant_id, actor.user_id, "sources"],
    queryFn: ({ signal }) => api.read<Option[]>("/secret-sources", signal),
    refetchInterval: 10000, gcTime: 0,
  });
  async function saved(item: Connection) {
    await Promise.all(["secret-refs", "repository-connections", "audit"].map((name) => cache.invalidateQueries({ queryKey: [name] })));
    setNotice(item.closed_at ? t("该引用已撤销。", "Reference revoked.") : t("已更新凭据引用。", "Reference updated."));
  }
  return <Section title={t("仓库凭据", "Repository credentials")}
    description={t("这里只管理凭据引用。实际凭据由运维人员通过私有文件提供。", "Manage references here. Operators provide credentials through private files.")}
    action={<Freshness at={sources.dataUpdatedAt} stale={sources.isError} />}>
    {notice && <p role="status">{notice}</p>}
    {sources.isError ? <ErrorPanel error={sources.error} retry={() => void sources.refetch()} /> :
      <DataState query={sources}>{(options) => <>
        <div className="flex flex-wrap items-center gap-3">
          <SourceChoice options={options} saved={saved} />
          {!options.length && <p className="text-muted-foreground">{t("没有尚未使用的凭据源。", "No unused sources are available.")}</p>}
        </div>
        <SecretPages options={options} saved={saved} />
      </>}</DataState>}
  </Section>;
}
