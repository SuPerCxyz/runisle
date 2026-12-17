import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Bar, BarChart, XAxis, YAxis } from "recharts";
import { Activity, ArrowUpRight, Box, Folder, Cpu, RefreshCw } from "lucide-react";
import type { ColumnDef } from "@tanstack/react-table";
import { type Page, type Project, type Sandbox, resource } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { DataState, Empty, Freshness, PageHeading, Section, State } from "@/components/page";
import { projectKinds } from "./projects";
import { DataTable } from "@/components/data-table";
import { ChartContainer, ChartTooltip, ChartTooltipContent } from "@/components/ui/chart";
import { Card, CardContent, CardHeader, CardTitle } from "@/components/ui/card";
import { Button } from "@/components/ui/button";
import { EventTable, latestOperations, useActivity } from "./operations";

// shadcn-admin dashboard cards and overview chart use only observed control-plane records.
export default function Overview() {
  const { actor, api } = useApi();
  const { t, language } = usePreferences();
  const events = useActivity();
  const projects = useQuery({
    queryKey: ["projects", actor.tenant_id, actor.user_id, "overview"], gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<Page<Project>>("/projects?limit=50", signal),
  });
  const sandboxes = useQuery({
    queryKey: ["sandboxes", actor.tenant_id, actor.user_id, "overview"], gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<Page<Sandbox>>("/sandboxes?limit=50", signal), refetchInterval: 15_000,
  });
  const hosts = useQuery({
    queryKey: ["hosts", actor.tenant_id, actor.user_id, "overview"], enabled: actor.role === "admin",
    queryFn: ({ signal }) => api.read<Page<{ health: string; capacity: { active_guests: number; guest_slots: number } }>>("/hosts?limit=25", signal),
    retry: false, gcTime: 0, refetchInterval: 15_000,
  });
  const online = actor.role === "admin" && hosts.isSuccess ? hosts.data.items.filter((host) => host.health === "online") : [];
  const running = sandboxes.data?.items.filter((item) => item.state === "RUNNING");
  const allocated = (key: "vcpu" | "memory_mb") => running?.every((item) => item[key] != null)
    ? running.reduce((sum, item) => sum + (item[key] ?? 0), 0) : undefined;
  const values = [
    { label: t("项目", "Projects"), to: "/projects", icon: Folder, query: projects, count: projects.data?.items.length, more: !!projects.data?.next_cursor },
    { label: t("沙箱", "Sandboxes"), to: "/sandboxes", icon: Box, query: sandboxes, count: sandboxes.data?.items.length, more: !!sandboxes.data?.next_cursor },
    { label: t("运行中", "Running"), to: "/lifecycle", icon: Cpu, query: sandboxes, count: running?.length, more: !!sandboxes.data?.next_cursor },
    { label: t("活动操作", "Active operations"), to: "/operations", icon: Activity, query: events,
      count: events.data && latestOperations(events.data.items).filter((item) => ["running", "pending", "cancel_requested"].includes(item.state)).length, more: !!events.data?.partial },
  ];
  const columns: ColumnDef<Project>[] = [
    {
      accessorKey: "name", header: t("项目", "Project"),
      cell: ({ row }) => <Link className="console-link font-semibold" to={resource("projects", row.original.project_id)}>{row.original.name}</Link>,
    },
    { accessorKey: "project_kind", header: t("类型", "Kind"), cell: ({ row }) => <span className="text-muted-foreground">{projectKinds[row.original.project_kind] ? t(...projectKinds[row.original.project_kind]) : row.original.project_kind}</span> },
    { accessorKey: "state", header: t("状态", "State"), cell: ({ row }) => <State value={row.original.state} /> },
  ];
  return (
    <div className="page">
      <PageHeading title={t("运行总览", "Operations overview")} description={t("查看沙箱分配情况、节点健康和失败操作。", "Review sandbox allocations, host health and failed operations.")}
        refresh={false}
        action={<>
          <Button variant="outline" onClick={() => void Promise.all([events.refetch(), projects.refetch(), sandboxes.refetch(), actor.role === "admin" && hosts.refetch()])}>
            <RefreshCw aria-hidden="true" />{t("刷新", "Refresh")}
          </Button>
          <Button asChild><Link to="/sandboxes">{t("管理沙箱", "Manage sandboxes")}<ArrowUpRight aria-hidden="true" /></Link></Button>
        </>} />
      <div className="grid gap-4 sm:grid-cols-2 lg:grid-cols-4" role="group" aria-label={t("资源用量", "Resource usage")}>
        {values.map(({ count, icon: Icon, label, more, to, query }) => (
          <Card key={to}>
            <CardHeader className="flex flex-row items-center justify-between space-y-0 pb-2">
              <CardTitle className="text-sm font-medium"><Link to={to} className="console-link">{label}</Link></CardTitle>
              <Icon aria-hidden="true" className="size-4 shrink-0 text-muted-foreground" />
            </CardHeader>
            <CardContent>
              <div className="text-2xl font-bold tabular-nums">{count === undefined ? "—" : new Intl.NumberFormat(language).format(count)}{more && "+"}</div>
              <Freshness at={query.dataUpdatedAt} stale={query.isError} />
            </CardContent>
          </Card>
        ))}
      </div>
      <DataState query={sandboxes}>{(page) =>
        <div className="flex flex-wrap items-center justify-between gap-3 border-y py-3 text-sm">
          <p className="text-muted-foreground">{page.next_cursor
            ? t("本页运行中沙箱的已分配规格", "Allocations for running sandboxes on this page")
            : t("运行中沙箱的已分配规格", "Allocations for running sandboxes")}</p>
          <strong className="tabular-nums">{allocated("vcpu") ?? "—"} vCPU · {allocated("memory_mb") ?? "—"} MiB</strong>
        </div>
      }</DataState>
      <div className="grid min-w-0 gap-4 lg:grid-cols-[minmax(0,4fr)_minmax(0,3fr)]">
        <Section title={t("事件趋势", "Event volume")} description={t("按天统计已读取的事件", "Loaded events, grouped by day")}
          action={<Freshness at={events.dataUpdatedAt} stale={events.isError && !!events.data} />}>
          <DataState query={events}>{({ items }) => {
            const daily = new Map<string, number>();
            const date = new Intl.DateTimeFormat(language, { month: "2-digit", day: "2-digit" });
            for (const event of items) {
              const day = date.format(new Date(event.created_at));
              daily.set(day, (daily.get(day) ?? 0) + 1);
            }
            const series = [...daily].map(([day, count]) => ({ day, count })).slice(-10);
            return series.length ? (
              <ChartContainer className="h-[250px] w-full aspect-auto lg:h-[350px]" config={{ count: { label: t("事件数", "Events"), color: "var(--primary)" } }}>
                <BarChart accessibilityLayer data={series}>
                  <XAxis dataKey="day" stroke="#888888" fontSize={12} tickLine={false} axisLine={false} />
                  <YAxis stroke="#888888" fontSize={12} allowDecimals={false} tickLine={false} axisLine={false} width={32} />
                  <ChartTooltip content={<ChartTooltipContent />} />
                  <Bar isAnimationActive="auto" maxBarSize={56} dataKey="count" fill="currentColor" className="fill-primary" radius={[4, 4, 0, 0]} />
                </BarChart>
              </ChartContainer>
            ) : <Empty>{t("收到操作事件后显示趋势。", "The chart will appear once operation events arrive.")}</Empty>;
          }}</DataState>
        </Section>
        <Section title={t("基础设施", "Infrastructure")}>
          {actor.role === "admin" && <div className="flex items-center justify-between border-b py-2">
            <Link className="console-link" to="/hosts">{t("Native 节点", "Native hosts")}</Link>
            <span>{hosts.isSuccess ? t(`在线 ${online.length} / ${hosts.data.items.length}${hosts.data.next_cursor ? "+" : ""}`,
              `Online ${online.length} / ${hosts.data.items.length}${hosts.data.next_cursor ? "+" : ""}`) : <State value="unknown" />}</span>
          </div>}
          {actor.role === "admin" && hosts.isSuccess && hosts.data.items.length > online.length &&
            <p className="py-2 text-sm text-destructive" role="status">{t("部分节点未在线，请检查节点状态。", "Some hosts are offline. Review host health.")}</p>}
          {online.length > 0 && hosts.isSuccess && !hosts.data.next_cursor &&
            <div className="flex items-center justify-between gap-3 border-b py-2 text-sm">
              <span>{t("近期采样 · 运行中 / 容量", "Latest sample · Active / capacity")}</span>
              <span className="font-medium tabular-nums">{online.reduce((sum, host) => sum + host.capacity.active_guests, 0)} / {online.reduce((sum, host) => sum + host.capacity.guest_slots, 0)}</span>
            </div>}
          <div className="flex items-center justify-between gap-3 py-3">
            <Link className="console-link" to="/runtime-providers">{t("运行提供方", "Runtime providers")}</Link>
            <span className="text-muted-foreground">{t("查看能力与状态", "Capabilities and status")}</span>
          </div>
        </Section>
      </div>
      <div className="grid min-w-0 gap-4 lg:grid-cols-[minmax(0,4fr)_minmax(0,3fr)]">
        <Section title={t("项目", "Projects")} description={t("当前页可见项目", "Projects visible on the current page")}
          action={<Link to="/projects" className="console-link">{t("管理项目", "Manage projects")}</Link>}>
          <DataState query={projects}>{(page) => page.items.length > 0
            ? <DataTable data={page.items.slice(0, 8)} columns={columns} label={t("项目预览", "Project preview")} />
            : <Empty action={<Link to="/projects" className="console-link">{t("前往项目", "Go to projects")}</Link>}>{t("当前租户没有可见的项目。", "This tenant has no visible projects.")}</Empty>
          }</DataState>
        </Section>
        <Section title={t("失败队列", "Failed operations")} action={<Link className="console-link" to="/operations">{t("查看操作", "View operations")}</Link>}>
          <DataState query={events}>{({ items }) => {
            const failed = latestOperations(items).filter((item) => item.state === "failed").slice(0, 6);
            return failed.length ? <EventTable events={failed} operationsOnly /> : <Empty>{t("已读取的活动中没有失败操作。", "No failed operations in the loaded activity.")}</Empty>;
          }}</DataState>
        </Section>
      </div>

    </div>
  );
}
