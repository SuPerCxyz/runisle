import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { DataState, Empty } from "@/components/page";
import { Pager } from "@/components/data-table";
import { Button } from "@/components/ui/button";
import { queryPath, resource, type Checkpoint, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

export function CheckpointHistory({ workspaceID, latestID, selectedID, select }: {
  workspaceID: string;
  latestID: string;
  selectedID: string;
  select: (checkpoint?: Checkpoint) => void;
}) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [open, setOpen] = useState(false);
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const history = useQuery({
    queryKey: ["workspace-checkpoints", actor.tenant_id, workspaceID, latestID, cursor],
    queryFn: ({ signal }) => api.read<Page<Checkpoint>>(queryPath(resource("workspaces", workspaceID) + "/checkpoints", { cursor, limit: 20 }), signal),
    enabled: open,
  });
  return <div className="mt-4 grid min-w-0 gap-2 border-t pt-3">
    <Button type="button" variant="outline" size="sm" className="w-fit justify-self-end" aria-expanded={open} onClick={() => setOpen(!open)}>
      {t("保存历史", "Checkpoint history")}
    </Button>
    {open && <DataState query={history}>{(page) => <>
      {page.items.length ? <ul aria-label={t("保存历史", "Checkpoint history")} className="record-list divide-y" tabIndex={0}>
        {page.items.map((item) => <li key={item.checkpoint_id} className="justify-between">
          <div className="flex items-center gap-3">
            <span>{t("代数", "Generation")} {item.checkpoint_generation} · <time dateTime={item.created_at}>{date(item.created_at)}</time></span>
            <code className="break-all text-xs text-muted-foreground">{item.checkpoint_id}</code>
          </div>
          <Button type="button" size="sm" variant="outline" aria-pressed={item.checkpoint_id === selectedID}
            onClick={() => select(item.checkpoint_id === latestID ? undefined : item)}>
            {item.checkpoint_id === selectedID ? t("当前选择", "Selected") : t("选择检查点", "Select checkpoint")}
          </Button>
        </li>)}
      </ul> : <Empty>{t("此工作副本尚无检查点。", "This workspace has no checkpoint yet.")}</Empty>}
      <Pager page={cursors.length + 1} next={page.next_cursor}
        onBack={() => setCursors((values) => values.slice(0, -1))}
        onNext={(next) => setCursors((values) => [...values, next])} />
    </>}</DataState>}
  </div>;
}
