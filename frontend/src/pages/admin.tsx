import { Users, Building2, KeyRound, ClipboardList, Settings } from "lucide-react";
import { SidebarNav } from "@/components/layout/sidebar-nav";
import { Separator } from "@/components/ui/separator";
import { useId, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ActionDialog } from "@/components/action-dialog";
import { DataTable, Pager } from "@/components/data-table";
import { DataState, Empty, Facts, Freshness, PageHeading, Section } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ApiError, queryPath, resource, type Page, type Tenant } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type TenantSettings = Tenant & { object_quota_bytes: number; version: number };
type AuditEntry = {
  audit_id: string;
  actor_id: string;
  action: string;
  resource_id: string;
  request_id: string;
  outcome: string;
  created_at: string;
};

export function TenantSettingsPage() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const key = ["tenant", actor.tenant_id];
  const path = resource("tenants", actor.tenant_id);
  const tenant = useQuery({ queryKey: key, queryFn: ({ signal }) => api.read<TenantSettings>(path, signal) });
  return <div className="page">
    <PageHeading title={t("租户设置", "Tenant settings")} />
    <Separator className="my-1 lg:my-2" />
    <div className="flex min-w-0 flex-1 flex-col gap-3 lg:flex-row lg:gap-12">
      {actor.role === "admin" && <aside className="top-16 lg:sticky lg:w-1/5 lg:self-start">
        <SidebarNav aria-label={t("租户管理", "Tenant administration")} items={[
          { title: t("租户设置", "Tenant settings"), href: "/settings", icon: <Settings size={18} /> },
          { title: t("当前租户", "Current tenant"), href: "/tenants", icon: <Building2 size={18} /> },
          { title: t("成员与角色", "Members and roles"), href: "/users", icon: <Users size={18} /> },
          { title: t("API 密钥", "API keys"), href: "/api-keys", icon: <KeyRound size={18} /> },
          { title: t("审计日志", "Audit log"), href: "/audit", icon: <ClipboardList size={18} /> },
        ]} />
      </aside>}
      <div className="min-w-0 flex-1 p-1">
    <Section title={t("资源配额", "Resource quotas")} action={<>
      <Freshness at={tenant.dataUpdatedAt} stale={tenant.isError} />
      {actor.role === "admin" && tenant.data && <QuotaForm tenant={tenant.data} />}
    </>}>
      <DataState query={tenant}>{(item) => <>
        <Facts items={[
          [t("租户", "Tenant"), item.name],
          [t("项目上限", "Project limit"), item.project_limit.toLocaleString()],
          [t("对象存储上限（字节）", "Object storage limit (bytes)"), item.object_quota_bytes.toLocaleString()],
        ]} />
      </>}</DataState>
    </Section>
      </div>
    </div>
  </div>;
}

function QuotaForm({ tenant }: { tenant: TenantSettings }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const prefix = useId();
  const [projects, setProjects] = useState("");
  const [bytes, setBytes] = useState("");
  const [saved, setSaved] = useState(false);
  const path = resource("tenants", tenant.tenant_id);
  return <>
    {saved && <p role="status">{t("配额已更新。", "Quotas updated.")}</p>}
    <div className="w-fit">
      <ActionDialog trigger={t("编辑配额", "Edit quotas")} title={t("保存资源配额", "Save resource quotas")}
        description={t("留空的配额字段沿用当前值。", "Leave a field empty to keep its current value.")}
        variant="outline" version={tenant.version}
        refreshVersion={async () => (await api.read<TenantSettings>(path)).version}
        fields={<>
          <Label htmlFor={prefix + "-projects"}>{t("项目上限", "Project limit")}</Label>
          <Input id={prefix + "-projects"} type="number" min={0} max={2147483647}
            value={projects} placeholder={String(tenant.project_limit)} onChange={(event) => setProjects(event.target.value)} />
          <Label htmlFor={prefix + "-bytes"}>{t("对象存储上限（字节）", "Object storage limit (bytes)")}</Label>
          <Input id={prefix + "-bytes"} type="number" min={0} max={Number.MAX_SAFE_INTEGER}
            value={bytes} placeholder={String(tenant.object_quota_bytes)} onChange={(event) => setBytes(event.target.value)} />
        </>}
        onSubmit={async (_, version) => {
          if (!projects && !bytes) throw new ApiError(400, "INVALID_ARGUMENT", t("请填写要修改的配额。", "Enter a quota to update."));
          const updated = await api.write<TenantSettings>("PATCH", path, {
            project_limit: projects ? Number(projects) : undefined, object_quota_bytes: bytes ? Number(bytes) : undefined,
          }, version);
          cache.setQueryData(["tenant", actor.tenant_id], updated);
          setProjects("");
          setBytes("");
          setSaved(true);
        }}
      />
    </div>
  </>;
}

export function Audit() {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [cursors, setCursors] = useState<string[]>([]);
  const audit = useQuery({
    queryKey: ["audit", actor.tenant_id, cursors.at(-1)],
    queryFn: ({ signal }) => api.read<Page<AuditEntry>>(queryPath("/audit-logs", { cursor: cursors.at(-1), limit: 25 }), signal),
    enabled: actor.role === "admin",
  });
  const columns: ColumnDef<AuditEntry>[] = [
    { accessorKey: "action", header: t("操作", "Action"), cell: ({ row }) => <code className="break-all text-xs">{row.original.action}</code> },
    { accessorKey: "outcome", header: t("结果", "Outcome") },
    { accessorKey: "actor_id", header: t("执行者", "Actor"), cell: ({ row }) => <code className="break-all text-xs">{row.original.actor_id}</code> },
    { accessorKey: "resource_id", header: t("资源", "Resource"), cell: ({ row }) => <code className="break-all text-xs">{row.original.resource_id || "—"}</code> },
    { accessorKey: "request_id", header: t("请求 ID", "Request ID"), cell: ({ row }) => <code className="break-all text-xs">{row.original.request_id}</code> },
    { accessorKey: "created_at", header: t("时间", "Time"), cell: ({ row }) => <time dateTime={row.original.created_at}>{date(row.original.created_at)}</time> },
  ];
  return <div className="page">
    <PageHeading title={t("审计日志", "Audit log")}
      action={actor.role === "admin" && <Freshness at={audit.dataUpdatedAt} stale={audit.isError} />} />
    {actor.role !== "admin" ? <Empty>{t("查看审计日志需要租户管理员权限。", "The audit log requires tenant administrator access.")}</Empty>
      : <section className="min-w-0" aria-label={t("租户事件", "Tenant events")}>
        <DataState query={audit}>{(page) => <>
          {page.items.length === 0 ? <Empty>{t("暂无记录。", "No events yet.")}</Empty>
            : <DataTable columns={columns} data={page.items} label={t("审计记录", "Audit records")} />}
          <Pager page={cursors.length + 1} next={page.next_cursor}
            onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
        </>}</DataState>
      </section>}
  </div>;
}
