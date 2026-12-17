import { Choice, ChoiceItem } from "@/components/choice";
import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { Pager } from "@/components/data-table";
import { DataState, Empty, Facts, Freshness, Section, State } from "@/components/page";
import { useProjectAccess } from "@/components/project-access";
import { queryPath, resource, type Page, type Workspace } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { CheckpointHistory } from "./checkpoint-history";
import { WorkspaceStorage } from "./workspace-storage";

export function ProjectStorage({ projectID, writable }: { projectID: string; writable: boolean }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [pages, setPages] = useState<string[]>([]);
  const [selected, setSelected] = useState("");
  const cursor = pages.at(-1);
  const query = useQuery({
    queryKey: ["workspaces", actor.tenant_id, projectID, cursor],
    queryFn: ({ signal }) => api.read<Page<Workspace>>(queryPath("/workspaces", { project_id: projectID, cursor, limit: 25 }), signal),
    refetchInterval: 15_000, gcTime: 0, retry: false,
  });
  return <Section title={t("存储与检查点", "Storage and checkpoints")} action={<Freshness at={query.dataUpdatedAt} stale={query.isError} />}>
    <DataState query={query}>{(page) => <>
      {page.items.length ? <label className="grid min-w-0 gap-2 text-sm">{t("关联副本", "Linked copy")}
        <Choice className="w-full min-w-0" value={selected} onValueChange={(choice) => setSelected(choice)}>
          <ChoiceItem value="">{t("选择副本查看存储状态", "Choose a copy to inspect storage")}</ChoiceItem>
          {page.items.map((item) => <ChoiceItem key={item.workspace_id} value={item.workspace_id}>
            {item.name} · {item.workspace_id} · {item.writer_lease_owner ? t("已占用", "In use") : t("空闲", "Free")}
          </ChoiceItem>)}
        </Choice>
      </label> : <Empty>{t("此项目没有关联副本。", "No copies linked to this project.")}</Empty>}
      <Pager page={pages.length + 1} next={page.next_cursor}
        onBack={() => { setSelected(""); setPages(pages.slice(0, -1)); }}
        onNext={(next) => { setSelected(""); setPages([...pages, next]); }} />
      {selected && page.items.some((item) => item.workspace_id === selected) &&
        <AttachedStorage key={selected} id={selected} writable={writable} />}
    </>}</DataState>
  </Section>;
}

export function AttachedStorage({ id, writable }: { id: string; writable?: boolean }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const cache = useQueryClient();
  const [selected, setSelected] = useState("");
  const [restored, setRestored] = useState("");
  const path = resource("workspaces", id);
  const query = useQuery({
    queryKey: ["workspace", actor.tenant_id, id],
    queryFn: ({ signal }) => api.read<Workspace>(path, signal), refetchInterval: 15_000, gcTime: 0, retry: false,
  });
  const access = useProjectAccess(writable === undefined ? query.data?.project_id : undefined);
  return <DataState query={query}>{(item) => {
    const checkpoint = selected || item.last_checkpoint_id;
    const canRestore = writable ?? (access.isSuccess && access.data.can_write && access.data.state === "active");
    return <div className="grid min-w-0 gap-4">
      <Section title={t("副本占用", "Copy usage")} action={<>
        <Freshness at={query.dataUpdatedAt} stale={query.isError} />
        {checkpoint && canRestore && !query.isError && <ActionDialog key={checkpoint} variant="outline"
          trigger={t("从检查点恢复", "Restore from checkpoint")} title={t("恢复为新副本", "Restore a new copy")}
          description={t(`从 ${checkpoint} 创建独立副本，原副本不变。`, `Create a separate copy from ${checkpoint}. The original is unchanged.`)}
          name={{ label: t("新副本名称", "New copy name") }} version={item.version}
          refreshVersion={async () => (await api.read<Workspace>(path)).version}
          onSubmit={async (name, version) => {
            const copy = await api.write<Workspace>("POST", path + "/restore", { checkpoint_id: checkpoint, name }, version);
            setRestored(copy.name + " · " + copy.workspace_id);
            void cache.invalidateQueries({ queryKey: ["workspaces", actor.tenant_id] });
          }} />}
      </>}>
        <Facts items={[
          [t("副本", "Copy"), item.name + " · " + id],
          [t("写租约持有人", "Writer lease owner"), item.writer_lease_owner ?? "—"],
          [t("租约到期", "Lease expires"), item.writer_lease_expires_at ? date(item.writer_lease_expires_at) : "—"],
          [t("保存状态", "Save state"), <State value={item.save_state} />],
          [t("已保存代次 / 当前代次", "Saved / current generation"), (item.checkpoint_generation ?? "—") + " / " + item.current_generation],
          [t("检查点", "Checkpoint"), checkpoint ?? "—"],
        ]} />
        <CheckpointHistory workspaceID={id} latestID={item.last_checkpoint_id ?? ""} selectedID={selected}
          select={(record) => setSelected(record?.checkpoint_id ?? "")} />
        {restored && <p className="break-all text-sm" role="status">{t("已恢复", "Restored")} · {restored}</p>}
      </Section>
      <WorkspaceStorage workspace={item} checkpoint={checkpoint} />
    </div>;
  }}</DataState>;
}
