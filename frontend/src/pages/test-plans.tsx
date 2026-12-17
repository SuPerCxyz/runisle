import type { ManagedProject } from "@/components/project-access";
import { useEffect, useState } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ApiError, queryPath, resource, type ProjectRevision } from "@/lib/api";
import { readPages, type Profile } from "@/lib/environments";
import { localBrowsers, type Browser, type BrowserExecution, type Cell, type Command, type PlanSpec, type Preview, type TestComponent,
  type TestPlan, type TestRun, type TestTarget } from "@/lib/test-runs";
import { useApi, usePreferences } from "@/lib/context";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Facts, PageHeading, Section, State } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Field } from "./environment-profiles";
import { ProjectCollection } from "@/components/project-navigation";

export function ProjectTestPlans() {
  const { id = "" } = useParams();
  return <ProjectCollection projectID={id}>{(project) => <TestPlans key={id} project={project} />}</ProjectCollection>;
}

function TestPlans({ project }: { project: ManagedProject }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [state, setState] = useState("active");
  const projectID = project.project_id;
  const root = resource("projects", projectID);
  const query = useQuery({ queryKey: ["test-plans", actor.tenant_id, projectID, state],
    queryFn: ({ signal }) => readPages<TestPlan>(api, "/test-plans", { project_id: projectID, state }, signal) });
  return <>
    <PageHeading title={t("测试计划", "Test plans")} description={t("固定测试来源、目标版本和浏览器组合。", "Pin suite sources, target revisions, and browser combinations.")}
      action={project.can_write && project.project_revision_manifest_id && <PlanEditor project={project} />} />
    <Section title={t("已保存计划", "Saved test plans")}>
      <div className="mb-3 w-fit"><Field label={t("计划状态", "Test plan status")}><select value={state} onChange={(event) => setState(event.target.value)}>
        <option value="active">{t("可用", "Active")}</option><option value="archived">{t("已归档", "Archived")}</option><option value="">{t("全部", "All")}</option>
      </select></Field></div>
      <DataState query={query}>{(plans) => plans.length ? <ul className="divide-y rounded-md border">{plans.map((plan) =>
        <li key={plan.test_plan_id} className="flex min-w-0 flex-wrap justify-between gap-2 p-3">
          <div className="min-w-0"><Link className="console-link font-medium break-all" to={root + resource("test-plans", plan.test_plan_id)}>{plan.name}</Link>
            <p className="text-xs text-muted-foreground">{t(`修订 ${plan.revision_number}`, `Revision ${plan.revision_number}`)} · {date(plan.created_at)}</p></div>
          <State value={plan.state} />
        </li>)}</ul> : <Empty>{t("没有符合条件的测试计划。", "No test plans match this status.")}</Empty>}</DataState>
    </Section>
  </>;
}

export function ProjectTestPlanDetail() {
  const { id = "", planID = "" } = useParams();
  const [params] = useSearchParams();
  const revision = params.get("revision") ?? "";
  const { api, actor } = useApi();
  const path = resource("test-plans", planID);
  const query = useQuery({ queryKey: ["test-plan", actor.tenant_id, id, planID, revision], queryFn: ({ signal }) =>
    api.read<TestPlan>(queryPath(path, { project_id: id, test_plan_revision_id: revision }), signal) });
  return <ProjectCollection projectID={id}>{(project) => <DataState query={query}>{(plan) =>
    <TestPlanPreview key={plan.test_plan_revision_id} project={project} plan={plan} historical={!!revision} refresh={async () => {
      const result = await query.refetch({ throwOnError: true }); if (!result.data) throw new Error("Missing test plan"); return result.data.version;
    }} />}</DataState>}</ProjectCollection>;
}

function TestPlanPreview({ project, plan, historical, refresh }: { project: ManagedProject; plan: TestPlan; historical: boolean; refresh: () => Promise<number> }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const client = useQueryClient();
  const [preview, setPreview] = useState<Preview>();
  const projectID = project.project_id;
  const path = resource("test-plans", plan.test_plan_id);
  const suite = plan.spec.suite;
  const preferredRevision = suite.kind === "project_source" ? suite.project_revision_manifest_id : project.project_revision_manifest_id;
  const [revision, setRevision] = useState(preferredRevision ?? "");
  const writable = !historical && project.can_write && plan.state === "active";
  return <>
    <PageHeading title={plan.name} description={plan.test_plan_revision_id} action={writable && <>
      <PlanEditor project={project} initial={plan} />
      <ActionDialog title={t("归档测试计划", "Archive test plan")} trigger={t("归档测试计划", "Archive test plan")} variant="outline"
        description={t("原有运行与修订仍可查看。", "Existing runs and revisions remain readable.")} version={plan.version} refreshVersion={refresh}
        onSubmit={async (_, version) => {
          await api.write("POST", path + "/archive", { project_id: projectID }, version);
          await client.invalidateQueries({ queryKey: ["test-plans", actor.tenant_id, projectID] });
          await client.invalidateQueries({ queryKey: ["test-plan", actor.tenant_id, projectID, plan.test_plan_id] });
        }} />
    </>} />
    <Section title={t("固定计划", "Pinned plan")} action={<State value={plan.state} />}>
      {plan.spec.environments.length > 1 && <p role="note" className="rounded-md border p-3 text-sm">
        {t("此计划依赖跨虚拟机服务，已停止派发。仍可查看历史结果。请新建同一虚拟机内运行应用和浏览器的计划，或为每个镜像设置独立组合。",
          "This plan requires services across VMs and cannot run. Historical results remain available. Create a plan that runs the application and browser in one VM, or use an independent combination per image.")}
      </p>}
      <Facts items={[[t("测试来源", "Suite source"), suite.kind === "project_source" ? suite.source_id : suite.kind === "test_suite" ? suite.test_suite_revision_id : suite.artifact_id],
        [t("目标版本", "Target revision"), `${plan.spec.target_id} / ${plan.spec.expected_target_version}`],
        [t("并行上限", "Parallelism limit"), plan.spec.parallelism_limit], [t("测试超时（秒）", "Test timeout (seconds)"), plan.spec.timeout_seconds],
        [t("每个组合最多尝试次数", "Maximum attempts per cell"), plan.spec.retry_policy?.max_platform_attempts ?? 1],
        [t("保留产物", "Artifact kinds"), plan.spec.artifact_policy.kinds.join(", ")]]} />
      <div className="mt-4">
        <h3 className="font-medium">{t("组件", "Components")}</h3>
        <ul className="mt-2 divide-y rounded-md border">{plan.spec.environments.map((item) => <li key={item.component_key} className="break-words px-3 py-2">
          <code>{item.component_key}</code> <span className="text-muted-foreground">{item.role}</span>
          {!!item.depends_on?.length && <p className="text-sm">{t("依赖", "Depends on")} {item.depends_on.join(", ")}</p>}
          {item.service_bindings?.map((binding) => <p key={binding.env_name} className="text-sm">
            <code>{binding.env_name}</code> = <code>{binding.component_key}:{binding.port}{binding.path}</code>
          </p>)}
        </li>)}</ul>
      </div>
      <div className="mt-4 grid gap-3">{plan.spec.matrix.axes.map((axis) => <div key={axis.axis_id} className="min-w-0 rounded-md border px-3 py-2">
        <p className="font-medium">{axis.axis_id}</p><p className="break-words text-muted-foreground">{axis.values.map((value) => value.browser ? `${value.browser.brand} ${value.browser.version} (${value.browser.os.family})` : value.value_id).join(" · ")}</p>
      </div>)}</div>
    </Section>
    {writable && <Section title={t("矩阵预检", "Matrix preflight")}>
      <ActionDialog title={t("生成固定预览", "Generate pinned preview")} trigger={t("生成固定预览", "Generate pinned preview")}
        description={t("检查目标、组合预算与执行能力。", "Check target revisions, matrix budgets, and execution capability.")}
        version={plan.version}
        fields={<Field label={t("项目版本 ID", "Project revision ID")}><Input value={revision} onChange={(event) => { setRevision(event.target.value); setPreview(undefined); }} required /></Field>}
        onSubmit={async (_, expected) => {
          setPreview(undefined);
          setPreview(await api.write<Preview>("POST", path + "/matrix-previews", { project_id: projectID,
            test_plan_revision_id: plan.test_plan_revision_id, project_revision_manifest_id: revision.trim() }, expected));
        }} />
    </Section>}
    {preview && <PreviewPanel preview={preview} projectID={projectID} startAllowed={writable} />}
  </>;
}

export function PreviewPanel({ preview, projectID, startAllowed, originalRequired }: { preview: Preview; projectID: string; startAllowed: boolean; originalRequired?: number }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const navigate = useNavigate();
  const [elapsed, setElapsed] = useState("");
  const deadline = Date.parse(preview.expires_at);
  const expired = elapsed === preview.preview_id || deadline <= Date.now();
  useEffect(() => {
    if (expired) return;
    const timer = window.setTimeout(() => setElapsed(preview.preview_id), Math.max(0, deadline - Date.now()));
    return () => window.clearTimeout(timer);
  }, [deadline, expired, preview.preview_id]);
  const blocked = preview.required_unverified + preview.required_unsupported;
  const [policy, setPolicy] = useState("require_all_supported");
  const required = preview.required_supported + blocked;
  return <Section title={t("固定矩阵预览", "Pinned matrix preview")} action={expired && <State value="stale" />}>
    <Facts items={[[t("组合", "Combinations"), `${preview.final_cell_count} / ${preview.raw_combination_count}`], [t("必测可执行", "Required supported"), preview.required_supported],
      [t("必测受阻", "Required blocked"), blocked], [t("并行上限", "Parallelism limit"), preview.budget.parallelism_limit],
      [t("组合上限", "Cell limit"), preview.budget.max_cells],
      [t("每组合平台尝试上限", "Platform attempts per cell"), preview.budget.max_platform_attempts],
      [t("平台尝试总数上限", "Maximum platform attempts"), preview.cells.filter((cell) => cell.capability_status === "supported").length * preview.budget.max_platform_attempts],
      [t("运行总时长上限（秒）", "Overall run timeout (seconds)"), preview.budget.timeout_seconds],
      [t("预览到期", "Preview expires"), date(preview.expires_at)], [t("预览 SHA-256", "Preview SHA-256"), <code className="break-all text-xs">{preview.preview_sha256}</code>]]} />
    {originalRequired !== undefined && originalRequired !== required && <p className="mt-3 text-muted-foreground">{t(`本次选择原始 ${originalRequired} 项必测中的 ${required} 项。`, `This preview selects ${required} of ${originalRequired} original required cells.`)}</p>}
    {preview.excluded_combinations.length > 0 && <div className="mt-3"><h3 className="font-medium">{t("排除组合", "Excluded combinations")}</h3><ul>
      {preview.excluded_combinations.map((rule, index) => <li key={index} className="break-words text-muted-foreground">{rule.selections.map((item) => `${item.axis_id}=${item.value_id}`).join(", ")} · {rule.reason}</li>)}
    </ul></div>}
    <ul className="mt-4 divide-y rounded-md border">{preview.cells.map((cell) => <CellRow key={cell.cell_id} cell={cell} />)}</ul>
    {startAllowed && <div className="mt-4 flex flex-wrap items-center gap-3">
      {blocked > 0 && <Field label={t("执行策略", "Execution policy")}><select value={policy} onChange={(event) => setPolicy(event.target.value)}>
        <option value="require_all_supported">{t("要求所有必测可执行", "Require all required cells supported")}</option>
        <option value="run_supported_and_report_blocked">{t("运行已支持组合并记录阻塞", "Run supported cells and record blockers")}</option>
      </select></Field>}
      <ActionDialog title={t("启动测试运行", "Start test run")} trigger={t("启动测试运行", "Start test run")}
        description={t("使用这份预览的固定输入。服务端会重新核对有效期和权限。", "Use this pinned preview. The server rechecks expiration and access.")}
        disabled={expired || actor.role !== "admin"}
        version={preview.test_plan_version} onSubmit={async (_, version) => {
          const run = await api.write<TestRun>("POST", "/test-runs", { project_id: projectID, preview_id: preview.preview_id,
            expected_preview_sha256: preview.preview_sha256, execution_policy: policy }, version);
          navigate(resource("projects", projectID) + resource("test-runs", run.test_run_id));
        }} />
      {actor.role !== "admin" && <p className="text-muted-foreground">{t("当前执行路径由管理员启动。", "The current execution path requires an administrator to start the run.")}</p>}
    </div>}
  </Section>;
}

function CellRow({ cell }: { cell: Cell }) {
  const { t } = usePreferences();
  return <li className="min-w-0 p-3">
    <div className="flex flex-wrap items-start justify-between gap-2"><p className="font-medium break-words">
      {cell.selections.map((item) => item.value_id).join(" / ") || t("默认组合", "Default combination")}</p>
      <div className="flex flex-wrap items-center gap-2"><span>{cell.required ? t("必测", "Required") : t("可选", "Optional")}</span><State value={cell.capability_status} /></div>
    </div>
    <p className="text-xs break-all text-muted-foreground">{t("目标版本", "Target revision")} {cell.target_version} · {cell.target_route?.base_url ?? t("等待授权路由", "Awaiting authorized route")}</p>
    <details className="mt-2 min-w-0 text-xs"><summary className="cursor-pointer font-medium">{t("查看固定组件计划", "View pinned component plans")}</summary>
      <p className="mt-2 break-all">{t("组合计划", "Cell plan")} · <code>{cell.cell_plan_id}</code></p>
      {cell.environment_plans.map((entry) => <div key={entry.component_key} className="mt-2 space-y-1 break-all">
        <p>
      {entry.component_key}{entry.browser_execution ? ` · ${entry.browser_execution.resolved_browser.brand} ${entry.browser_execution.resolved_browser.version} (${entry.browser_execution.resolved_browser.os.family})` : ""}
      {entry.template_revision_id ? <> · <Link className="console-link break-all" to={resource("image-catalog", entry.template_revision_id)}>{entry.template_revision_id}</Link></> : ""}
      {entry.resource_limits?.memory_mb ? ` · ${entry.resource_limits.vcpu} vCPU / ${entry.resource_limits.memory_mb} MiB` : ""}
        </p>
        <p>{entry.role} · {entry.plan_id || t("尚未解析出计划", "No resolved plan")}</p>
        {entry.runtime_instance_id && <p>{t("运行实例", "Runtime")} · {entry.runtime_instance_id}</p>}
        {entry.profile_revision_id && <p>{t("环境修订", "Profile revision")} · {entry.profile_revision_id}</p>}
        {entry.evidence_artifact_ids.length > 0 && <p>{t("验证证据", "Evidence")} · {entry.evidence_artifact_ids.join(", ")}</p>}
        {entry.reasons.map((reason, i) => <p className="break-words text-muted-foreground" key={i}>{reason}</p>)}
      </div>)}
    </details>
    {cell.reasons.length > 0 && <ul className="mt-2 list-inside list-disc text-sm text-muted-foreground">{cell.reasons.map((reason) => <li key={reason}>{reason}</li>)}</ul>}
  </li>;
}

const retryReasons: Record<string, [string, string]> = {
  assertion_failed: ["断言失败", "Assertion failed"],
  environment_error: ["环境故障", "Environment error"],
  browser_disconnected: ["浏览器连接中断", "Browser disconnected"],
  timed_out: ["执行超时", "Execution timed out"],
  artifact_error: ["产物校验失败", "Artifact verification failed"],
};

function ProfilePicker({ label, value, profiles, select }: { label: string; value: string; profiles: Profile[]; select: (value: string) => void }) {
  const { t } = usePreferences();
  return <Field label={label}><select value={value} onChange={(event) => select(event.target.value)}>
    <option value="">{t("自动选择", "Resolve automatically")}</option>
    {value && !profiles.some((item) => item.profile_id === value) && <option value={value}>{value}</option>}
    {profiles.map((profile) => <option key={profile.profile_id} value={profile.profile_id}>{profile.name} / {profile.revision_number}</option>)}
  </select></Field>;
}

function nodeCommand(args: string[], timeout: number): Command {
  return { executable: "/usr/bin/node", args, working_dir: "/workspace", timeout_seconds: Math.min(90, timeout) };
}

function singleGuestRunner(key: string, request: TestComponent["environment_request"], app: string, suite: string,
  timeout: number, ports?: number[]): TestComponent {
  return { role: "test_runner", component_key: key, scope: { kind: "project" }, environment_request: request, depends_on: [],
    start_command: nodeCommand([app], timeout), test_command: nodeCommand(["/opt/runisle-browser/run.cjs", suite], timeout),
    ...(ports?.length ? { expose_ports: ports } : {}) };
}

function localMatrix(browsers: Browser[], key: string, limit: number): PlanSpec["matrix"] {
  return { axes: [{ axis_id: "browser", values: browsers.map((browser) => ({
    value_id: browser.engine, kind: "browser", component_key: key, browser,
  })) }], exclude: [], optional_combinations: [], max_cells: limit };
}

function localExecution(browser: Browser): BrowserExecution {
  return { location: "local", framework: "playwright", protocol: "playwright", browser };
}

// PostgreSQL JSONB 重排对象键，数组的顺序仍是计划的一部分。
function sortedJSON(value: unknown): string {
  return JSON.stringify(value, (_, item: unknown) => item && typeof item === "object" && !Array.isArray(item)
    ? Object.fromEntries(Object.entries(item).sort(([a], [b]) => a < b ? -1 : a > b ? 1 : 0)) : item);
}

function formCanRepresent(spec: PlanSpec): boolean {
  const [runner] = spec.environments;
  if (spec.suite.kind !== "project_source" || spec.environments.length !== 1 || runner.role !== "test_runner" ||
    !runner.start_command || !runner.test_command || runner.environment_request.mode === "locked_plan" ||
    (runner.expose_ports?.length ?? 0) > 1 || spec.retry_policy?.max_framework_retries || (spec.retry_policy?.max_platform_attempts ?? 1) > 2) return false;
  const values = spec.matrix.axes[0]?.values ?? [];
  const browsers = localBrowsers.filter((browser) => values.some((v) => v.browser?.engine === browser.engine));
  if (!browsers.length) return false;
  const saved = runner.environment_request;
  const request: TestComponent["environment_request"] = saved.mode === "auto" ? { mode: "auto" }
    : { mode: "profile", profile_id: saved.profile_id, profile_revision_id: saved.profile_revision_id };
  const component = singleGuestRunner(runner.component_key, request, runner.start_command.args[0] ?? "",
    runner.test_command.args.at(-1) ?? "", spec.timeout_seconds, runner.expose_ports);
  return sortedJSON(runner) === sortedJSON(component) &&
    sortedJSON(spec.matrix) === sortedJSON(localMatrix(browsers, runner.component_key, spec.matrix.max_cells)) &&
    sortedJSON(spec.browser_execution) === sortedJSON(localExecution(browsers[0]));
}

function PlanEditor({ project, initial }: { project: ManagedProject; initial?: TestPlan }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const client = useQueryClient();
  const navigate = useNavigate();
  const projectID = project.project_id;
  const path = initial ? resource("test-plans", initial.test_plan_id) : "/test-plans";
  const old = initial?.spec;
  const runner = old?.environments.find((entry) => entry.role === "test_runner");
  const oldSuite = old?.suite;
  const revisionID = oldSuite?.kind === "project_source" ? oldSuite.project_revision_manifest_id : project.project_revision_manifest_id;
  const [targetID, setTarget] = useState(old?.target_id ?? "");
  const [useLatestTarget, setUseLatestTarget] = useState(false);
  const [sourceID, setSource] = useState(oldSuite?.kind === "project_source" ? oldSuite.source_id : "");
  const [app, setApp] = useState(runner?.start_command?.args[0] ?? "");
  const [suite, setSuite] = useState(runner?.test_command?.args.at(-1) ?? "");
  const [browserIDs, setBrowsers] = useState<string[]>(old ? old.matrix.axes.flatMap((axis) => axis.values.flatMap((v) => v.browser?.engine ?? [])) : ["chromium"]);
  const [maxCells, setMax] = useState(old?.matrix.max_cells ?? 3);
  const [parallelism, setParallelism] = useState(old?.parallelism_limit ?? 1);
  const [timeout, setTimeout] = useState(old?.timeout_seconds ?? 150);
  const [failFast, setFailFast] = useState(old?.fail_fast ?? false);
  const [attempts, setAttempts] = useState(old?.retry_policy?.max_platform_attempts ?? 1);
  const [retryOn, setRetryOn] = useState(old?.retry_policy?.retry_on ?? ["assertion_failed"]);
  const [artifactPolicy, setArtifactPolicy] = useState<PlanSpec["artifact_policy"]>(old?.artifact_policy ??
    { collect_on: "always", kinds: ["environment_proof", "screenshot", "junit", "html_report"], retention_seconds: 3600, redact_secrets: true });
  const [profileID, setProfile] = useState(runner?.environment_request.mode === "profile" ? runner.environment_request.profile_id : "");
  const [useLatestProfile, setUseLatestProfile] = useState(false);
  const requiresManual = Boolean(old && !formCanRepresent(old));
  const [manual, setManual] = useState(requiresManual);
  const [advanced, setAdvanced] = useState(old ? JSON.stringify(old, null, 2) : "");
  const targets = useQuery({ queryKey: ["test-targets", actor.tenant_id, projectID, "active"],
    queryFn: ({ signal }) => readPages<TestTarget>(api, "/test-targets", { project_id: projectID, state: "active" }, signal) });
  const profiles = useQuery({ queryKey: ["profiles", actor.tenant_id, "active"],
    queryFn: ({ signal }) => readPages<Profile>(api, "/environment-profiles", { state: "active" }, signal) });
  const revision = useQuery({ queryKey: ["project-revision", actor.tenant_id, projectID, revisionID], enabled: !!revisionID,
    queryFn: ({ signal }) => api.read<ProjectRevision>(resource("projects", projectID) + resource("revisions", revisionID ?? ""), signal) });
  const title = initial ? t("创建计划修订", "Create test plan revision") : t("新建测试计划", "New test plan");
  const over = browserIDs.length > maxCells;
  const target = targets.data?.find((item) => item.target_id === targetID);
  const profileChoices = profiles.data ?? [];
  const pinnedTarget = old?.target_id === targetID && !useLatestTarget ? old : undefined;
  const savedProfile = runner?.environment_request.mode === "profile" && runner.environment_request.profile_id === profileID
    ? runner.environment_request : undefined;
  const currentProfile = profileChoices.find((item) => item.profile_id === profileID);
  return <ActionDialog title={title} trigger={title} variant={initial ? "outline" : "default"}
    description={t("选择已发布的测试来源和已保存的目标。", "Select a published suite source and a saved target.")}
    version={initial?.version}
    name={{ label: t("计划名称", "Test plan name"), initial: initial?.name }}
    submitDisabled={!manual && (over || browserIDs.length === 0 || artifactPolicy.kinds.length === 0 || (attempts > 1 && retryOn.length === 0))}
    fields={<>
      <label className="flex items-center gap-2"><input type="checkbox" checked={manual} disabled={requiresManual} onChange={(event) => setManual(event.target.checked)} />
        {t("编辑完整计划 JSON", "Edit full plan JSON")}</label>
      {manual ? <Field label={t("完整计划规范（JSON）", "Full plan specification (JSON)")}>
        <textarea className="min-h-44 rounded-md border bg-background p-2 font-mono text-xs" value={advanced} onChange={(event) => setAdvanced(event.target.value)} required />
      </Field> : <>
        <Field label={t("测试目标", "Test target")}><select value={targetID} required onChange={(event) => {
          setTarget(event.target.value);
          setUseLatestTarget(false);
        }}>
          <option value="">{t("选择已保存目标", "Choose a saved target")}</option>{targets.data?.map((item) => <option key={item.target_id} value={item.target_id}>{item.name} / v{pinnedTarget?.target_id === item.target_id ? pinnedTarget.expected_target_version : item.version}</option>)}
        </select></Field>
        {old && target && old.target_id === targetID && old.expected_target_version !== target.version &&
          <label className="flex items-center gap-2"><input type="checkbox" checked={useLatestTarget} onChange={(event) => setUseLatestTarget(event.target.checked)} />
            {t(`改用目标 v${target.version}（已固定 v${old.expected_target_version}）`, `Use target v${target.version} (pinned v${old.expected_target_version})`)}</label>}
        <Field label={t("固定测试来源", "Pinned suite source")}><select value={sourceID} onChange={(event) => setSource(event.target.value)} required>
          <option value="">{t("选择项目来源", "Choose a project source")}</option>
          {revision.data?.items.map((item) => { const id = item.project_source_id ?? item.project_repository_id; return id && <option key={id} value={id}>{item.mount_path} / {item.source_type}</option>; })}
        </select></Field>
        {target?.spec.kind === "sandbox_service" && <p className="text-sm text-muted-foreground">
          {t("应用和浏览器在同一虚拟机内运行。每个浏览器组合独立启动，应用端口仅供机内访问。",
            "The application and browser run in the same VM. Each browser combination starts independently. The application port is only reachable inside that VM.")}
        </p>}
        <Field label={t("应用入口绝对路径", "Application entrypoint path")}><Input value={app} onChange={(event) => setApp(event.target.value)} placeholder="/workspace/suite/app.cjs" pattern="/workspace/.+" required /></Field>
        <Field label={t("套件入口绝对路径", "Suite entrypoint path")}><Input value={suite} onChange={(event) => setSuite(event.target.value)} placeholder="/workspace/suite/test.cjs" pattern="/workspace/.+" required /></Field>
        <ProfilePicker label={t("运行器环境配置", "Runner environment profile")} value={profileID} profiles={profileChoices}
          select={(id) => { setProfile(id); setUseLatestProfile(false); }} />
        {savedProfile && currentProfile && savedProfile.profile_revision_id !== currentProfile.profile_revision_id &&
          <label className="flex items-center gap-2 break-all"><input type="checkbox" checked={useLatestProfile} onChange={(event) => setUseLatestProfile(event.target.checked)} />
            {t(`改用当前环境修订（已固定 ${savedProfile.profile_revision_id}）`, `Use current profile revision (pinned ${savedProfile.profile_revision_id})`)}</label>}
        <fieldset className="grid gap-2 rounded-md border p-2"><legend>{t("本地浏览器矩阵", "Local browser matrix")}</legend>
          {localBrowsers.map((item) => <label key={item.engine} className="flex items-center gap-2">
            <input type="checkbox" checked={browserIDs.includes(item.engine)} onChange={(event) => setBrowsers(event.target.checked ? [...browserIDs, item.engine] : browserIDs.filter((id) => id !== item.engine))} />
            {item.engine === "webkit" ? "WebKit on Linux" : item.brand} {item.version}
          </label>)}
        </fieldset>
        <label className="flex items-center gap-2"><input type="checkbox" checked={failFast}
          onChange={(event) => setFailFast(event.target.checked)} />{t("首次失败后停止派发新组合", "Stop scheduling new cells after the first failure")}</label>
        <div className="grid gap-2 sm:grid-cols-3">
          <Field label={t("组合上限", "Cell limit")}><Input type="number" required min={1} max={24} value={maxCells} onChange={(event) => setMax(Number(event.target.value))} /></Field>
          <Field label={t("并行上限", "Parallelism limit")}><Input type="number" required min={1} max={4} value={parallelism} onChange={(event) => setParallelism(Number(event.target.value))} /></Field>
          <Field label={t("超时（秒）", "Timeout (seconds)")}><Input type="number" required min={45} max={86400} value={timeout} onChange={(event) => setTimeout(Number(event.target.value))} /></Field>
        </div>
        <Field label={t("每个组合最多尝试次数", "Maximum attempts per cell")}><select value={attempts} onChange={(event) => setAttempts(Number(event.target.value))}>
          <option value={1}>{t("1 次", "1 attempt")}</option>
          <option value={2}>{t("2 次", "2 attempts")}</option>
        </select></Field>
        {attempts > 1 && <fieldset className="grid gap-2 rounded-md border p-2"><legend>{t("允许自动重试的情况", "Retry on")}</legend>
          {Object.entries(retryReasons).map(([reason, label]) => <label key={reason} className="flex items-center gap-2">
            <input type="checkbox" checked={retryOn.includes(reason)} onChange={(event) => {
              setRetryOn((current) => event.target.checked ? [...current, reason] : current.filter((item) => item !== reason));
            }} />{t(...label)}
          </label>)}
        </fieldset>}
        <fieldset className="grid gap-2 rounded-md border p-2"><legend>{t("浏览器诊断产物", "Browser diagnostics")}</legend>
          <Field label={t("保留时机", "Collect on")}><select value={artifactPolicy.collect_on}
            onChange={(event) => setArtifactPolicy((current) => ({ ...current, collect_on: event.target.value === "failure" ? "failure" : "always" }))}>
            <option value="always">{t("每次尝试", "Every attempt")}</option>
            <option value="failure">{t("失败和重试", "Failures and retries")}</option>
          </select></Field>
          {[
            { kinds: ["junit"], label: t("JUnit 报告", "JUnit report") },
            { kinds: ["html_report"], label: t("HTML 报告", "HTML report") },
            { kinds: ["coverage"], label: t("用例覆盖（JSON）", "Case coverage (JSON)") },
            { kinds: ["stdout", "stderr"], label: t("浏览器控制台", "Browser console") },
            { kinds: ["trace"], label: t("Playwright 追踪", "Playwright trace") },
            { kinds: ["video"], label: t("浏览器录像", "Browser video") },
          ].map(({ kinds, label }) => <label key={kinds[0]} className="flex items-center gap-2">
            <input type="checkbox" checked={kinds.every((kind) => artifactPolicy.kinds.includes(kind))}
              onChange={(event) => setArtifactPolicy((current) => ({ ...current, kinds: event.target.checked
                ? [...new Set([...current.kinds, ...kinds])] : current.kinds.filter((kind) => !kinds.includes(kind)) }))} />{label}
          </label>)}
          <p className="text-sm text-muted-foreground">{t("完整分片可额外生成汇总报告。日志、追踪和录像取决于运行环境。截图和录像不遮挡画面中的敏感信息。",
            "Complete shard groups can produce merged reports. Logs, traces and video depend on the runner. Screenshots and videos do not mask sensitive pixels.")}</p>
        </fieldset>
        <p className={over ? "text-destructive" : "text-muted-foreground"} role="status">{t(`预计 ${browserIDs.length} 个必测组合，上限 ${maxCells}。`, `${browserIDs.length} required combinations, limit ${maxCells}.`)}</p>
      </>}
    </>}
    onSubmit={async (name, expected) => {
      let spec: PlanSpec;
      if (manual) {
        try { spec = JSON.parse(advanced) as PlanSpec; }
        catch { throw new ApiError(400, "INVALID_FORM", t("计划规范需要有效的 JSON。", "The plan specification must be valid JSON.")); }
        if (!spec || typeof spec !== "object" || Array.isArray(spec)) throw new ApiError(400, "INVALID_FORM", t("计划规范需要一个 JSON 对象。", "The plan specification must be a JSON object."));
      } else {
        const browsers: Browser[] = localBrowsers.filter((item) => browserIDs.includes(item.engine));
        if (!revisionID || !sourceID || !target || !browsers.length || over) {
          throw new Error(t("请选择有效来源、目标和浏览器，并满足组合上限。", "Choose a valid source, target, and browser within the cell limit."));
        }
        const serviceURL = target.spec.kind === "sandbox_service" ? new URL(target.spec.allowed_origins[0]) : null;
        const servicePort = serviceURL ? Number(serviceURL.port || (serviceURL.protocol === "http:" ? 80 : 443)) : undefined;
        function environment(id: string): TestComponent["environment_request"] {
          if (!id) return { mode: "auto" };
          if (!useLatestProfile && savedProfile && savedProfile.profile_id === id) return savedProfile;
          const profile = profileChoices.find((choice) => choice.profile_id === id);
          if (!profile) throw new Error(t("所选的环境配置已不可用。", "The selected environment profile is unavailable."));
          return { mode: "profile", profile_id: profile.profile_id, profile_revision_id: profile.profile_revision_id };
        }
        const key = pinnedTarget && runner ? runner.component_key : target.spec.service_component_key ?? "runner";
        const testRunner = singleGuestRunner(key, environment(profileID), app.trim(), suite.trim(), timeout,
          pinnedTarget ? runner?.expose_ports : servicePort ? [servicePort] : undefined);
        spec = { ...old, suite: { ...(oldSuite?.kind === "project_source" ? oldSuite : { path: "." }), kind: "project_source",
            source_id: sourceID, project_revision_manifest_id: revisionID }, target_id: target.target_id,
          expected_target_version: pinnedTarget?.expected_target_version ?? target.version, environments: [testRunner],
          browser_execution: localExecution(browsers[0]), matrix: localMatrix(browsers, testRunner.component_key, maxCells),
          parallelism_limit: parallelism, timeout_seconds: timeout, fail_fast: failFast,
          ...(!old ? { test_data_isolation: { mode: "per_attempt_namespace" } } : {}), artifact_policy: artifactPolicy };
        if (attempts > 1) {
          spec.retry_policy = { ...old?.retry_policy, max_platform_attempts: attempts, max_framework_retries: 0, retry_on: retryOn, preserve_failed_attempts: true };
        } else if (old?.retry_policy && old.retry_policy.max_platform_attempts > 1) {
          delete spec.retry_policy;
        }
      }
      const saved = await api.write<TestPlan>(initial ? "PATCH" : "POST", path, { name, spec, project_id: projectID }, expected);
      client.setQueryData(["test-plan", actor.tenant_id, projectID, saved.test_plan_id, ""], saved);
      await client.invalidateQueries({ queryKey: ["test-plans", actor.tenant_id, projectID] });
      navigate(resource("projects", projectID) + resource("test-plans", saved.test_plan_id));
    }} />;
}
