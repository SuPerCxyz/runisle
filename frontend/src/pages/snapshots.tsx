import { useState } from "react";
import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import type { CellContext, ColumnDef } from "@tanstack/react-table";
import { RefreshCw } from "lucide-react";
import { DataTable, Pager } from "@/components/data-table";
import { DataState, Empty, Freshness, PageHeading, State } from "@/components/page";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { queryPath, resource, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

import { SnapshotReclaim, SnapshotStorage, type SandboxSnapshot } from "./snapshot-reclaim";

type Snapshot = SandboxSnapshot & {
  name: string; created_at: string; stale?: boolean;
  sandbox_id: string; sandbox_name: string; project_id: string; project_name: string; artifact_manifest_id: string;
};

function Identity({ name, id }: { name: string; id: string }) {
  return <div className="flex items-baseline gap-2">
    {name?.trim() && <span className="font-medium">{name}</span>}
    <code className={name?.trim() ? "text-xs text-muted-foreground" : "text-xs"}>{id}</code>
  </div>;
}

function SnapshotState({ state }: { state: string }) {
  const { t } = usePreferences();
  if (state === "ready") return <Badge variant="secondary">{t("未消费", "Unconsumed")}</Badge>;
  if (state === "consumed") return <Badge variant="outline">{t("已消费", "Consumed")}</Badge>;
  return <State value={state} />;
}

// A stable cell keeps the confirmation open while the server refreshes eligibility.
function SnapshotActions({ row }: CellContext<Snapshot, unknown>) {
  const { t } = usePreferences();
  const item = row.original;
  return <div className="flex items-center gap-3">
    <Link className="console-link" to={resource("sandboxes", item.sandbox_id)}>{t("打开沙箱", "Open sandbox")}</Link>
    <SnapshotReclaim key={item.snapshot_id} item={item} stale={!!item.stale}
      source={{ sandbox_id: item.sandbox_id, name: item.sandbox_name, project_id: item.project_id }} />
  </div>;
}

export default function Snapshots() {
  const { api, actor } = useApi();
  const { t, language, date } = usePreferences();
  const [pages, setPages] = useState<string[]>([]);
  const cursor = pages.at(-1);
  const query = useQuery({
    queryKey: ["sandbox-snapshots", actor.tenant_id, actor.user_id, cursor],
    queryFn: ({ signal }) => api.read<Page<Snapshot>>(queryPath("/sandbox-snapshots", { cursor, limit: 25 }), signal),
    refetchInterval: 5_000, gcTime: 0,
  });
  const columns: ColumnDef<Snapshot>[] = [
    { accessorKey: "snapshot_id", header: t("快照", "Snapshot"),
      cell: ({ row }) => <Identity name={row.original.name} id={row.original.snapshot_id} /> },
    { accessorKey: "sandbox_id", header: t("来源沙箱", "Source sandbox"),
      cell: ({ row }) => <Identity name={row.original.sandbox_name} id={row.original.sandbox_id} /> },
    { accessorKey: "project_id", header: t("所属项目", "Project"),
      cell: ({ row }) => <Identity name={row.original.project_name} id={row.original.project_id} /> },
    { accessorKey: "created_at", header: t("创建时间", "Created"),
      cell: ({ row }) => <time dateTime={row.original.created_at}>{date(row.original.created_at)}</time> },
    { accessorKey: "kind", header: t("类型", "Type"),
      cell: ({ row }) => row.original.kind === "vm_full" ? t("完整快照", "Full VM") : row.original.kind },
    { accessorKey: "state", header: t("状态", "Status"),
      cell: ({ row }) => <SnapshotState state={row.original.state} /> },
    { accessorKey: "size_bytes", header: t("原逻辑大小", "Original logical size"),
      cell: ({ row }) => <span className="tabular-nums">{row.original.size_bytes.toLocaleString(language)} {t("字节", "bytes")}</span> },
    { id: "storage", header: t("快照文件", "Snapshot files"),
      cell: ({ row }) => <SnapshotStorage item={row.original} /> },
    { id: "action", header: t("操作", "Actions"), cell: SnapshotActions },
  ];
  const title = t("虚拟机快照", "VM snapshots");
  return <div className="page">
    <PageHeading title={title} description={t(
      "仅可回收已消费且未被引用的快照文件。实际磁盘占用未知，回收后保留历史。",
      "Only consumed, unreferenced files can be reclaimed. Disk usage is unknown. History is retained.")}
      refresh={false}
      action={<div className="flex flex-wrap items-center justify-end gap-4">
        <Freshness at={query.dataUpdatedAt} stale={query.isError && !!query.data} />
        <Button variant="outline" size="sm" disabled={query.isFetching} onClick={() => void query.refetch()}>
          <RefreshCw />{t("刷新", "Refresh")}
        </Button>
        <Link className="console-link" to="/image-catalog">{t("镜像目录", "Image catalog")}</Link>
      </div>} />
    <DataState query={query}>{(page) => <>
      {page.items.length
        ? <DataTable data={query.isError ? page.items.map(item => ({ ...item, stale: true })) : page.items} columns={columns} label={title} />
        : <Empty>{t("当前页没有可见的虚拟机快照。", "No VM snapshots are visible on this page.")}</Empty>}
      <Pager page={pages.length + 1} next={page.next_cursor}
        onBack={() => setPages((p) => p.slice(0, -1))}
        onNext={(next) => setPages((p) => [...p, next])} />
    </>}</DataState>
  </div>;
}
