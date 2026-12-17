import { useState } from "react";
import { Link, useLocation, useParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { CellContext, ColumnDef } from "@tanstack/react-table";
import { Download, RefreshCw } from "lucide-react";
import { queryPath, resource, type Page, type Readiness, type RuntimeProvider, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { DataTable, Pager } from "@/components/data-table";
import { DataState, Empty, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { RepositoryAccessPage } from "./settings/repository-access";
import { PersonalPage } from "./settings/personal";
import { SandboxSettings } from "./settings/detail";
import { CreateSandbox, SandboxActions } from "./sandbox-actions";
import { AttachedStorage } from "./workspaces";
import { InactivityCountdownCell, InactivityFacts, InactivityPanel } from "./sandbox-inactivity";
import { SandboxSchedule } from "./sandbox-schedule";
import { ArtifactIndex, ArtifactList, artifactURL } from "./sandbox-artifacts";
import { SandboxBudget } from "./sandbox-budget";


export function RuntimeProviders() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const providers = useQuery({
    queryKey: ["runtime-providers", actor.tenant_id],
    queryFn: ({ signal }) => api.read<Page<RuntimeProvider>>("/runtime-providers", signal),
  });
  return (
    <div className="page">
      <PageHeading title={t("运行提供方", "Runtime providers")} />
      <DataState query={providers}>{({ items }) => items.length
        ? items.map((provider) => <Section key={provider.runtime_instance_id} title={provider.runtime_instance_id}
            action={<Freshness at={providers.dataUpdatedAt} stale={providers.isError} />}>
          <Facts items={[
            [t("提供方", "Provider"), provider.provider_kind],
            [t("配置的版本", "Configured release"), provider.configured_runtime_version],
            [t("模板修订", "Template revision"), <code className="break-all text-xs">{provider.template_revision_id}</code>],
            [t("来源修订", "Source revision"), <code className="break-all text-xs">{provider.runtime_source_revision}</code>],
          ]} />
          {actor.role === "admin" && provider.provider_kind === "native_firecracker" &&
            <Link className="console-link mt-3 inline-block" to={resource("hosts", provider.runtime_instance_id)}>{t("查看 Host", "View Host")}</Link>}
          <h3 className="mt-5 mb-2 font-medium">{t("能力验证", "Capability verification")}</h3>
          <Facts items={Object.entries(provider.capabilities).map(([name, value]) => [name, <State value={value} />])} />
        </Section>)
        : <Empty>{t("此租户没有可见的运行提供方。", "No runtime provider is visible to this tenant.")}</Empty>
      }</DataState>
    </div>
  );
}

export function Sandboxes({ lifecycle = false }: { lifecycle?: boolean }) {
  const { search } = useLocation();
  const view = new URLSearchParams(search).get("view");
  if (!lifecycle && view === "repository-access") return <RepositoryAccessPage />;
  if (!lifecycle && view === "defaults") return <PersonalPage />;
  return !lifecycle && view === "artifacts"
    ? <ArtifactIndex /> : <SandboxList lifecycle={lifecycle} />;
}

function inactiveBoot(item: Sandbox) {
  return item.runtime_budget?.inactivity_policy_enabled && ["STOPPED", "KILLED", "DELETED"].includes(item.state);
}

function SandboxList({ lifecycle }: { lifecycle: boolean }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const sandboxes = useQuery({
    queryKey: ["sandboxes", actor.tenant_id, actor.user_id, cursor],
    queryFn: ({ signal }) => api.read<Page<Sandbox>>(queryPath("/sandboxes", { cursor, limit: 25 }), signal),
    refetchInterval: 5_000,
  });
  const listTitle = lifecycle ? t("沙箱生命周期", "Sandbox lifecycle") : t("沙箱列表", "Sandbox list");
  const created = (item: Sandbox) => item.created_at
    ? <time className="text-[13px]" dateTime={item.created_at}>{date(item.created_at)}</time> : "—";
  const columns: ColumnDef<Sandbox>[] = [
    {
      accessorKey: "name", header: t("沙箱名称", "Sandbox name"),
      cell: ({ row }) => <Link className="console-link font-medium"
        to={resource("sandboxes", row.original.sandbox_id)}>
        {row.original.name?.trim() || t("未命名沙箱", "Unnamed sandbox")}
      </Link>,
    },
    {
      accessorKey: "sandbox_id", header: t("沙箱 ID", "Sandbox ID"),
      cell: ({ row }) => <Link className="console-link font-mono text-xs"
        to={resource("sandboxes", row.original.sandbox_id)}>{row.original.sandbox_id}</Link>,
    },
    {
      accessorKey: "created_at", header: t("创建时间", "Created"),
      cell: ({ row }) => created(row.original),
    },
    ...(sandboxes.data?.items.some(item => item.runtime_budget?.inactivity_policy_enabled) ? [{
      id: "inactivity-countdown", header: t("运行周期倒计时", "Lifecycle countdown"),
      cell: ({ row }) => row.original.runtime_budget?.inactivity_policy_enabled
        ? <InactivityCountdownCell item={row.original} budget={row.original.runtime_budget} />
        : "—",
    }] satisfies ColumnDef<Sandbox>[] : []),
    { accessorKey: "provider_kind", header: t("提供方", "Provider"),
      cell: ({ row }) => lifecycle && row.original.provider_kind === "native_firecracker" ? "Firecracker" : row.original.provider_kind },
    { accessorKey: "state", header: t("平台状态", "Platform state"), cell: ({ row }) => <State value={row.original.state} /> },
    { accessorKey: "provider_state", header: t("提供方原始状态", "Provider state"), cell: ({ row }) => <State value={row.original.provider_state ?? "unknown"} /> },
    {
      accessorKey: "hard_expires_at", header: t("硬期限", "Hard deadline"),
      cell: ({ row }) => inactiveBoot(row.original) ? "—" : <time className={lifecycle ? "text-[13px]" : undefined} dateTime={row.original.hard_expires_at}>{date(row.original.hard_expires_at)}</time>,
    },
  ];
  if (lifecycle) columns.push({
    id: "schedule", header: t("生命周期策略", "Lifecycle policy"),
    cell: PolicyCell,
  });
  const freshness = <Freshness at={sandboxes.dataUpdatedAt} stale={sandboxes.isError && !!sandboxes.data} />;
  const rows = <DataState query={sandboxes}>{(result) => <>
    {result.items.length
      ? <DataTable data={result.items} columns={columns} label={listTitle} />
      : <Empty>{t("此租户没有可见的沙箱。", "No sandboxes are visible to this tenant.")}</Empty>}
    <Pager page={cursors.length + 1} next={result.next_cursor}
      onBack={() => setCursors((values) => values.slice(0, -1))}
      onNext={(next) => setCursors((values) => [...values, next])} />
  </>}</DataState>;
  return (
    <div className="page">
      <PageHeading title={lifecycle ? t("生命周期", "Lifecycle") : t("沙箱", "Sandboxes")}
        action={<>
          {freshness}
          {lifecycle ? <Link className="console-link" to="/operations">{t("查看操作", "View operations")}</Link> : <>
            {actor.role !== "viewer" && <Link className="console-link" to="/image-catalog?view=vm">{t("虚拟机镜像与匹配", "VM images and matching")}</Link>}
            <Button variant="outline" asChild><Link to={artifactURL}><Download />{t("我的产物", "My artifacts")}</Link></Button>
            <CreateSandbox />
          </>}
        </>} />
      <section aria-label={listTitle} className="min-w-0">{rows}</section>
    </div>
  );
}

function PolicyCell({ row }: CellContext<Sandbox, unknown>) {
  const { t } = usePreferences();
  const item = row.original;
  return <Dialog key={item.sandbox_id}>
    <DialogTrigger asChild>
      <Button variant="outline" size="sm" className="justify-self-start">{t("查看策略", "View policy")}</Button>
    </DialogTrigger>
    <DialogContent className="sm:max-w-3xl">
      <DialogHeader className="pe-6">
        <DialogTitle>{t("策略与回收记录", "Policy and cleanup")}</DialogTitle>
        <DialogDescription className="break-all">
          {item.name?.trim() || t("未命名沙箱", "Unnamed sandbox")} · {item.sandbox_id}
        </DialogDescription>
      </DialogHeader>
      <LifecycleSummary item={item} />
    </DialogContent>
  </Dialog>;
}

function LifecycleSummary({ item }: { item: Sandbox }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const path = resource("sandboxes", item.sandbox_id);
  const readiness = useQuery({
    queryKey: ["sandbox-readiness", actor.tenant_id, item.sandbox_id],
    queryFn: ({ signal }) => api.read<Readiness>(path + "/readiness", signal),
    refetchInterval: 5_000,
  });
  const time = (value?: string | null) => value ? <time dateTime={value}>{date(value)}</time> : t("未排定", "Not scheduled");
  return <>
    <div className="flex flex-wrap items-center justify-between gap-2">
      <Link className="console-link" to={path}>{t("管理此沙箱", "Manage this sandbox")}</Link>
      <Freshness at={readiness.dataUpdatedAt} stale={readiness.isError} />
    </div>
    <DataState query={readiness}>{(record) => <>
      {record.runtime_budget?.inactivity_policy_enabled && <div className="mb-4 border-b pb-4">
        <InactivityFacts item={item} budget={record.runtime_budget} />
      </div>}
      <Facts items={[
        [t("硬期限", "Hard deadline"), inactiveBoot(item) ? "—" : time(item.hard_expires_at)],
        [t("累计运行截止时间", "Runtime budget deadline"), time(record.runtime_budget?.runtime_limit_at)],
        ...(record.runtime_budget?.inactivity_policy_enabled ? [] : [
          [t("空闲截止时间", "Idle deadline"), time(item.state === "RUNNING" && record.desired_state === "RUNNING" ? record.runtime_budget?.idle_deadline_at : null)],
        ] satisfies Parameters<typeof Facts>[0]["items"]),
        [t("定时删除", "Scheduled deletion"), time(record.delete_at)],
        [t("预计提醒", "Scheduled reminder"), time(record.warning_deadline_at)],
        [t("最近提醒", "Last reminder"), time(record.warned_at)],
        [t("休眠保留截止时间", "Provider pause retention deadline"), time(item.provider_paused_expires_at)],
        [t("目标状态", "Desired state"), <State value={record.desired_state} />],
        ...(record.hard_expiry ? [
          [t("回收操作", "Cleanup operation"), <Link className="console-link break-all" to={resource("operations", record.hard_expiry.operation_id)}>{record.hard_expiry.operation_id}</Link>],
          [t("回收状态", "Cleanup state"), <State value={record.hard_expiry.state} />],
        ] satisfies Parameters<typeof Facts>[0]["items"] : []),
      ]} />
    </>}</DataState>
  </>;
}

type SandboxEvent = {
  event_id: string;
  occurred_at: string;
  type: string;
  message: string;
  operation_id?: string | null;
};

function SandboxEventHistory({ sandboxID }: { sandboxID: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const events = useQuery({
    queryKey: ["sandbox-events", actor.tenant_id, sandboxID, cursor],
    queryFn: ({ signal }) => api.read<Page<SandboxEvent>>(
      queryPath(resource("sandboxes", sandboxID) + "/events", { cursor, limit: 50 }), signal),
    refetchInterval: 5_000,
  });
  const label = t("沙箱事件", "Sandbox events");
  const columns: ColumnDef<SandboxEvent>[] = [
    {
      accessorKey: "type", header: t("事件", "Event"),
      cell: ({ row }) => row.original.operation_id
        ? <Link className="console-link" to={resource("operations", row.original.operation_id)}>{row.original.type}</Link>
        : row.original.type,
    },
    { accessorKey: "message", header: t("状态", "State"), cell: ({ row }) => <State value={row.original.message} /> },
    {
      accessorKey: "occurred_at", header: t("时间", "Time"),
      cell: ({ row }) => <time dateTime={row.original.occurred_at}>{date(row.original.occurred_at)}</time>,
    },
  ];
  return <Section title={label} action={<Freshness at={events.dataUpdatedAt} stale={events.isError && !!events.data} />}>
    <DataState query={events}>{({ items, next_cursor: next }) => <>
      {items.length ? <DataTable data={items} columns={columns} label={label} /> : <Empty>{t("暂无沙箱事件。", "No sandbox events yet.")}</Empty>}
      <Pager page={cursors.length + 1} next={next}
        onBack={() => setCursors((values) => values.slice(0, -1))}
        onNext={(value) => setCursors((values) => [...values, value])} />
    </>}</DataState>
  </Section>;
}

export function SandboxDetail() {
  const [toolbar, setToolbar] = useState<HTMLDivElement | null>(null);
  const { id = "" } = useParams();
  const { state } = useLocation();
  const initialOperation = typeof state?.sandboxOperation === "string" ? state.sandboxOperation : undefined;
  const { api, actor } = useApi();
  const cache = useQueryClient();
  const { t, date } = usePreferences();
  const path = resource("sandboxes", id);
  const sandbox = useQuery({
    queryKey: ["sandbox", actor.tenant_id, id],
    queryFn: ({ signal }) => api.read<Sandbox>(path, signal),
    refetchInterval: 5_000,
  });
  const readiness = useQuery({
    queryKey: ["sandbox-readiness", actor.tenant_id, id],
    queryFn: ({ signal }) => api.read<Readiness>(path + "/readiness", signal),
    enabled: Boolean(sandbox.data),
    refetchInterval: 5_000,
  });
  const observedTime = (value: string | null) => value
    ? <time dateTime={value}>{date(value)}</time>
    : <State value="unknown" />;
  const expiry = readiness.data?.hard_expiry;
  const expiryTitle = expiry?.reason === "delete_at" ? t("定时删除回收", "Scheduled deletion")
    : expiry?.reason === "max_runtime_seconds" ? t("累计时长到期", "Runtime budget exhausted")
    : expiry?.reason === "idle_delete_seconds" ? t("闲置删除结果", "Idle deletion result")
    : expiry?.reason === "idle_timeout_seconds" && readiness.data?.runtime_budget?.inactivity_policy_enabled ? t("闲置关机结果", "Idle shutdown result")
    : expiry?.reason === "idle_timeout_seconds" ? t("空闲动作结果", "Idle action result")
    : t("硬期限回收", "Hard deadline cleanup");
  return (
    <div className="page">
      <div className="flex flex-wrap gap-4">
        <Link to="/sandboxes" className="console-link">{t("全部沙箱", "All sandboxes")}</Link>
        <Link to={artifactURL} className="console-link">{t("我的产物", "My artifacts")}</Link>
      </div>
      <PageHeading title={t("沙箱详情", "Sandbox details")} description={id} refresh={false} action={<>
        <div className="contents" ref={setToolbar} />
        <Button type="button" variant="outline" onClick={() => {
        void sandbox.refetch();
        if (sandbox.data) void readiness.refetch();
      }}><RefreshCw aria-hidden="true" />{t("刷新", "Refresh")}</Button>
      </>} />
      <DataState query={sandbox}>{(item) => <>
        {item.provider_kind === "native_firecracker" && item.state === "UNKNOWN" && !sandbox.isError &&
          readiness.isSuccess && readiness.data.desired_state === "STOPPED" &&
          <Section title={t("尚未确认正常关机", "Graceful shutdown not verified")}>
            <div className="grid gap-2 text-sm" role="status">
              <p>{item.provider_state === "stopped"
                ? t("节点已确认虚拟机退出，缺少正常关机凭据。", "The host confirmed that the VM exited without proof of a graceful shutdown.")
                : t("提供方状态可能来自上一次观测。请先核验运行状态。", "The last provider observation may be stale. Reconcile the runtime state first.")}</p>
              {item.workspace_ids.length === 1 && <>
                <p>{t("请保留原工作盘和写租约。可从已确认的检查点恢复为独立副本，检查点之后的修改可能未保存。",
                  "Keep the original disk and writer lease. Restore a confirmed checkpoint to a separate copy. Later changes may be missing.")}</p>
              </>}
            </div>
          </Section>}
        <Section title={t("运行状态", "Runtime status")} action={<Freshness at={sandbox.dataUpdatedAt} stale={sandbox.isError} />}>
          <Facts items={[
            [t("沙箱名称", "Sandbox name"), item.name?.trim() || readiness.data?.display_name || t("未命名沙箱", "Unnamed sandbox")],
            [t("平台状态", "Platform state"), <State value={item.state} />],
            [t("提供方原始状态", "Provider state"), <State value={item.provider_state ?? "unknown"} />],
            [item.runtime_budget?.inactivity_policy_enabled ? t("本次运行硬期限", "Current run deadline") : t("硬期限", "Hard deadline"), inactiveBoot(item) ? "—" : observedTime(item.hard_expires_at)],
            [t("项目", "Project"), <Link className="console-link font-mono text-xs" to={resource("projects", item.project_id)}>{item.project_id}</Link>],
            [t("模板修订", "Template revision"), <code className="break-all text-xs">{item.template_revision_id}</code>],
            [t("环境计划", "Environment plan"), item.plan_id
              ? <code className="break-all text-xs">{item.plan_id}</code>
              : t("按固定模板创建", "Created from a pinned template")],
            [t("运行提供方", "Runtime provider"), <Link className="console-link font-mono text-xs" to="/runtime-providers">{item.runtime_instance_id}</Link>],
            ["vCPU", item.vcpu ?? <State value="unknown" />],
            [t("内存", "Memory"), item.memory_mb ? item.memory_mb + " MiB" : <State value="unknown" />],
            ...(item.disk_size_mb ? [
              [t("磁盘", "Disk"), item.disk_size_mb.toLocaleString() + " MiB"],
            ] satisfies Parameters<typeof Facts>[0]["items"] : []),
          ]} />
        </Section>
        {item.runtime_budget?.inactivity_policy_enabled && <InactivityPanel key={`inactivity:${item.sandbox_id}`} item={item}
          budget={item.runtime_budget} stale={sandbox.isError || readiness.isError || readiness.data?.desired_state === "DELETED"} />}
        {!sandbox.isError && item.is_owner !== false && <ArtifactList key={`artifacts:${item.sandbox_id}`} sandboxID={item.sandbox_id} />}
        <Section title={t("Guest 就绪记录", "Guest readiness evidence")}>
          <DataState query={readiness}>{(record) => <Facts items={[
            [t("Guest Agent 就绪", "Guest agent ready"), <State value={record.guest_agent_ready ? "ready" : record.observed_at ? "not_ready" : "unknown"} />],
            [t("构建校验", "Build verification"), <State value={record.build_verified ? "verified" : "unverified"} />],
            [t("工作副本就绪", "Workspace ready"), <State value={record.workspace_ready ? "ready" : record.observed_at ? "not_ready" : "unknown"} />],
            ["envd", record.envd_version ?? <State value="unknown" />],
            [t("观测时间", "Observed"), observedTime(record.observed_at)],
            [t("目标状态", "Desired state"), <State value={record.desired_state} />],
            [t("提供方接受终止请求", "Provider accepted termination"), observedTime(record.provider_termination_accepted_at)],
            [t("提供方实例结束时间", "Provider instance ended"), observedTime(record.provider_end_at)],
          ]} />}</DataState>
        </Section>
        {expiry && <Section title={expiryTitle}
          action={<Freshness at={readiness.dataUpdatedAt} stale={readiness.isError} />}>
          <Facts items={[
            [t("已核验状态", "Verified state"), <State value={expiry.state} />],
            [t("回收操作", "Cleanup operation"), <Link className="console-link font-mono text-xs" to={resource("operations", expiry.operation_id)}>{expiry.operation_id}</Link>],
            ...(expiry.last_checkpoint_id ? [
              [t("最后确认的检查点", "Last confirmed checkpoint"), <code>{expiry.last_checkpoint_id}</code>],
              [t("检查点代次", "Checkpoint generation"), expiry.last_checkpoint_generation ?? <State value="unknown" />],
              [t("检查点时间", "Checkpoint time"), observedTime(expiry.last_checkpoint_at ?? null)],
            ] satisfies Parameters<typeof Facts>[0]["items"] : []),
            ...(expiry.save_state ? [
              [t("回收前保存", "Save before reclamation"), <State value={expiry.save_state} />],
              [t("未确认时段起点", "Unconfirmed since"), observedTime(expiry.unconfirmed_since ?? null)],
              [t("停机确认时间", "Stop confirmed at"), observedTime(expiry.unconfirmed_until ?? null)],
            ] satisfies Parameters<typeof Facts>[0]["items"] : []),
            ...(expiry.reason_code ? [
              [t("恢复状态", "Recovery status"), <code>{expiry.reason_code}</code>],
              [t("保存错误", "Checkpoint error"), <code>{expiry.checkpoint_error}</code>],
              [t("未确认的代次", "Unconfirmed generation"), expiry.unconfirmed_generation ?? <State value="unknown" />],
            ] satisfies Parameters<typeof Facts>[0]["items"] : []),
            ...(expiry.native_recovery ? [
              [t("Native 恢复盘", "Native recovery disk"), <code>{expiry.native_recovery.asset_id}</code>],
              [t("大小（字节）", "Size (bytes)"), expiry.native_recovery.size_bytes],
            ] satisfies Parameters<typeof Facts>[0]["items"] : []),
          ]} />
          {expiry.reason_code && <p role="alert" className="mt-3 text-sm">
            {expiry.native_recovery
              ? t("请保留恢复盘，核对原主机和写入者已停机后，在隔离环境检查副本。", "Keep the recovery disk. Confirm the original host stopped the writer before inspecting a separate copy.")
              : t("请在工作副本中校验最近的检查点，再恢复为一个新副本。", "Verify the latest checkpoint in the workspace and restore it as a new copy.")}
          </p>}
          {expiry.uncheckpointed_changes_possible && <p className="mt-3 text-sm text-muted-foreground">
            {t("最后一次检查点之后可能有未保存的 Guest 修改。", "Guest changes after the last checkpoint may be unsaved.")}
          </p>}
        </Section>}
        {item.provider_kind === "native_firecracker" && item.state !== "DELETED" &&
          <SandboxSettings key={item.sandbox_id} item={item} />}
        {readiness.data && <SandboxBudget key={`budget:${item.sandbox_id}`} item={item} readiness={readiness.data}
          observedAt={readiness.dataUpdatedAt} stale={readiness.isError || sandbox.isError}
          refresh={() => Promise.all([
            cache.invalidateQueries({ queryKey: ["sandbox", actor.tenant_id, id] }),
            cache.invalidateQueries({ queryKey: ["sandbox-readiness", actor.tenant_id, id] }),
            cache.invalidateQueries({ queryKey: ["sandboxes", actor.tenant_id] }),
          ])} />}
        {item.state === "RUNNING" && <Link className="console-link w-fit" to={queryPath("/network-policies", { sandbox_id: item.sandbox_id })}>
          {t("查看网络策略", "View network policy")}
        </Link>}
        <SandboxActions toolbar={toolbar} key={`actions:${item.sandbox_id}`} item={item} initialOperation={initialOperation}
          forkSnapshotID={readiness.isError || sandbox.isError ? undefined : readiness.data?.fork_snapshot_id}
          power={readiness.isError || sandbox.isError ? undefined : readiness.data?.supported_power_actions} />
        {readiness.data && <SandboxSchedule key={`schedule:${item.sandbox_id}`} item={item} schedule={readiness.data}
          stale={readiness.isError || sandbox.isError} />}
        {item.is_owner !== false && item.workspace_ids.map((workspaceID) => <AttachedStorage key={workspaceID} id={workspaceID} />)}
        <SandboxEventHistory key={`events:${item.sandbox_id}`} sandboxID={item.sandbox_id} />
      </>}</DataState>
    </div>
  );
}
