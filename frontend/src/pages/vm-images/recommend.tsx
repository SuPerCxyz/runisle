import { useCallback, useEffect, useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { LoaderCircle, Plus, Trash2 } from "lucide-react";
import { ApiError, newIdempotencyKey, resource, type Operation, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { environmentRoles, readPages, taskKinds, type Requirement } from "@/lib/environments";
import { terms, validTerms, type ImageMatch } from "@/lib/vm-images";
import { ActionDialog } from "@/components/action-dialog";
import { Choice, ChoiceItem } from "@/components/choice";
import { useProjectAccess } from "@/components/project-access";
import { ErrorPanel } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { useCreateSettings } from "../settings/create";
import { useInactivity } from "../inactivity-fields";
import { formatSize, useDiskMinimum } from "./disk";
import { DistributionFields, ImageField, ImageProblem, validDistribution } from "./fields";

const reasonLabels: Record<string, string> = {
  "The verified root disk meets the minimum size.": "实测根盘达到最低容量要求。",
  "No verified distribution and root disk meet the requested requirements.": "没有同时满足实测发行版与根盘要求的修订。",
  "Published, verified, authorized and within host capacity.": "已发布，验证及授权有效，节点容量满足要求。",
  "A current project revision is required.": "项目需要当前修订。",
  "The selected release changed during matching.": "匹配时发布版本已变化，请重新匹配。",
  "Several eligible images share the highest score. Select a revision explicitly.": "多个可用修订得分相同，请手动选择。",
  "Selected the pinned runtime build using current Guest evidence.": "依据当前来宾实测证据选定固定构建。",
  "Reused the most recently verified environment for this task, scope and dependency fingerprint.": "复用了符合当前任务、范围和依赖指纹的最近已验证环境。",
  "Project resource constraints differ from the request.": "请求规格与项目资源约束不一致。",
  "No runtime is configured for this tenant.": "当前没有可用运行环境。",
  "No configured runtime matches the selected template or the profile's allowed instances.": "没有符合指定模板或配置所允许运行实例的镜像。",
  "The observed Guest platform does not satisfy the requested platform.": "来宾实测平台不符合请求。",
  "The configured build has no current verified Guest image probe.": "当前构建缺少有效的来宾实测证据。",
  "The image is not enabled for new execution.": "镜像已停用。",
};

function translatedReason(value: string) {
  return reasonLabels[value] ?? value.replace(/^Measured distribution: /, "实测发行版 · ").replace(/^Task matches: /, "任务命中 · ").replace(/^Preference matches: /, "偏好命中 · ").replace(/^Measured: /, "实测工具 · ");
}

type SelectedPlan = { project: string; id: string };

export function RecommendImage() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const navigate = useNavigate();
  const cache = useQueryClient();
  const inactivity = useInactivity();
  const [plan, setPlan] = useState<SelectedPlan>();
  const settings = useCreateSettings(plan?.project);
  const choosePlan = useCallback((next?: SelectedPlan) => {
    if (!next) settings.reset();
    setPlan(next);
  }, [settings.reset]);
  if (actor.role === "viewer") return null;
  return <ActionDialog trigger={t("按任务匹配镜像", "Match image to task")} title={t("使用计划创建沙箱", "Create sandbox from plan")}
    variant="outline" description={t("先核对实测工具和可用容量，再根据任务与偏好推荐已发布的镜像。仅在确认后创建沙箱。", "Check observed tools and capacity, then rank published images by task and preferences. A sandbox is only created on confirmation.")}
    name={{ label: t("沙箱名称", "Sandbox name") }} onPrepare={() => { inactivity.reset(); settings.reset(); }} onDismiss={settings.reset}
    fields={<><MatchFields choose={choosePlan} />{inactivity.fields}{plan && settings.fields}</>}
    submitDisabled={!plan || inactivity.invalid || settings.invalid} onSubmit={async (name) => {
      if (!plan) throw new ApiError(409, "PLAN_STALE", "");
      const operation = await api.write<Operation>("POST", "/sandboxes", { ...settings.input, project_id: plan.project, name, plan_id: plan.id, lifecycle_policy: inactivity.policy });
      void cache.invalidateQueries({ queryKey: ["sandboxes", actor.tenant_id] });
      if (operation.resource_id) navigate(resource("sandboxes", operation.resource_id), { state: { sandboxOperation: operation.operation_id } });
      else navigate(resource("operations", operation.operation_id));
    }} />;
}

function MatchFields({ choose }: { choose: (value?: SelectedPlan) => void }) {
  const { api, actor } = useApi();
  const { t, language } = usePreferences();
  const reasons = (items: string[]) => (language === "zh-CN" ? items.map(translatedReason) : items).join(" · ");
  const projects = useQuery({
    queryKey: ["projects", actor.tenant_id, actor.user_id, "sandbox-options"], retry: false, gcTime: 0,
    queryFn: ({ signal }) => readPages<Project>(api, "/projects", { state: "active" }, signal),
  });
  const [project, setProject] = useState("");
  const access = useProjectAccess(project);
  const selected = projects.data?.find((item) => item.project_id === project);
  const writable = !!selected?.project_revision_manifest_id && access.isSuccess && access.data.can_write && access.data.state === "active" && access.data.project_id === project;
  const [task, setTask] = useState("");
  const [preferences, setPreferences] = useState("");
  const [kind, setKind] = useState("develop");
  const [role, setRole] = useState("workspace");
  const [cpu, setCpu] = useState("");
  const [memory, setMemory] = useState("");
  const [distribution, setDistribution] = useState("");
  const [version, setVersion] = useState("");
  const minimum = useDiskMinimum(reset);
  const [tools, setTools] = useState<Requirement[]>([]);
  const [result, setResult] = useState<ImageMatch>();
  const [error, setError] = useState<unknown>();
  const [pending, setPending] = useState(false);
  const controller = useRef<AbortController | null>(null);
  const valid = writable && minimum.valid && validDistribution(distribution.trim(), version.trim()) && !!task.trim() && validTerms(terms(preferences)) &&
    (!cpu || (/^[1-9]\d*$/.test(cpu) && Number(cpu) <= 256)) &&
    (!memory || (/^[1-9]\d*$/.test(memory) && Number(memory) >= 128 && Number(memory) <= 1048576)) &&
    tools.every((tool) => !!tool.name.trim() && !!tool.version_constraint.trim());
  useEffect(() => () => { controller.current?.abort(); choose(); }, [choose]);
  useEffect(() => {
    controller.current?.abort();
    choose();
    setResult(undefined);
  }, [writable, selected?.project_revision_manifest_id, choose]);
  function reset() {
    setResult(undefined);
    setError(undefined);
    choose();
  }
  function changeTool(index: number, patch: Partial<Requirement>) {
    setTools(tools.map((tool, i) => i === index ? { ...tool, ...patch } : tool));
    reset();
  }
  async function match(id?: string) {
    if (!valid || pending || controller.current) return;
    const running = new AbortController();
    controller.current = running;
    reset();
    setPending(true);
    try {
      const response = await api.writeWithKey<ImageMatch>("POST", "/vm-images/recommend", newIdempotencyKey(), {
        distribution: distribution.trim() || undefined, distribution_version: version.trim() || undefined,
        min_rootfs_bytes: minimum.bytes,
        project_id: project, task: task.trim(), preferences: terms(preferences), template_revision_id: id,
        environment_context: { scope: { kind: "project" }, task_kind: kind, role },
        tool_requirements: tools.map((tool) => ({ ...tool, name: tool.name.trim(), version_constraint: tool.version_constraint.trim() })),
        vcpu: cpu ? Number(cpu) : undefined, memory_mb: memory ? Number(memory) : undefined,
      }, running.signal);
      running.signal.throwIfAborted();
      setResult(response);
      if (response.status === "resolved" && response.plan_id) choose({ project, id: response.plan_id });
    } catch (issue) {
      if (!running.signal.aborted) setError(issue);
    } finally {
      controller.current = null;
      setPending(false);
    }
  }
  const states = {
    resolved: t("已生成环境计划", "Environment plan ready"),
    needs_selection: t("多个镜像并列，请手动选择", "Multiple matches. Select an image"),
    incompatible: t("没有符合要求的镜像", "No compatible images"),
    blocked: t("当前无法分配环境", "Environment unavailable"),
    needs_revalidation: t("需要重新验证", "Verification required"),
  };
  return <fieldset className="grid min-w-0 gap-3" disabled={pending}>
    <ImageField label={t("项目", "Project")}>
      <Choice required value={project} onValueChange={(id) => { setProject(id); reset(); }}>
        <ChoiceItem value="">{t("选择项目", "Select a project")}</ChoiceItem>
        {projects.data?.map((item) => <ChoiceItem key={item.project_id} value={item.project_id}>{item.name}</ChoiceItem>)}
      </Choice>
    </ImageField>
    {projects.isError && <ErrorPanel error={projects.error} retry={() => void projects.refetch()} />}
    {projects.isSuccess && !projects.data.length && <p>{t("请先创建可写项目。", "Create a writable project first.")}</p>}
    {project && access.isError && <ErrorPanel error={access.error} retry={() => void access.refetch()} />}
    {selected && !selected.project_revision_manifest_id && <p role="alert">{t("此项目还没有当前修订。请通过 API 导入修订或选择其他项目。", "This project has no current revision. Import one via the API or select another project.")}</p>}
    {selected?.project_revision_manifest_id && access.isSuccess && !writable && <p role="alert">{t("需要可写的活动项目。", "Choose an active project you can edit.")}</p>}
    <ImageField label={t("任务描述", "Task description")}><Textarea required maxLength={1024} value={task}
      onChange={(e) => { setTask(e.target.value); reset(); }} /></ImageField>
    <ImageField label={t("匹配偏好（逗号分隔）", "Match preferences (comma-separated)")}><Input value={preferences}
      onChange={(e) => { setPreferences(e.target.value); reset(); }} /></ImageField>
    {!validTerms(terms(preferences)) && <p role="alert">{t("偏好最多 16 项，每项最多 64 字。", "Use up to 16 preferences, each up to 64 characters.")}</p>}
    <div className="grid min-w-0 gap-3 sm:grid-cols-2">
      <ImageField label={t("任务类型", "Task type")}><Choice value={kind} onValueChange={(value) => { setKind(value); reset(); }}>
        {taskKinds.map((value) => <ChoiceItem key={value}>{value}</ChoiceItem>)}
      </Choice></ImageField>
      <ImageField label={t("组件角色", "Component role")}><Choice value={role} onValueChange={(value) => { setRole(value); reset(); }}>
        {environmentRoles.map((value) => <ChoiceItem key={value}>{value}</ChoiceItem>)}
      </Choice></ImageField>
      <ImageField label="vCPU"><Input type="number" min={1} max={256} value={cpu} onChange={(e) => { setCpu(e.target.value); reset(); }} /></ImageField>
      <ImageField label={t("内存（MiB）", "Memory (MiB)")}><Input type="number" min={128} max={1048576} value={memory} onChange={(e) => { setMemory(e.target.value); reset(); }} /></ImageField>
    </div>
    <h3 className="border-t pt-3 text-sm font-medium">{t("实测硬性条件", "Required observations")}</h3>
    <DistributionFields name={distribution} version={version} setName={(value) => { setDistribution(value); reset(); }}
      setVersion={(value) => { setVersion(value); reset(); }} />
    {minimum.fields}
    {tools.map((tool, i) => <div className="grid min-w-0 gap-3 rounded-md border p-3 sm:grid-cols-2" key={i}>
      <ImageField label={t("工具名称", "Tool name")}><Input required maxLength={64} value={tool.name} onChange={(e) => changeTool(i, { name: e.target.value })} /></ImageField>
      <ImageField label={t("版本要求", "Version requirement")}><Input required maxLength={128} value={tool.version_constraint} onChange={(e) => changeTool(i, { version_constraint: e.target.value })} /></ImageField>
      <ImageField label={t("用途", "Purpose")}><Choice value={tool.purpose} onValueChange={(purpose) => changeTool(i, { purpose })}>
        {["runtime", "compiler", "package_manager", "debugger", "test_runner", "browser", "system_library", "utility"].map((item) => <ChoiceItem key={item}>{item}</ChoiceItem>)}
      </Choice></ImageField>
      <Button type="button" variant="outline" className="self-end" onClick={() => { setTools(tools.filter((_, n) => n !== i)); reset(); }}><Trash2 />{t("移除要求", "Remove requirement")}</Button>
    </div>)}
    <div className="flex flex-wrap gap-2">
      <Button type="button" variant="outline" disabled={tools.length >= 32} onClick={() => { setTools([...tools, { name: "", purpose: "runtime", required: true, version_constraint: "" }]); reset(); }}>
        <Plus />{t("添加工具要求", "Add tool requirement")}
      </Button>
      <Button type="button" disabled={!valid || pending} onClick={() => void match()}>
        {pending && <LoaderCircle className="motion-safe:animate-spin" />}{t("匹配镜像", "Match images")}
      </Button>
    </div>
    {error !== undefined && <ImageProblem error={error} />}
    {result && <div role="status" className="grid min-w-0 gap-2 rounded-lg border p-3 text-sm wrap-anywhere">
      <strong>{states[result.status]}</strong>
      {!!result.reasons?.length && <p>{reasons(result.reasons)}</p>}
      {result.plan_id && <code className="text-xs">{result.plan_id}</code>}
      {result.candidates?.map((candidate) => <div key={candidate.template_revision_id} className="grid gap-1 border-t pt-2">
        <div className="font-medium">{candidate.name} · {t("得分", "Score")} {candidate.score}</div>
        <p className="text-muted-foreground">{t("实测", "Observed")} · {[candidate.distribution, candidate.distribution_version,
          candidate.size_bytes && formatSize(candidate.size_bytes)].filter(Boolean).join(" · ") || "—"}</p>
        <code className="text-xs">{candidate.template_revision_id}</code>
        <p className="text-muted-foreground">{reasons(candidate.reasons ?? [])}</p>
        {candidate.template_revision_id === result.template_revision_id && result.status === "resolved" ?
          <strong>{t("已选中", "Selected")}</strong> :
          <Button type="button" variant="outline" size="sm" onClick={() => void match(candidate.template_revision_id)}>{t("选择此修订", "Select this revision")}</Button>}
      </div>)}
    </div>}
  </fieldset>;
}
