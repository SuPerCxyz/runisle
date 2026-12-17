import { DatePicker } from "@/components/date-picker";
import { Choice, ChoiceItem } from "@/components/choice";
import { useEffect, useId, useState } from "react";
import { Link } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ActionDialog } from "@/components/action-dialog";
import { DataTable, Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { Button } from "@/components/ui/button";
import { queryPath, resource, watchOperation, type Operation, type Page, type Readiness, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type Volume = {
  volume_id: string; name: string; project_id: string | null; storage_profile_id: string;
  state: string; size_mb: number; verified_size_mb: number; backup: boolean;
  source_id: string | null; sha256: string | null; generation: number; fencing_epoch: number;
  attached_sandbox_id: string | null; observed_mount_state: string | null;
  operation_id: string | null; retain_until: string; version: number;
};

function SizeField({ size, set, min = 64 }: { size: string; set: (v: string) => void; min?: number }) {
  const { t } = usePreferences();
  return <Label className="grid gap-2">{t("磁盘容量（MiB）", "Disk capacity (MiB)")}
    <Input type="number" min={min} max={8192} value={size} onChange={(e) => set(e.target.value)} required />
  </Label>;
}

function validSize(value: string, min = 64) {
  return /^\d+$/.test(value) && Number(value) >= min && Number(value) <= 8192;
}

function Create({ profiles, done }: { profiles: string[]; done: (op: Operation) => void }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const [size, setSize] = useState("256");
  const [host, setHost] = useState(profiles[0]);
  const title = t("创建持久卷", "Create volume");
  return <ActionDialog title={title} trigger={title} name={{ label: t("卷名称", "Volume name") }}
    description={t("在指定节点预留 64 至 8192 MiB，格式化为独占工作盘。", "Reserve 64 to 8192 MiB on the selected host for an exclusive work disk.")}
    submitDisabled={!validSize(size) || !profiles.includes(host)}
    fields={<><Label className="grid gap-2">{t("存储节点", "Storage host")}
      <Choice value={host} onValueChange={(choice) => setHost(choice)} className="w-full rounded-md border bg-background px-3 py-2">
        {profiles.map((id) => <ChoiceItem key={id}>{id}</ChoiceItem>)}
      </Choice></Label><SizeField size={size} set={setSize} /></>}
    onSubmit={async (name) => done(await api.write("POST", "/volumes", { name, size_mb: Number(size), storage_profile_id: host }))} />;
}

function Attach({ disk, done }: { disk: Volume; done: (op: Operation) => void }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [id, setID] = useState("");
  const valid = /^[A-Za-z0-9][A-Za-z0-9._:-]{0,127}$/.test(id);
  const path = resource("sandboxes", id);
  const target = useQuery({
    queryKey: ["volume-target", actor.tenant_id, actor.user_id, id], enabled: valid, retry: false, gcTime: 0,
    queryFn: async ({ signal }) => {
      const [box, ready] = await Promise.all([api.read<Sandbox>(path, signal), api.read<Readiness>(path + "/readiness", signal)]);
      return !ready.volume_id && ready.persistent_volumes && ready.supported_power_actions?.includes("start")
        && box.state === "STOPPED" && !box.workspace_ids.length && box.runtime_instance_id === disk.storage_profile_id
        && (!disk.project_id || box.project_id === disk.project_id);
    },
  });
  const title = t("挂载并启动沙箱", "Mount and start sandbox");
  return <ActionDialog title={title} trigger={title} variant="outline" version={disk.version}
    description={t("仅限同一节点已受控停机的独立沙箱。挂载到 /workspace 后启动计算，可能产生费用。原临时盘保留，不复制到此卷。首次挂载后卷归属该项目。",
      "Use a standalone, cleanly stopped sandbox on the same host. Mounting at /workspace starts compute and may incur charges. The previous scratch disk is retained separately. The first mount binds this volume to the project.")}
    fields={<><Label className="grid gap-2">{t("已停机沙箱 ID", "Stopped sandbox ID")}
      <Input value={id} onChange={(e) => setID(e.target.value.trim())} /></Label>
      {target.isError ? <ErrorPanel error={target.error} retry={() => void target.refetch()} /> :
        id && (!valid || target.data === false) && <p>{t("请核对项目、节点、停机状态和原工作盘。", "Check the project, host, stopped state and existing disk.")}</p>}</>}
    submitDisabled={!valid || target.isError || target.isFetching || !target.data}
    onSubmit={async (_, version) => done(await api.write("POST", resource("volumes", disk.volume_id) + "/attachments",
      { sandbox_id: id, mount_path: "." }, version))} />;
}

function Details({ disk, writable, done, refresh }: {
  disk: Volume; writable: boolean; done: (op: Operation) => void; refresh: () => Promise<void>;
}) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [size, setSize] = useState(String(Math.min(8192, disk.size_mb + 64)));
  const retainId = useId();
  const [until, setUntil] = useState("");
  const [grant, setGrant] = useState(0);
  const path = resource("volumes", disk.volume_id);
  const owner = disk.attached_sandbox_id;
  const offline = !owner && disk.state === "available" && !disk.operation_id;
  const canDelete = actor.role === "admin" && Date.parse(disk.retain_until) <= Date.now();
  const copy = disk.backup ? "restore" : "backup";
  const copyLabel = disk.backup ? t("恢复到新卷", "Restore to new volume") : t("创建备份", "Create backup");
  const approved = grant === disk.version;
  const when = Date.parse(until);
  return <Section title={disk.name} description={disk.volume_id} action={writable && <>
      {owner && ["offline", "uncertain"].includes(disk.observed_mount_state ?? "") &&
        <ActionDialog trigger={t("卸载", "Detach")} title={t("卸载持久卷", "Detach volume")} version={disk.version}
          description={t("仅在确认旧写入者退出后释放独占权。保留磁盘，沙箱不会启动。", "Releases ownership only after the previous writer has exited. Keeps the disk and leaves compute off.")}
          onSubmit={async (_, version) => done(await api.write("DELETE", path + resource("attachments", owner), undefined, version))} />}
      {offline && <>
        {!disk.backup && <Attach disk={disk} done={done} />}
        {!disk.backup && disk.size_mb < 8192 && <ActionDialog trigger={t("扩容", "Grow")} title={t("扩容持久卷", "Grow volume")} variant="outline"
          version={disk.version} description={t("分配额外磁盘空间，不可缩小。下次挂载时由来宾扩展并核实文件系统。", "Capacity cannot be shrunk. The Guest grows and verifies the filesystem at its next mount.")}
          fields={<SizeField size={size} set={setSize} min={disk.size_mb + 1} />} submitDisabled={!validSize(size, disk.size_mb + 1)}
          onSubmit={async (_, version) => done(await api.write("PATCH", path, { size_mb: Number(size) }, version))} />}
        <ActionDialog trigger={copyLabel} title={copyLabel} name={{ label: t("副本名称", "Copy name") }} version={disk.version} variant="outline"
          description={t("整盘复制到同一节点并核对摘要，需额外的完整磁盘空间。", "Copy the entire disk on this host and verify its digest. Requires an additional full disk allocation.")}
          onSubmit={async (name, version) => done(await api.write("POST", path + "/" + copy, { name }, version))} />
        <ActionDialog trigger={t("校验", "Verify")} title={t("校验整盘", "Verify disk")} version={disk.version} variant="outline"
          description={t("读取全部字节计算 SHA-256。备份另与封存摘要比对。", "Hash every byte. Backups are also compared with their sealed digest.")}
          onSubmit={async (_, version) => done(await api.write("POST", path + "/verify", undefined, version))} />
        {actor.role === "admin" && <ActionDialog trigger={t("延长保留", "Extend retention")} title={t("延长保留期", "Extend retention")} version={disk.version} variant="outline"
          description={t("输入本地时间。保留期限只能延长，最长十年。", "Enter local time. Retention can only be extended, up to ten years.")}
          fields={<div className="grid gap-2"><Label htmlFor={retainId}>{t("保留至", "Retain until")}</Label><DatePicker id={retainId} value={until} onValueChange={setUntil} /></div>}
          submitDisabled={!(when > Math.max(Date.now(), Date.parse(disk.retain_until)))}
          onSubmit={async (_, version) => { await api.write("PATCH", path + "/retention", { retain_until: new Date(when).toISOString() }, version); await refresh(); }} />}
        {canDelete && <ActionDialog trigger={approved ? t("删除", "Delete") : t("批准删除", "Approve deletion")}
          title={approved ? t("永久删除磁盘", "Permanently delete disk") : t("批准删除磁盘", "Approve disk deletion")}
          version={disk.version} variant="destructive"
          description={approved ? t("永久移除此离线盘及其全部字节。存在引用时会拒绝删除。", "Permanently remove this disk and all its bytes. Existing references prevent deletion.") :
            t("仅向当前管理员凭据授予两分钟、绑定版本的一次删除权限。", "Authorize a single version-bound deletion by this admin key for two minutes.")}
          onSubmit={async (_, version) => {
            if (approved) done(await api.write("DELETE", path, undefined, version));
            else { const result = await api.write<Volume>("POST", path + "/deletion-grant", undefined, version); setGrant(result.version); await refresh(); }
          }} />}
      </>}
  </>}>
    <Facts items={[
      [t("存储节点", "Host"), disk.storage_profile_id],
      [t("归属项目", "Project"), disk.project_id ?? t("尚未挂载", "Unbound")],
      [t("物理盘 / 已验证文件系统", "Disk / verified filesystem"), disk.size_mb + " MiB / " + (disk.verified_size_mb ? disk.verified_size_mb + " MiB" : "—")],
      [t("挂载观察", "Mount observation"), disk.observed_mount_state ? <State value={disk.observed_mount_state} /> : "—"],
      [t("所属沙箱", "Sandbox"), owner ? <Link className="console-link" to={resource("sandboxes", owner)}>{owner}</Link> : "—"],
      [t("代次 / 写入租约纪元", "Generation / writer epoch"), disk.generation + " / " + disk.fencing_epoch],
      [t("复制来源", "Copy source"), disk.source_id ?? "—"],
      [t("离线 SHA-256", "Offline SHA-256"), disk.sha256 ?? "—"],
      [t("最早允许删除", "Earliest deletion"), new Date(disk.retain_until).toISOString()],
    ]} />
    {disk.operation_id && <Link className="console-link" to={resource("operations", disk.operation_id)}>{disk.operation_id}</Link>}
    {owner && <p className="mt-3 text-sm">{t("先在沙箱详情执行受控停机，再解除独占挂载。", "Stop the sandbox from its details before releasing this exclusive attachment.")}</p>}
  </Section>;
}

export default function Volumes() {
  const { actor, api } = useApi();
  const { t } = usePreferences();
  const client = useQueryClient();
  const [cursors, setCursors] = useState<string[]>([]);
  const [selected, setSelected] = useState("");
  const [pending, setPending] = useState("");
  const key = ["volumes", actor.tenant_id, actor.user_id];
  const list = useQuery({
    queryKey: [...key, cursors.at(-1)], gcTime: 0,
    queryFn: ({ signal }) => api.read<Page<Volume> & { storage_profiles: string[] }>(queryPath("/volumes", { cursor: cursors.at(-1), limit: 25 }), signal),
    refetchInterval: 5000,
  });
  const refresh = async () => { await client.invalidateQueries({ queryKey: key }); };
  const operation = useQuery({
    queryKey: ["volume-operation", actor.tenant_id, actor.user_id, pending], enabled: !!pending, gcTime: 0,
    queryFn: ({ signal }) => api.read<Operation>(resource("operations", pending), signal),
    refetchInterval: ({ state }) => watchOperation(state.data) ? 650 : false,
  });
  useEffect(() => {
    if (operation.data && !watchOperation(operation.data)) void refresh();
  }, [pending, operation.data?.state]);
  const done = (op: Operation) => {
    setPending(op.operation_id);
    if (op.resource_id?.match(/^(vol|bak)_/)) setSelected(op.resource_id);
    void refresh();
  };
  const columns: ColumnDef<Volume>[] = [
    { header: t("名称", "Name"), accessorKey: "name", cell: ({ row }) =>
      <Button variant="link" className="h-auto p-0 text-left" onClick={() => setSelected(row.original.volume_id)}>{row.original.name}</Button> },
    { header: t("类型", "Kind"), accessorKey: "backup", cell: ({ row }) => row.original.backup ? t("只读备份", "Sealed backup") : t("独占卷", "Exclusive volume") },
    { header: t("节点", "Host"), accessorKey: "storage_profile_id" },
    { header: "MiB", accessorKey: "size_mb" },
    { header: t("状态", "State"), accessorKey: "state", cell: ({ row }) => <State value={row.original.observed_mount_state ?? row.original.state} /> },
  ];
  if (list.isError) return <ErrorPanel error={list.error} retry={() => void list.refetch()} />;
  const profiles = list.data?.storage_profiles ?? [];
  const current = list.data?.items.find((item) => item.volume_id === selected);
  return <div className="page">
    <PageHeading title={t("持久卷", "Volumes")} description={t("单节点独占工作盘及只读备份。磁盘与备份同属一台主机，不能防止主机丢失。", "Single-host exclusive disks and sealed backups share a fault domain. They cannot protect against host loss.")}
      action={<>
        <Freshness at={list.dataUpdatedAt} stale={list.isError} />
        {profiles.length > 0 && <Create profiles={profiles} done={done} />}
      </>} />
    {operation.isError ? <ErrorPanel error={operation.error} retry={() => void operation.refetch()} /> : operation.data &&
      <div className="flex flex-wrap gap-3 text-sm" role="status"><Link className="console-link" to={resource("operations", pending)}>{pending}</Link>
        <State value={operation.data.state} />{operation.data.error_message}</div>}
    <section className="min-w-0" aria-label={t("磁盘清单", "Disk inventory")}>
      <DataState query={list}>{({ items, next_cursor }) => <>
        {items.length ? <DataTable columns={columns} data={items} label={t("本地卷", "Local volumes")} /> :
          <Empty>{profiles.length ? t("还没有持久卷。", "No volumes yet.") : t("当前凭据没有可用的持久卷配置。", "No writable storage profiles are available to these credentials.")}</Empty>}
        <Pager page={cursors.length + 1} next={next_cursor} onBack={() => setCursors((a) => a.slice(0, -1))} onNext={(next) => setCursors((a) => [...a, next])} />
      </>}</DataState>
    </section>
    {current && <Details key={current.volume_id} disk={current} writable={profiles.includes(current.storage_profile_id)} done={done} refresh={refresh} />}
  </div>;
}
