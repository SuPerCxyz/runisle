import { Choice, ChoiceItem } from "@/components/choice";
import { useId, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ActionDialog } from "@/components/action-dialog";
import { DataTable, Pager } from "@/components/data-table";
import { DataState, Empty, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { queryPath, resource, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type Scheduling = "active" | "draining" | "maintenance";

type NativeHost = {
  host_id: string;
  template_revision_id: string;
  build_ref: string;
  version: number;
  health: "online" | "unknown";
  health_reason?: string;
  scheduling: Scheduling;
  checked_at: string;
  last_heartbeat_at: string | null;
  registered_at: string;
  reserved_guests: number;
  reserved_memory_mib: number;
  capacity: {
    agent_version: string;
    architecture: string;
    kernel: string;
    firecracker_version: string;
    jailer_version?: string;
    kvm_verified: boolean;
    cpu_count: number;
    memory_mib: number;
    available_memory_mib: number;
    disk_available_bytes: number;
    guest_disk_bytes: number;
    guest_slots: number;
    active_guests: number;
    max_guest_vcpu: number;
    max_guest_memory_mib: number;
    max_guest_disk_mib: number;
    resident_pause: boolean;
    graceful_stop: boolean;
    full_snapshot: boolean;
    private_test_ports: boolean;
  };
};

function useHostLabels() {
  const { t } = usePreferences();
  return {
    active: t("接收分配", "Accepting placements"),
    draining: t("排空中", "Draining"),
    maintenance: t("维护中", "Maintenance"),
    online: t("在线", "Online"),
    unknown: t("未知", "Unknown"),
    unauthorized: t("仅管理员可查看 Native Host。", "Only administrators may view Native Hosts."),
  };
}

function HostState({ value }: { value: NativeHost["health"] | Scheduling }) {
  const labels = useHostLabels();
  const tone = value === "online" || value === "active" ? "ok" : "warn";
  return <span className="label-chip" data-tone={tone}>{labels[value]}</span>;
}

function Slots({ host }: { host: NativeHost }) {
  const { t } = usePreferences();
  const used = Math.max(host.reserved_guests, host.capacity.active_guests);
  const total = host.capacity.guest_slots;
  if (host.health !== "online" || !total) return <State value="unknown" />;
  return <div className="flex min-w-28 items-center gap-3 whitespace-nowrap">
    <meter className="h-2 w-16" min={0} max={total} value={used} aria-label={t("已占用的 Guest 槽位", "Allocated Guest slots")} />
    <span className="tabular-nums">{used} / {total}</span>
  </div>;
}

export function NativeHosts() {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const labels = useHostLabels();
  const [cursors, setCursors] = useState<string[]>([]);
  const query = useQuery({
    queryKey: ["hosts", actor.tenant_id, cursors.at(-1)],
    enabled: actor.role === "admin",
    queryFn: ({ signal }) => api.read<Page<NativeHost>>(queryPath("/hosts", { limit: 25, cursor: cursors.at(-1) }), signal),
    refetchInterval: 5_000,
  });
  const columns: ColumnDef<NativeHost>[] = [
    { accessorKey: "host_id", header: t("Host ID", "Host ID"), cell: ({ row }) =>
      <Link className="console-link break-all font-mono text-xs" to={resource("hosts", row.original.host_id)}>{row.original.host_id}</Link> },
    { accessorKey: "health", header: t("健康", "Health"), cell: ({ row }) => <HostState value={row.original.health} /> },
    { accessorKey: "scheduling", header: t("调度", "Scheduling"), cell: ({ row }) => <HostState value={row.original.scheduling} /> },
    { id: "capacity", header: t("Guest 槽位", "Guest slots"), cell: ({ row }) => <Slots host={row.original} /> },
    { accessorKey: "last_heartbeat_at", header: t("最近心跳", "Last heartbeat"), cell: ({ row }) =>
      row.original.last_heartbeat_at ? date(row.original.last_heartbeat_at) : <State value="unknown" /> },
  ];
  return <div className="page">
    <PageHeading title={t("Native Host", "Native Hosts")}
      action={actor.role === "admin" && <Freshness at={query.dataUpdatedAt} stale={query.isError} />} />
    {actor.role !== "admin" ? <Empty>{labels.unauthorized}</Empty> :
      <section className="min-w-0" aria-label={t("节点列表", "Host list")}>
        <DataState query={query}>{({ items, next_cursor }) => <>
          {items.length ? <DataTable columns={columns} data={items} label={t("节点列表", "Host list")} /> :
            <Empty>{t("此租户尚未登记 Native Host。", "No Native Hosts are registered for this tenant.")}</Empty>}
          <Pager page={cursors.length + 1} next={next_cursor}
            onBack={() => setCursors((current) => current.slice(0, -1))}
            onNext={(next) => setCursors((current) => [...current, next])} />
        </>}</DataState>
      </section>}
  </div>;
}

type HostLimits = {
  max_guests: string;
  max_vcpu: string;
  max_memory_mb: string;
  max_disk_mb: string;
};

function diskLimitLabel(mib: number) {
  if (mib % 1024 === 0) return `${(mib / 1024).toLocaleString()} GiB (${mib.toLocaleString()} MiB)`;
  return `${mib.toLocaleString()} MiB (${(mib / 1024).toFixed(1)} GiB)`;
}

export function NativeHostDetail() {
  const { id = "" } = useParams();
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const labels = useHostLabels();
  const cache = useQueryClient();
  const key = ["host", actor.tenant_id, id];
  const path = resource("hosts", id);
  const selectID = useId();
  const limitsID = useId();
  const [selected, setSelected] = useState<Scheduling>();
  const [limits, setLimits] = useState<HostLimits>();
  const query = useQuery({
    queryKey: key,
    enabled: actor.role === "admin" && !!id,
    queryFn: ({ signal }) => api.read<NativeHost>(path, signal),
    refetchInterval: 5_000,
  });
  function publish(host: NativeHost) {
    cache.setQueryData(key, host);
    void cache.invalidateQueries({ queryKey: ["hosts", actor.tenant_id] });
  }
  async function refreshVersion() {
    const fresh = await api.read<NativeHost>(path);
    publish(fresh);
    return fresh.version;
  }
  function prepareLimits() {
    const cap = query.data?.capacity;
    setLimits(cap ? {
      max_guests: String(cap.guest_slots),
      max_vcpu: String(cap.max_guest_vcpu),
      max_memory_mb: String(cap.max_guest_memory_mib),
      max_disk_mb: String(cap.max_guest_disk_mib),
    } : undefined);
  }
  const validLimits = !!limits &&
    Object.values(limits).every((value) => /^[1-9]\d*$/.test(value)) &&
    Number(limits.max_guests) <= 256 && Number(limits.max_vcpu) <= 8 &&
    Number(limits.max_memory_mb) >= 128 && Number(limits.max_memory_mb) <= 16384 &&
    Number(limits.max_disk_mb) >= 512 && Number(limits.max_disk_mb) <= 1048576;
  const modes: Scheduling[] = ["active", "draining", "maintenance"];
  const reasons: Record<string, string> = {
    HEARTBEAT_STALE: t("心跳已过期", "Heartbeat expired"),
    HOST_PROBE_UNAVAILABLE: t("未取得 Host Agent 探测结果", "Host Agent probe unavailable"),
    HOST_CAPABILITY_UNVERIFIED: t("未核验 KVM、架构或容量", "KVM, architecture, or capacity unverified"),
    RUNTIME_OWNER_MISMATCH: t("节点身份或配置与登记不符", "Host identity or configuration differs from registration"),
  };
  return <div className="page">
    <Link className="console-link self-start" to="/hosts">{t("返回节点列表", "Back to Hosts")}</Link>
    <PageHeading title={id} action={actor.role === "admin" && query.data && <>
            <ActionDialog trigger={t("探测节点", "Probe host")} title={t("探测 Native Host", "Probe Native Host")}
              description={t("通过登记的 Host Agent 读取 KVM、版本与容量。", "Read KVM, version, and capacity from the registered Host Agent.")}
              variant="outline" onSubmit={async () => publish(await api.write<NativeHost>("POST", path + "/probe", {}))} />
            <ActionDialog trigger={t("编辑调度", "Edit scheduling")} title={t("保存调度", "Save scheduling")}
              description={t("排空和维护停止新分配。已有沙箱继续由原节点管理。", "Draining and maintenance stop new placements. Existing sandboxes stay with their owning host.")}
              version={query.data.version} variant="outline" submitDisabled={!selected || selected === query.data.scheduling}
              refreshVersion={refreshVersion}
              fields={<div className="grid gap-2">
                <Label htmlFor={selectID}>{t("调度模式", "Scheduling mode")}</Label>
                <Choice id={selectID} value={selected ?? query.data.scheduling} onValueChange={(choice) => setSelected(choice as Scheduling)}>
                  {modes.map((mode) => <ChoiceItem key={mode} value={mode}>{labels[mode]}</ChoiceItem>)}
                </Choice>
              </div>}
              onSubmit={async (_, version) => {
                publish(await api.write<NativeHost>("PATCH", path + "/scheduling", { scheduling: selected }, version));
                setSelected(undefined);
              }} />
            <ActionDialog trigger={t("编辑资源上限", "Edit resource limits")} title={t("保存资源上限", "Save resource limits")}
              description={t("修改当前 Host 的资源上限并持久化，重启后保持。最大沙箱数不能低于正在使用或预留的槽位。",
                "Persist this Host's resource limits across restarts. The maximum sandbox count cannot be lowered below active or reserved slots.")}
              version={query.data.version} variant="outline" submitDisabled={!validLimits}
              refreshVersion={refreshVersion} onPrepare={prepareLimits}
              fields={limits && <div className="grid gap-3 sm:grid-cols-2">
                <div className="grid min-w-0 gap-2">
                  <Label htmlFor={limitsID + "-guests"}>{t("最大沙箱数", "Max sandboxes")}</Label>
                  <Input id={limitsID + "-guests"} type="number" min={1} max={256} step={1} value={limits.max_guests}
                    aria-invalid={!/^[1-9]\d*$/.test(limits.max_guests) || Number(limits.max_guests) > 256}
                    onChange={(event) => setLimits((current) => current && { ...current, max_guests: event.target.value })} />
                </div>
                <div className="grid min-w-0 gap-2">
                  <Label htmlFor={limitsID + "-vcpu"}>{t("单沙箱最大 vCPU", "Max vCPU per sandbox")}</Label>
                  <Input id={limitsID + "-vcpu"} type="number" min={1} max={8} step={1} value={limits.max_vcpu}
                    aria-invalid={!/^[1-9]\d*$/.test(limits.max_vcpu) || Number(limits.max_vcpu) > 8}
                    onChange={(event) => setLimits((current) => current && { ...current, max_vcpu: event.target.value })} />
                </div>
                <div className="grid min-w-0 gap-2">
                  <Label htmlFor={limitsID + "-memory"}>{t("单沙箱最大内存（MiB）", "Max memory per sandbox (MiB)")}</Label>
                  <Input id={limitsID + "-memory"} type="number" min={128} max={16384} step={1} value={limits.max_memory_mb}
                    aria-invalid={!/^[1-9]\d*$/.test(limits.max_memory_mb) || Number(limits.max_memory_mb) < 128 || Number(limits.max_memory_mb) > 16384}
                    onChange={(event) => setLimits((current) => current && { ...current, max_memory_mb: event.target.value })} />
                </div>
                <div className="grid min-w-0 gap-2">
                  <Label htmlFor={limitsID + "-disk"}>{t("单沙箱最大磁盘（MiB）", "Max disk per sandbox (MiB)")}</Label>
                  <Input id={limitsID + "-disk"} type="number" min={512} max={1048576} step={1} value={limits.max_disk_mb}
                    aria-invalid={!/^[1-9]\d*$/.test(limits.max_disk_mb) || Number(limits.max_disk_mb) < 512 || Number(limits.max_disk_mb) > 1048576}
                    onChange={(event) => setLimits((current) => current && { ...current, max_disk_mb: event.target.value })} />
                </div>
                {!validLimits && <p role="alert" className="text-sm text-destructive sm:col-span-2">{t(
                  "请输入正整数；单沙箱内存至少 128 MiB，磁盘至少 512 MiB（最大 1 TiB）。",
                  "Enter whole numbers; memory must be at least 128 MiB and disk at least 512 MiB (max 1 TiB).",
                )}</p>}
              </div>}
              onSubmit={async (_, version) => {
                if (!limits) return;
                publish(await api.write<NativeHost>("PATCH", path + "/limits", {
                  max_guests: Number(limits.max_guests),
                  max_vcpu: Number(limits.max_vcpu),
                  max_memory_mb: Number(limits.max_memory_mb),
                  max_disk_mb: Number(limits.max_disk_mb),
                }, version));
                setLimits(undefined);
              }} />
    </>} />
    {actor.role !== "admin" ? <Empty>{labels.unauthorized}</Empty> : <DataState query={query}>{(host) => {
      const cap = host.capacity;
      const observation = (value: string | null) => value ? date(value) : <State value="unknown" />;
      const capability = (value: boolean) => <State value={host.health === "unknown" ? "unknown" : value ? "supported" : "unsupported"} />;
      return <>
        <Section title={t("状态与调度", "Health and scheduling")}
          action={<Freshness at={Date.parse(host.checked_at)} stale={host.health === "unknown" || query.isError} />}>
          <Facts items={[
            [t("健康", "Health"), <HostState value={host.health} />],
            [t("调度", "Scheduling"), <HostState value={host.scheduling} />],
            [t("最近心跳", "Last heartbeat"), observation(host.last_heartbeat_at)],
            [t("登记时间", "Registered"), observation(host.registered_at)],
            [t("调度版本", "Scheduling version"), host.version],
            [t("诊断", "Diagnostic"), host.health_reason ? reasons[host.health_reason] ?? host.health_reason : "—"],
          ]} />
        </Section>
        <Section title={t("容量与运行能力", "Capacity and runtime capabilities")}>
          <Facts items={[
            [t("Guest 槽位", "Guest slots"), <Slots host={host} />],
            [t("实测 Guest", "Observed guests"), host.last_heartbeat_at ? cap.active_guests : "—"],
            [t("平台预留", "Platform reservations"), `${host.reserved_guests} / ${host.reserved_memory_mib.toLocaleString()} MiB`],
            [t("物理 CPU 与内存", "Host CPU and memory"), cap.cpu_count ? `${cap.cpu_count} CPU / ${cap.memory_mib.toLocaleString()} MiB` : "—"],
            [t("单 Guest 上限", "Per-Guest limits"), cap.max_guest_vcpu ? `${cap.max_guest_vcpu} vCPU / ${cap.max_guest_memory_mib.toLocaleString()} MiB` : "—"],
            [t("单 Guest 最大磁盘", "Max disk per Guest"), cap.max_guest_disk_mib ? diskLimitLabel(cap.max_guest_disk_mib) : "—"],
            [t("可用内存", "Memory available"), host.health === "online" ? `${cap.available_memory_mib.toLocaleString()} MiB` : "—"],
            [t("单 Guest 磁盘", "Disk per Guest"), host.last_heartbeat_at ? `${(cap.guest_disk_bytes / 2 ** 20).toFixed(1)} MiB` : "—"],
            [t("可用磁盘", "Disk available"), host.last_heartbeat_at ? `${(cap.disk_available_bytes / 2 ** 30).toFixed(1)} GiB` : "—"],
            ["KVM", capability(cap.kvm_verified)],
            [t("保留内存暂停", "Resident pause"), capability(cap.resident_pause)],
            [t("正常关闭", "Graceful stop"), capability(cap.graceful_stop)],
            [t("完整快照", "Full snapshot"), capability(cap.full_snapshot)],
          ]} />
        </Section>
        <Section title={t("节点版本", "Host versions")}>
          <Facts items={[
            ["Host Agent", cap.agent_version || "—"],
            ["Firecracker", cap.firecracker_version || "—"],
            ["Jailer", cap.jailer_version || "—"],
            [t("内核与架构", "Kernel and architecture"), [cap.kernel, cap.architecture].filter(Boolean).join(" / ") || "—"],
            [t("模板修订", "Template revision"), <code className="break-all">{host.template_revision_id}</code>],
            [t("构建摘要", "Build digest"), <code className="break-all">{host.build_ref}</code>],
          ]} />
        </Section>
      </>;
    }}</DataState>}
  </div>;
}
