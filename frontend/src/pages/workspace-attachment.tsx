import { useId, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { ErrorPanel, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Label } from "@/components/ui/label";
import { queryPath, resource, type Operation, type Page, type Sandbox, type Workspace } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

export function WorkspaceAttachment({ item, action, disabled, onOperation }: {
  item: Sandbox;
  action: "attach" | "detach";
  disabled: boolean;
  onOperation: (id: string) => void;
}) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const input = useId();
  const attach = action === "attach";
  const [cursor, setCursor] = useState("");
  const [id, setID] = useState("");
  const available = useQuery({
    queryKey: ["attachment-candidates", actor.tenant_id, actor.user_id, item.project_id, cursor],
    queryFn: ({ signal }) => api.read<Page<Workspace>>(queryPath("/workspaces", { project_id: item.project_id, cursor, limit: 50 }), signal),
    enabled: attach,
    gcTime: 0,
    refetchOnWindowFocus: true,
  });
  if (attach && available.isError) return <ErrorPanel error={available.error} retry={() => void available.refetch()} />;
  const options = available.data?.items.filter((row) => !row.plan_id && !row.writer_lease_owner &&
    row.last_checkpoint_id && row.current_generation === row.checkpoint_generation) ?? [];
  const selected = options.find((row) => row.workspace_id === id);
  const target = attach ? selected?.workspace_id : item.workspace_ids[0];
  const label = attach ? t("绑定并启动沙箱", "Attach and start sandbox") : t("解除工作副本绑定", "Detach workspace");
  const changePage = (value: string) => { setID(""); setCursor(value); };
  return <Section title={t("工作副本绑定", "Workspace attachment")}>
    <div className="grid gap-3">
      {attach ? <>
        <Label htmlFor={input}>{t("选择已保存的工作副本", "Select a saved workspace")}</Label>
        <select id={input} value={selected?.workspace_id ?? ""} disabled={available.isFetching || disabled}
          className="h-9 w-full min-w-0 max-w-full rounded-md border bg-background px-2 text-sm"
          onChange={(event) => setID(event.target.value)}>
          <option value="">{available.isPending ? t("读取中…", "Loading…") : t("选择工作副本", "Select workspace")}</option>
          {options.map((row) => <option key={row.workspace_id} value={row.workspace_id}>
            {row.name} · {row.current_generation} · {row.workspace_id}
          </option>)}
        </select>
        <p className="text-sm text-muted-foreground">{t(
          "仅列出本页中已保存、无活跃写者且未固定环境的工作副本。绑定后立即启动计算，可能产生费用。",
          "Only saved workspaces on this page without a current writer or pinned plan are shown. Attaching starts compute and may incur charges.")}</p>
        <div className="flex flex-wrap gap-2">
          <Button type="button" variant="outline" disabled={available.isFetching || disabled} onClick={() => void available.refetch()}>{t("刷新列表", "Refresh list")}</Button>
          {cursor && <Button type="button" variant="outline" onClick={() => changePage("")}>{t("首页", "First page")}</Button>}
          {available.data?.next_cursor && <Button type="button" variant="outline" onClick={() => changePage(available.data?.next_cursor ?? "")}>{t("下一页", "Next page")}</Button>}
        </div>
      </> : <p className="text-sm text-muted-foreground">{t("沙箱已停止。解除绑定会保留原工作副本和检查点。", "The sandbox has stopped. Detaching keeps the workspace and its checkpoints.")}</p>}
      {target && <Link className="console-link min-w-0 break-all font-mono text-xs" to={resource("workspaces", target)}>{target}</Link>}
      <div><ActionDialog variant="outline" trigger={label} title={label} disabled={!target || disabled || (attach && available.isFetching)}
        version={item.version} refreshVersion={async () => (await api.read<Sandbox>(resource("sandboxes", item.sandbox_id))).version}
        description={attach ? t(
          `将按原构建启动计算，可能产生费用。Guest 将恢复工作副本「${selected?.name}」的最新已保存检查点。原期限和剩余运行预算不变。`,
          `Starting the pinned build may incur charges. The Guest will restore the latest saved checkpoint for “${selected?.name}”. Deadlines and the remaining budget are unchanged.`)
          : t("再次核验原实例已停机，然后解除绑定。不会启动计算或删除文件。", "Verify shutdown again and detach. This does not start compute or delete files.")}
        onSubmit={async (_, version) => {
          if (!target) throw new Error(t("工作副本状态已变化，请重新选择。", "Workspace changed. Please select it again."));
          const base = resource("workspaces", target) + "/attachments";
          const op = attach
            ? await api.write<Operation>("POST", base, { sandbox_id: item.sandbox_id }, version)
            : await api.write<Operation>("DELETE", base + "/" + encodeURIComponent(item.sandbox_id), undefined, version);
          onOperation(op.operation_id);
          void cache.invalidateQueries({ queryKey: ["sandbox", actor.tenant_id, item.sandbox_id] });
          void cache.invalidateQueries({ queryKey: ["attachment-candidates", actor.tenant_id] });
        }} /></div>
    </div>
  </Section>;
}
