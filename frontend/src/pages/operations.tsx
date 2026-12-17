import { Tabs, TabsList, TabsTrigger, TabsContent } from "@/components/ui/tabs";
import { useEffect, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { RefreshCw } from "lucide-react";
import { type AppEvent, type Events, type Operation, type ApiClient, resource, watchOperation } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { DataTable } from "@/components/data-table";

async function loadEvents(api: ApiClient, signal: AbortSignal) {
  let after = 0;
  const items: AppEvent[] = [];
  for (let page = 0; page < 10; page++) {
    const result = await api.read<Events>("/events?after=" + after, signal);
    items.push(...result.items);
    if (result.items.length < 100) return { items, partial: false };
    after = result.next_cursor;
  }
  return { items, partial: true };
}

export function useActivity() {
  const { api, actor } = useApi();
  return useQuery({
    queryKey: ["events", actor.tenant_id],
    queryFn: ({ signal }) => loadEvents(api, signal),
    refetchInterval: 5_000,
  });
}

export function useOperation(id: string) {
  const { api, actor } = useApi();
  return useQuery({
    queryKey: ["operation", actor.tenant_id, id],
    queryFn: ({ signal }) => api.read<Operation>(resource("operations", id), signal),
    enabled: !!id,
    refetchInterval: (query) => watchOperation(query.state.data) ? 900 : false,
  });
}

export function latestOperations(events: AppEvent[]) {
  const operations = new Map<string, AppEvent>();
  for (const event of events) {
    if (event.operation_id) operations.set(event.operation_id, event);
  }
  return [...operations.values()].sort((first, second) => second.sequence - first.sequence);
}

const eventKinds: Record<string, [string, string]> = {
  "operation.accepted": ["操作已受理", "Operation accepted"],
  "operation.claimed": ["开始执行", "Execution started"],
  "operation.finished": ["执行结束", "Execution finished"],
  "operation.cancel": ["请求取消", "Cancellation requested"],
  "operation.retry": ["请求重试", "Retry requested"],
  "sandbox.observed": ["沙箱状态更新", "Sandbox state updated"],
  "project.create": ["新建项目", "Project created"],
  "workspace.create": ["创建工作副本", "Workspace created"],
};
const operationErrors: Record<string, [string, string]> = {
  PROVIDER_TERMINATION_UNVERIFIED: ["关机结果未核实。请先查看原沙箱状态和已保存的检查点。", "Shutdown was not verified. Inspect the original sandbox and confirmed checkpoints."],
  TARGET_ORIGIN_DENIED: ["浏览器请求超出授权目标范围。", "The browser request was outside the authorized target."],
};

export function EventTable({ events, operationsOnly = false }: { events: AppEvent[]; operationsOnly?: boolean }) {
  const { t, date } = usePreferences();
  const label = t("操作事件", "Operation events");
  const eventLabel = (kind: string) => eventKinds[kind] ? t(...eventKinds[kind]) : kind;
  const columns: ColumnDef<AppEvent>[] = [
    {
      accessorKey: "kind", header: t("事件", "Event"),
      cell: ({ row }) => row.original.operation_id
        ? <Link className="console-link font-medium" title={row.original.kind} to={resource("operations", row.original.operation_id)}>{eventLabel(row.original.kind)}</Link>
        : <span className="font-medium" title={row.original.kind}>{eventLabel(row.original.kind)}</span>,
    },
    { accessorKey: "state", header: t("状态", "State"), cell: ({ row }) => <State value={row.original.state} /> },
    { accessorKey: "created_at", header: t("时间", "Time"), cell: ({ row }) => <time className="tabular-nums" dateTime={row.original.created_at}>{date(row.original.created_at)}</time> },
  ];
  if (!events.length) return <Empty>{operationsOnly ? t("没有可见的操作。", "No operations are visible.") : t("还没有事件。", "No events yet.")}</Empty>;
  return <DataTable columns={columns} data={events} label={label} />;
}

export function Operations() {
  const { t } = usePreferences();
  const events = useActivity();
  const [filter, setFilter] = useState("all");
  return (
    <div className="page">
      <PageHeading title={t("操作", "Operations")} description={t("查看后台操作、失败原因和执行记录。", "Inspect background operations, failures, and execution records.")}
        refresh={false}
        action={<Freshness at={events.dataUpdatedAt} stale={events.isError && !!events.data} />} />
      <section className="min-w-0" aria-label={t("活动队列", "Activity queue")}>
        <Tabs value={filter} onValueChange={setFilter} className="min-w-0 gap-4">
        <div className="page-tools">
          <TabsList aria-label={t("操作筛选", "Filter operations")}>
          {(["all", "failed", "active"] as const).map((value) => (
            <TabsTrigger key={value} value={value}>
              {value === "all" ? t("全部操作", "All operations") : value === "failed" ? t("失败", "Failed") : t("处理中", "In progress")}
            </TabsTrigger>
          ))}
          </TabsList>
          <Button type="button" variant="outline" size="sm" onClick={() => void events.refetch()}>
            <RefreshCw aria-hidden="true" />{t("刷新", "Refresh")}
          </Button>
        </div>
        <TabsContent value={filter} className="min-w-0">
          <DataState query={events}>{(result) => {
            const visible = latestOperations(result.items).filter((event) =>
              filter === "all" || (filter === "failed" ? event.state === "failed" : ["pending", "running", "cancel_requested"].includes(event.state)),
            );
            return (
              <>
                {result.partial && <p className="mb-3 text-muted-foreground">{t("已读取首 1,000 条事件。", "Showing operations from the first 1,000 events.")}</p>}
                <EventTable events={visible} operationsOnly />
              </>
            );
          }}</DataState>
        </TabsContent>
        </Tabs>
      </section>
    </div>
  );
}

export function OperationDetail() {
  const id = useParams().id ?? "";
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const queryClient = useQueryClient();
  const operation = useOperation(id);
  const finished = Boolean(operation.data && !watchOperation(operation.data));
  const resourceID = operation.data?.resource_id;
  useEffect(() => {
    if (!finished) return;
    void queryClient.invalidateQueries({ queryKey: ["events", actor.tenant_id] });
    if (resourceID?.startsWith("prj_")) {
      void queryClient.invalidateQueries({ queryKey: ["projects", actor.tenant_id] });
      void queryClient.invalidateQueries({ queryKey: ["project", actor.tenant_id, resourceID] });
    }
  }, [finished, resourceID, queryClient, actor.tenant_id]);
  const change = useMutation({
    mutationFn: (action: "cancel" | "retry") => {
      if (!operation.data) throw new Error("No operation selected.");
      return api.write<Operation>("POST", resource("operations", id) + "/" + action, undefined, operation.data.version);
    },
    onSuccess: (result) => {
      queryClient.setQueryData(["operation", actor.tenant_id, id], result);
      void queryClient.invalidateQueries({ queryKey: ["events"] });
    },
  });
  return (
    <div className="page">
      <Link to="/operations" className="console-link w-fit">{t("全部操作", "All operations")}</Link>
      <PageHeading title={t("操作详情", "Operation details")} description={id} refresh={false} action={<>
              {actor.role !== "viewer" && operation.data?.can_cancel && (operation.data.state === "pending" || operation.data.state === "running") &&
                <Button type="button" variant="outline" disabled={change.isPending} onClick={() => change.mutate("cancel")}>{t("取消操作", "Cancel operation")}</Button>}
              {actor.role !== "viewer" && operation.data?.can_retry && operation.data.state === "failed" && operation.data.error_code !== "PROVIDER_TERMINATION_UNVERIFIED" &&
                <Button type="button" variant="outline" disabled={change.isPending} onClick={() => change.mutate("retry")}>{t("重试操作", "Retry operation")}</Button>}
              <Button type="button" variant="ghost" onClick={() => void operation.refetch()}>{t("刷新", "Refresh")}</Button>
      </>} />
      <Section title={t("后台状态", "Background state")} action={<Freshness at={operation.dataUpdatedAt} stale={operation.isError && !!operation.data} />}>
        <DataState query={operation}>{(item) => (
          <div className="space-y-4">
            <div className="flex flex-wrap gap-3"><State value={item.state} />
              {item.resource_id && <p className="min-w-0 break-all font-mono text-xs text-muted-foreground">{item.resource_id}</p>}
            </div>
            {item.error_code && operationErrors[item.error_code] && <p className="text-destructive">{t(...operationErrors[item.error_code])}</p>}
            {(item.error_message || item.error_code) && <p className="break-words text-destructive" role="status">{item.error_message} {item.error_code && <code className="break-all">{item.error_code}</code>}</p>}
            {item.error_code === "PROVIDER_TERMINATION_UNVERIFIED" && item.resource_id?.startsWith("sandbox_") &&
              <Link className="console-link" to={resource("sandboxes", item.resource_id)}>{t("查看原沙箱", "View original sandbox")}</Link>}
            {item.result_checkpoint && <Facts items={[
              [t("已保存检查点", "Saved checkpoint"), <code>{item.result_checkpoint.checkpoint_id}</code>],
              [t("已保存代次", "Saved generation"), item.result_checkpoint.checkpoint_generation],
              [t("持久化范围", "Durability scope"), item.result_checkpoint.durability_scope],
            ]} />}
            {item.observed_mount_state && <Facts items={[
              [t("工作副本验证结果", "Workspace verification"), item.observed_mount_state === "materialized"
                ? t("Guest 已核验检查点和写租约", "Guest confirmed checkpoint and writer lease")
                : t("已核验停机并解除绑定", "Shutdown verified and workspace detached")],
            ]} />}
            {change.error && <ErrorPanel error={change.error} />}
          </div>
        )}</DataState>
      </Section>
    </div>
  );
}
