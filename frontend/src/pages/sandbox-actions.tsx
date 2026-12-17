import { RefreshCw } from "lucide-react";
import { createPortal } from "react-dom";
import { DatePicker } from "@/components/date-picker";
import { Choice, ChoiceItem } from "@/components/choice";
import { useEffect, useId, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Pager } from "@/components/data-table";
import { SnapshotReclaim, SnapshotStorage, type SandboxSnapshot } from "./snapshot-reclaim";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, ErrorPanel, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ApiError, queryPath, resource, watchOperation, type Operation, type Page, type RuntimeProvider, type Readiness, type Sandbox, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useOperation } from "./operations";
import { readPages } from "@/lib/environments";
import { displayVm } from "@/lib/vm-selection";
import type { VmImage } from "@/lib/vm-images";
import { sandboxTemplateOptions } from "@/lib/sandbox-templates";
import { useProjectAccess } from "@/components/project-access";
import type { Settings } from "./settings/model";
import { useCreateSettings } from "./settings/create";
import { useInactivity } from "./inactivity-fields";
import { RuntimeBudgetFields, runtimePolicyInput, type BudgetFields } from "./sandbox-budget";

export function CreateSandbox() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const prefix = useId();
  const navigate = useNavigate();
  const cache = useQueryClient();
  const projects = useQuery({
    queryKey: ["projects", actor.tenant_id, actor.user_id, "sandbox-options"],
    queryFn: ({ signal }) => readPages<Project>(api, "/projects", { state: "active" }, signal),
    enabled: actor.role !== "viewer", gcTime: 0, retry: false, refetchInterval: 15_000,
  });
  const providers = useQuery({
    queryKey: ["runtime-providers", actor.tenant_id, actor.user_id], gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<Page<RuntimeProvider>>("/runtime-providers", signal),
  });
  const vmImages = useQuery<VmImage[]>({
    queryKey: ["vm-images", actor.tenant_id, actor.user_id, "sandbox-templates"], gcTime: 0, retry: false,
    enabled: actor.role !== "viewer", refetchInterval: (query) => query.state.status === "error" ? false : 15_000,
    queryFn: async ({ signal }): Promise<VmImage[]> => (await readPages<VmImage>(api, "/vm-images", {}, signal)).map(displayVm),
  });
  const vmTemplateLabel = (image: VmImage) => {
    const name = image.name?.trim() || image.template_revision_id;
    return `${name} · v${image.revision_number}${t("（Firecracker）", " (Firecracker)")}`;
  };
  const templates = sandboxTemplateOptions(
    providers.data?.items ?? [],
    vmImages.isSuccess ? vmImages.data : [],
    vmTemplateLabel,
  );
  const [project, setProject] = useState("");
  const access = useProjectAccess(project);
  const writable = access.isSuccess && access.data.can_write && access.data.state === "active" && access.data.project_id === project;
  const [template, setTemplate] = useState("");
  const [vcpu, setVcpu] = useState("");
  const [memory, setMemory] = useState("");
  const [disk, setDisk] = useState("");
  function resetCompute() {
    setVcpu("");
    setMemory("");
    setDisk("");
  }
  const [plan, setPlan] = useState("");
  const [budget, setBudget] = useState<BudgetFields>({});
  const automatic = template === "@automatic" && !plan.trim();
  const selected = !plan.trim() ? templates.find((item) => item.template_revision_id === template) : undefined;
  const e2b = selected?.provider_kind === "e2b_runtime";
  const customCompute = selected?.provider_kind === "native_firecracker" &&
    !automatic && !providers.data?.items.some((item) => item.template_revision_id === template && item.provider_kind !== "native_firecracker");
  const inactivity = useInactivity();
  const settings = useCreateSettings(writable ? project : undefined);
  const native = customCompute || (!selected && templates.length > 0 && templates.every(p => p.provider_kind === "native_firecracker"));
  const validCPU = !vcpu || (/^[1-9]\d*$/.test(vcpu) && Number(vcpu) <= 256);
  const validMemory = !memory || (/^[1-9]\d*$/.test(memory) && Number(memory) >= 128 && Number(memory) <= 1048576);
  const validDisk = !disk || (/^[1-9]\d*$/.test(disk) && Number(disk) >= 512 && Number(disk) <= 1048576);
  const invalidCompute = customCompute && (!validCPU || !validMemory || !validDisk);
  const actions = native ? [] : (selected?.supported_idle_actions ?? []).filter((action) =>
    (action !== "delete" || actor.role === "admin") && (!e2b || action !== "pause"));
  const createBudget = { ...budget, idle: actions.length ? budget.idle : undefined,
    action: budget.action && actions.includes(budget.action) ? budget.action : undefined };
  if (actor.role === "viewer") return null;
  if (providers.isError || projects.isError) return <ErrorPanel error={providers.error ?? projects.error} />;
  if (providers.isSuccess && !vmImages.isPending && templates.length === 0) return <Link to="/runtime-providers" className="console-link">
    {t("暂无运行模板，查看提供方", "No templates available. View providers")}</Link>;
  return <ActionDialog
    trigger={t("新建沙箱", "Create sandbox")} title={t("新建沙箱", "Create sandbox")}
    description={t("选择项目后可自动匹配环境、手选模板，或输入固定环境计划。", "Select a project and match an environment, choose a template, or enter a pinned plan.")}
    name={{ label: t("沙箱名称", "Sandbox name") }} onPrepare={() => { inactivity.reset(); settings.reset(); setBudget({}); }} onDismiss={settings.reset}
    disabled={!templates.length || !projects.data?.length}
    submitDisabled={!project || !writable || invalidCompute || (native && (inactivity.invalid || settings.invalid)) || (!plan.trim() && !automatic && !selected) || !!createBudget.idle && !createBudget.action}
    fields={<>
      <Label htmlFor={prefix + "-project"}>{t("项目", "Project")}</Label>
      <Choice id={prefix + "-project"} value={project} onValueChange={(choice) => { settings.reset(); setProject(choice); setPlan(""); setTemplate(""); inactivity.reset(); setBudget({}); resetCompute(); }} required>
        <ChoiceItem value="">{t("选择项目", "Select a project")}</ChoiceItem>
        {projects.data?.map((item) => <ChoiceItem key={item.project_id} value={item.project_id}>{item.name}</ChoiceItem>)}
      </Choice>
      {project && access.isError && <ErrorPanel error={access.error} retry={() => void access.refetch()} />}
      {project && access.isSuccess && !writable && <p role="alert">{t("需要可写的活动项目。", "Choose an active project you can edit.")}</p>}
      <Label htmlFor={prefix + "-template"}>{t("模板修订", "Template revision")}</Label>
      <Choice id={prefix + "-template"} value={template} onValueChange={(choice) => { settings.reset(); setTemplate(choice); inactivity.reset(); resetCompute(); }} disabled={!!plan.trim()}>
        <ChoiceItem value="">{t("选择模板", "Select a template")}</ChoiceItem>
        <ChoiceItem value="@automatic">{t("自动匹配已验证环境", "Match a verified environment")}</ChoiceItem>
        {templates.map((item) => <ChoiceItem key={item.source + ":" + item.runtime_instance_id + ":" + item.template_revision_id} value={item.template_revision_id}>{item.label}</ChoiceItem>)}
      </Choice>
      {automatic && <p className="text-sm text-muted-foreground">{t(
        "按项目环境配置匹配。相同构建优先使用有容量的节点。多个不同构建都符合且没有选择依据时，请手选模板。",
        "Match project settings. Identical builds use a host with available capacity. Choose a template if several builds match and no preference is available.",
      )}</p>}
      <Label htmlFor={prefix + "-plan"}>{t("固定环境计划 ID（可选）", "Pinned environment plan ID (optional)")}</Label>
      <Input id={prefix + "-plan"} maxLength={128} value={plan} onChange={(event) => { setPlan(event.target.value); resetCompute(); }} />
      {customCompute && <fieldset className="grid min-w-0 gap-2 rounded-lg border p-3" disabled={!writable}>
        <legend className="px-1 text-sm font-medium">{t("沙箱规格", "Sandbox resources")}</legend>
        <div className="grid grid-cols-2 gap-3 sm:grid-cols-3">
          <div className="grid min-w-0 gap-2">
            <Label htmlFor={prefix + "-vcpu"}>vCPU</Label>
            <Input id={prefix + "-vcpu"} type="number" min={1} max={256} step={1} placeholder="1"
              value={vcpu} aria-invalid={!validCPU} onChange={(event) => setVcpu(event.target.value)} />
          </div>
          <div className="grid min-w-0 gap-2">
            <Label htmlFor={prefix + "-memory"}>{t("内存（MiB）", "Memory (MiB)")}</Label>
            <Input id={prefix + "-memory"} type="number" min={128} max={1048576} step={1} placeholder="192"
              value={memory} aria-invalid={!validMemory} onChange={(event) => setMemory(event.target.value)} />
          </div>
          <div className="grid min-w-0 gap-2">
            <Label htmlFor={prefix + "-disk"}>{t("磁盘（MiB）", "Disk (MiB)")}</Label>
            <Input id={prefix + "-disk"} type="number" min={512} max={1048576} step={1} placeholder="512"
              value={disk} aria-invalid={!validDisk} onChange={(event) => setDisk(event.target.value)} />
          </div>
        </div>
        {invalidCompute && <p role="alert" className="text-sm text-destructive">{t(
          "vCPU 需为 1 至 256 的整数，内存需为 128 至 1048576 MiB 的整数，磁盘需为 512 至 1048576 MiB 的整数。",
          "Enter whole numbers from 1 to 256 vCPUs, 128 to 1048576 MiB of memory and 512 to 1048576 MiB of disk.",
        )}</p>}
        <div className="flex flex-wrap gap-2">
          <Button type="button" variant="outline" size="sm" onClick={() => { setVcpu("1"); setMemory("1024"); setDisk(""); }}>
            {t("编译程序 · 1 核 / 1024 MiB", "Build code · 1 vCPU / 1024 MiB")}
          </Button>
          <Button type="button" variant="ghost" size="sm" onClick={resetCompute}>{t("恢复默认", "Reset")}</Button>
        </div>
        <p className="text-sm text-muted-foreground">{t(
          "留空默认 1 核、192 MiB。编译大型程序可增加内存，实际可用规格取决于节点容量和配额。",
          "Defaults to 1 vCPU and 192 MiB. Increase memory for larger builds, subject to host capacity and quotas.",
        )}</p>
        <p className="text-sm text-muted-foreground">{t(
          "工作盘默认 512 MiB，最大受节点上限限制（默认 100 GiB）。",
          "The /workspace work disk defaults to 512 MiB; the maximum is limited by the host limit (default 100 GiB).",
        )}</p>
      </fieldset>}
      {native && inactivity.fields}
      {native && writable && settings.fields}
      {!native && !selected && <p className="text-xs text-muted-foreground">{t(
        "如匹配 Firecracker，将采用 30 分钟闲置关机、72 小时闲置删除。可在详情修改。",
        "Firecracker defaults to shutdown after 30 minutes and deletion after 72 hours of inactivity. Edit these in sandbox details.")}</p>}
      <RuntimeBudgetFields runtimeOnly={native} fields={createBudget} actions={actions} e2b={e2b}
        change={(patch) => setBudget((current) => ({ ...current, ...patch }))} />
    </>}
    onSubmit={async (name) => {
      const currentAccess = (await access.refetch({ throwOnError: true })).data;
      if (!currentAccess?.can_write || currentAccess.state !== "active" || currentAccess.project_id !== project) {
        throw new ApiError(403, "FORBIDDEN", t("需要项目写入权限。", "Project write access is required."));
      }
      const operation = await api.write<Operation>("POST", "/sandboxes", {
        ...(native ? settings.input : {}),
        project_id: project, name, template_id: plan.trim() || automatic ? undefined : template,
        vcpu: customCompute && vcpu ? Number(vcpu) : undefined,
        memory_mb: customCompute && memory ? Number(memory) : undefined,
        disk_size_mb: customCompute && disk ? Number(disk) : undefined,
        environment_request: automatic ? { mode: "auto" } : undefined,
        plan_id: plan.trim() || undefined,
        lifecycle_policy: createBudget.runtime || createBudget.idle || (native && inactivity.policy)
          ? { ...runtimePolicyInput(createBudget, native), ...(native ? inactivity.policy : undefined) } : undefined,
      });
      if (operation.resource_id) {
        void cache.invalidateQueries({ queryKey: ["sandboxes", actor.tenant_id] });
        navigate(resource("sandboxes", operation.resource_id), { state: { sandboxOperation: operation.operation_id } });
      }
    }}
  />;
}

const statesThatAllowTerminate = new Set(["RUNNING", "PAUSED", "HIBERNATED", "UNKNOWN", "FAILED", "CLEANUP_FAILED"]);
const statesThatNeedReconciliation = new Set(["UNKNOWN", "CLEANUP_FAILED", "KILLING", "HIBERNATING", "RESUMING", "STARTING", "STOPPING"]);

export function SandboxActions({ item, initialOperation, power, forkSnapshotID, toolbar }: {
  toolbar: HTMLDivElement | null;
  forkSnapshotID?: string;
  item: Sandbox;
  initialOperation?: string;
  power?: Readiness["supported_power_actions"];
}) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const navigate = useNavigate();
  const [latest, setLatest] = useState("");
  const [sandboxSyncedAfter, setSandboxSyncedAfter] = useState("");
  const operationID = latest || initialOperation || "";
  const op = useOperation(operationID);
  const completedOperationID = op.data && !watchOperation(op.data) ? op.data.operation_id : "";
  const isPending = !!operationID && (op.isPending || watchOperation(op.data) ||
    completedOperationID !== "" && sandboxSyncedAfter !== completedOperationID);
  const tenantID = actor.tenant_id;
  const sandboxID = item.sandbox_id;
  useEffect(() => {
    if (!completedOperationID) return;
    let active = true;
    void Promise.all([
      cache.invalidateQueries({ queryKey: ["sandbox", tenantID, sandboxID] }),
      cache.invalidateQueries({ queryKey: ["sandbox-readiness", tenantID, sandboxID] }),
    ]).then(() => {
      if (active) setSandboxSyncedAfter(completedOperationID);
    });
    return () => { active = false; };
  }, [cache, completedOperationID, sandboxID, tenantID]);
  const path = resource("sandboxes", item.sandbox_id);
  const settings = useQuery<Settings>({
    queryKey: ["sandbox-settings", actor.tenant_id, actor.user_id, item.sandbox_id],
    enabled: false, gcTime: 0,
  });
  const [snapshotPages, setSnapshotPages] = useState<string[]>([]);
  const cursor = snapshotPages.at(-1);
  const snapshots = useQuery({
    queryKey: ["sandbox-snapshots", actor.tenant_id, item.sandbox_id, actor.user_id, cursor],
    queryFn: ({ signal }) => api.read<Page<SandboxSnapshot>>(queryPath(path + "/snapshots", { limit: 100, cursor }), signal),
    enabled: item.provider_kind === "native_firecracker" && item.is_owner !== false,
    refetchInterval: 5000,
  });
  const [expiration, setExpiration] = useState("");
  const [retention, setRetention] = useState("");
  const e2b = item.provider_kind === "e2b_runtime";
  const native = item.provider_kind === "native_firecracker";
  const admin = actor.role === "admin";
  const blocked = native && !!settings.data?.blocks_snapshots;
  const canPreserve = item.is_owner !== false && !blocked;
  const canOperate = actor.role !== "viewer";
  const state = item.state.toUpperCase();
  const workspace = item.workspace_ids.length > 0;
  const stopInfo = !workspace
    ? t("没有挂载工作副本。关机后内存和临时文件都不会恢复。", "No workspace is attached. Memory and temporary files will be lost.")
    : e2b
      ? t("先保存工作副本检查点，再终止 E2B 实例并核验回收。未纳入检查点的文件和内存不会恢复。", "Save a workspace checkpoint, terminate the E2B instance and verify removal. Files outside the checkpoint and memory will be lost.")
      : t("先保存工作副本检查点，再正常关闭 Guest。内存和检查点之外的文件不会恢复。", "Save a workspace checkpoint, then shut down the Guest. Memory and files outside the checkpoint will be lost.");
  const startInfo = item.runtime_budget?.inactivity_policy_enabled ? t(
    "冷启动成功后重新计算两项闲置时间。单次运行上限为 24 小时，更早的固定期限与累计预算仍生效。",
    "Successful cold start resets both inactivity timers. Each run lasts up to 24 hours, subject to earlier deadlines and the cumulative budget.") : t("按原构建冷启动并核验新的 Guest，保留累计时长和原期限。", "Cold-start the pinned build and verify a new Guest. Elapsed time and deadlines are preserved.");
  const version = async () => (await api.read<Sandbox>(path)).version;
  const refreshSandbox = () => cache.invalidateQueries({ queryKey: ["sandbox", actor.tenant_id, item.sandbox_id] });
  async function action(endpoint: string, expected?: number, body: object = {}, method: "POST" | "DELETE" = "POST") {
    const receipt = await api.write<Operation>(method, path + endpoint, method === "DELETE" ? undefined : body, expected);
    setLatest(receipt.operation_id);
    void refreshSandbox();
  }
  function lifecycle(endpoint: string, title: string, description: string, body?: object, method?: "POST" | "DELETE") {
    return <ActionDialog key={endpoint} trigger={title} title={title} description={description}
      variant="outline" version={item.version} refreshVersion={version} disabled={isPending}
      onSubmit={(_, expected) => action(endpoint, expected, body, method)} />;
  }
  return <>
    {operationID && <Section title={t("生命周期", "Lifecycle")}>
      <DataState query={op}>{(receipt) => <div className="page-tools mb-3">
        <Link className="console-link" to={resource("operations", receipt.operation_id)}>{t("最近操作", "Latest operation")}</Link>
        <State value={receipt.state} />
        {["GUEST_CONFIG_CONFLICT", "HOME_FILE_CONFLICT"].includes(receipt.error_code ?? "") ?
          <span role="alert" className="text-destructive">{t("已有文件与托管配置冲突。请核对后排除或移除该配置，再启动沙箱。",
            "A managed file conflicts with existing content. Review, exclude or remove the setting before starting again.")}</span>
          : receipt.error_message && <span className="break-all text-destructive">{receipt.error_message}</span>}
      </div>}</DataState>
    </Section>}
    {canOperate && toolbar && createPortal(<>
        {statesThatNeedReconciliation.has(state) && lifecycle("/reconcile", t("核验运行状态", "Reconcile runtime state"),
          t("重新向所属运行服务核验沙箱的实际状态和资源回收结果。", "Check the sandbox state and cleanup with its owning runtime."))}
        {["KILLED", "STOPPED"].includes(state) && power?.includes("start") && lifecycle("/start", t("启动沙箱", "Start sandbox"),
          startInfo + (workspace ? t("仅恢复已保存的工作副本检查点。", " Only the saved workspace checkpoint will be restored.") : ""))}
        {state === "RUNNING" && power?.includes("stop") && lifecycle("/stop", t("停止沙箱", "Stop sandbox"), stopInfo, { save_workspace: workspace })}
        {state === "RUNNING" && power?.includes("reboot") && lifecycle("/reboot", t("重启沙箱", "Reboot sandbox"), stopInfo + " " + startInfo, { save_workspace: workspace })}
        {state === "RUNNING" && native && canPreserve && lifecycle("/pause", t("暂停计算", "Pause compute"), t("暂停 vCPU 并保留 Guest 内存。", "Pause vCPUs and retain Guest memory."))}
        {state === "PAUSED" && native && item.is_owner !== false && lifecycle("/resume", t("恢复计算", "Resume compute"), t("恢复驻留 Guest 并复核就绪。", "Resume the resident Guest and check readiness."), { mode: "auto" })}
        {state === "RUNNING" && canPreserve && (native || e2b) && lifecycle("/hibernate", t("休眠", "Hibernate"),
          t("保存运行状态并停止计算。业务检查点由工作副本管理。", "Save runtime state and stop compute. Manage durable checkpoints in the workspace."))}
        {state === "HIBERNATED" && (native || e2b) && lifecycle("/unhibernate", t("从休眠恢复", "Resume from hibernation"),
          t("按当前硬期限恢复计算，并重新校验 Guest。", "Resume within the hard deadline and verify the Guest again."))}
        {admin && statesThatAllowTerminate.has(state) && lifecycle("/kill", t("终止沙箱", "Terminate sandbox"),
          t("结束计算并记录提供方回执。项目和业务检查点仍可访问。", "Stop compute and record the provider receipt. The project and business checkpoints remain accessible."))}
        {admin && (statesThatAllowTerminate.has(state) || state === "KILLED" || state === "STOPPED") && lifecycle("", t("删除沙箱", "Delete sandbox"),
          t("回收此沙箱。项目和业务检查点仍可访问。", "Reclaim this sandbox. The project and business checkpoints remain accessible."), {}, "DELETE")}
        {e2b && state === "RUNNING" && <ActionDialog
          trigger={t("调整期限", "Edit deadlines")} title={t("保存运行期限", "Save runtime deadlines")}
          description={t("可缩短硬期限并设定休眠保存秒数。", "Shorten the hard deadline and set the paused retention in seconds.")}
          variant="outline" version={item.version} refreshVersion={version} disabled={isPending}
          submitDisabled={!expiration && !retention}
          fields={<>
            <Label htmlFor="sandbox-expiration">{t("新硬期限（本地时间）", "New hard deadline (local time)")}</Label>
            <DatePicker id="sandbox-expiration" value={expiration} onValueChange={(choice) => setExpiration(choice)} />
            <Label htmlFor="sandbox-retention">{t("休眠保留秒数", "Paused retention seconds")}</Label>
            <Input id="sandbox-retention" type="number" min={1} value={retention} onChange={(event) => setRetention(event.target.value)} />
          </>}
          onSubmit={async (_, expected) => {
            await api.write<Sandbox>("PATCH", path + "/lifecycle-policy", {
              policy: {
                hard_expires_at: expiration ? new Date(expiration).toISOString() : undefined,
                paused_retention_seconds: retention ? Number(retention) : undefined,
              },
            }, expected);
            setExpiration("");
            setRetention("");
            await refreshSandbox();
          }}
        />}
    </>, toolbar)}
    {native && item.is_owner !== false && <Section title={t("虚拟机快照", "VM snapshots")} action={<div className="page-tools">
      <Button size="icon" type="button" variant="ghost" aria-label={t("刷新快照", "Refresh snapshots")}
        disabled={snapshots.isFetching} onClick={() => void snapshots.refetch()}>
        <RefreshCw className={snapshots.isFetching ? "motion-safe:animate-spin" : ""} />
      </Button>
      {canOperate && canPreserve && state === "RUNNING" && lifecycle("/snapshot", t("创建完整快照", "Create full snapshot"),
        t("保存 VM 状态、内存和工作盘。原实例保持可恢复。", "Capture the VM state, memory, and work disk."), { kind: "vm_full" })}
    </div>}>
      {blocked && <p className="mb-3 text-sm text-muted-foreground">{t(
        "如需暂停、休眠或创建快照，请先停机并清除受管 HOME 配置文件、环境变量及不兼容配置。默认出站、白名单或断网设置本身不阻止快照。",
        "To pause, hibernate or take a snapshot, stop the sandbox and clear managed HOME files, environment variables and incompatible settings. Default outbound, allowlist or offline settings alone do not block snapshots.")}</p>}
      {canOperate && canPreserve && forkSnapshotID && (state === "HIBERNATED" || state === "PAUSED") &&
        <div className="page-tools mb-3">
          <ActionDialog trigger={t("克隆工作盘", "Clone work disk")} variant="outline"
            title={t("冷启动新沙箱", "Cold-start new sandbox")}
            description={t("在当前项目中复制冻结的工作盘。子沙箱使用独立身份，保留原期限上限，不继承内存和运行中的进程。源快照仍可恢复。",
              "Copy the frozen work disk into this project. A new sandbox starts with its own identity and the original deadline cap. Memory and processes are excluded. The source snapshot stays restorable.")}
            name={{ label: t("新沙箱名称", "New sandbox name") }}
            version={item.version} refreshVersion={version} disabled={isPending} key={forkSnapshotID}
            onSubmit={async (name, expected) => {
              const receipt = await api.write<Operation>("POST", path + "/fork", { name, snapshot_id: forkSnapshotID }, expected);
              void cache.invalidateQueries({ queryKey: ["sandboxes", tenantID] });
              if (receipt.resource_id) navigate(resource("sandboxes", receipt.resource_id), { state: { sandboxOperation: receipt.operation_id } });
              else navigate(resource("operations", receipt.operation_id));
            }} />
          <span className="break-all text-xs text-muted-foreground">{t("来源快照", "Source snapshot")} · {forkSnapshotID}</span>
        </div>}
      <DataState query={snapshots}>{({ items, next_cursor }) => <>
        {items.length ? <>
          <p className="text-sm text-muted-foreground">{t("大小为原逻辑大小，实际磁盘占用未知。", "Original logical sizes shown. Disk usage is unknown.")}</p>
          <ul tabIndex={0} className="record-list divide-y">{items.map((snapshot) =>
            <li key={snapshot.snapshot_id} className="justify-between">
              <code className="break-all text-xs">{snapshot.snapshot_id}</code><State value={snapshot.state} />
              <span>{snapshot.size_bytes.toLocaleString()} {t("字节", "bytes")}</span>
              <SnapshotStorage item={snapshot} />
              <SnapshotReclaim item={snapshot} source={item} stale={snapshots.isError} />
              {admin && (state === "HIBERNATED" || state === "PAUSED") && snapshot.state === "ready"
                && lifecycle("/restore", t("恢复此快照", "Restore this snapshot"),
                  t("从指定快照恢复此实例，并重新校验 Guest。", "Resume this sandbox from the selected snapshot and verify the Guest."), { snapshot_id: snapshot.snapshot_id })}
            </li>)}</ul>
        </> : <Empty>{t("暂无虚拟机快照。", "No VM snapshots yet.")}</Empty>}
        <Pager page={snapshotPages.length + 1} next={next_cursor} onBack={() => setSnapshotPages(p => p.slice(0, -1))}
          onNext={next => setSnapshotPages(p => [...p, next])} />
      </>}</DataState>
    </Section>}
  </>;
}
