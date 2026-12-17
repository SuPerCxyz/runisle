import { lazy, Suspense, useId, useMemo, useState, type FormEvent } from "react";
import { Link, useLocation, useNavigate, useParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ActionDialog } from "@/components/action-dialog";
import { DataTable } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ApiError, newIdempotencyKey, queryPath, resource, watchOperation, type Page, type Project, type ProjectRevision, type Readiness, type Sandbox, type Workspace } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { readPages } from "@/lib/environments";
import { useOperation } from "./operations";

type Session = {
  session_id: string;
  state: string;
  version: number;
  binding_version: number;
  project_ids: string[];
  workspace_ids: string[];
  sandbox_id: string | null;
  last_activity_at: string;
};

type Binding = { binding_id: string; project_id: string; role: "primary" | "auxiliary" };
type Opening = {
  session_id: string;
  binding_version: number;
  resolution?: { selected_project_id?: string };
  stage: string;
  required_action: string;
  sync_plan_id: string | null;
  workspace_ids: string[];
  sandbox_id: string | null;
  operation_id: string | null;
  guest_agent_ready: boolean;
  workspace_ready: boolean;
  image_ready: boolean;
  tools_ready: boolean;
};
type SyncPlan = { sync_plan_id: string; required_action: string };
type ResumeMode = "new_from_saved_revision" | "continue_workspace" | "new_from_remote_ref";

const CreateAgentTask = lazy(async () => ({ default: (await import("./agent-tasks")).CreateAgentTask }));

export function useActiveProjects(guarded = false) {
  const { api, actor } = useApi();
  return useQuery({
    queryKey: ["projects", actor.tenant_id, actor.user_id, "session-choices", guarded],
    ...(guarded ? { gcTime: 0, staleTime: 0, refetchInterval: 5_000, retry: false } : {}),
    queryFn: async ({ signal }) => {
      const projects: Project[] = [];
      let cursor: string | null = null;
      do {
        const page: Page<Project> = await api.read(queryPath("/projects", {
          cursor: cursor ?? undefined, state: "active", limit: 200,
        }), signal);
        projects.push(...page.items);
        cursor = page.next_cursor;
      } while (cursor !== null);
      return projects;
    },
  });
}

function SessionLinks({ collection, ids, names, states }: {
  collection: "projects" | "workspaces"; ids: string[]; names?: Map<string, string>; states?: Map<string, Workspace>;
}) {
  const { t } = usePreferences();
  if (ids.length === 0) return <span className="text-muted-foreground">{t("无", "None")}</span>;
  return <ul className="flex min-w-0 flex-col gap-2">{ids.map((id) => (
    <li key={id} className="flex min-w-0 flex-wrap items-center gap-2">
      <Link className="console-link break-all" to={resource(collection, id)}>{names?.get(id) ?? id}</Link>
      {states?.has(id) && <WorkspaceState item={states.get(id)!} />}
    </li>
  ))}</ul>;
}

function WorkspaceState({ item }: { item: Workspace }) {
  const { t } = usePreferences();
  return <>
    {item.dirty_state !== "clean" && <State value={item.dirty_state} />}
    {item.checkpoint_error ? <State value="failed" /> :
      item.checkpoint_generation === item.current_generation ? <State value={item.durability} /> :
      item.current_generation > 0 || item.dirty_state !== "clean" ? <State value="none" /> :
      <span className="text-xs text-muted-foreground">{t("初始版本", "Initial revision")}</span>}
  </>;
}

export function Sessions() {
  const { id = "" } = useParams();
  return <SessionList key={id} projectScope={id} />;
}

function SessionList({ projectScope: id }: { projectScope: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const projectChoices = useActiveProjects();
  const projects = new Map(projectChoices.data?.map((project) => [project.project_id, project.name]));
  const [projectID, setProjectID] = useState(id);
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const sessions = useQuery({
    queryKey: ["sessions", actor.tenant_id, projectID, cursor],
    queryFn: ({ signal }) => api.read<Page<Session>>(queryPath("/sessions", { project_id: projectID, cursor, limit: 25 }), signal),
  });
  const columns: ColumnDef<Session>[] = [
    {
      accessorKey: "session_id", header: t("会话 ID", "Session ID"),
      cell: ({ row }) => <Link className="console-link block min-w-20 max-w-40 whitespace-normal break-all font-medium sm:max-w-sm"
        to={resource("sessions", row.original.session_id)}>{row.original.session_id}</Link>,
    },
    {
      accessorKey: "state", header: t("状态", "Status"),
      cell: ({ row }) => <State value={row.original.state} />,
    },
    {
      accessorKey: "last_activity_at", header: t("最近活动", "Last activity"),
      cell: ({ row }) => <time dateTime={row.original.last_activity_at}>{date(row.original.last_activity_at)}</time>,
    },
  ];
  return (
    <div className="page">
      {id && <Link className="console-link w-fit" to={resource("projects", id)}>{projects.get(id) ?? t("返回项目", "Back to project")}</Link>}
      <PageHeading title={t("业务会话", "Sessions")} />
      {actor.role !== "viewer" && <Section title={t("开启会话", "Open a session")}>
        <OpenSessionForm initialProject={id} />
      </Section>}
      <Section title={t("我的会话", "My sessions")} action={<Freshness at={sessions.dataUpdatedAt} stale={sessions.isError} />}>
        {!id && <div className="mb-4 flex flex-wrap items-center gap-2">
          <Label htmlFor="session-project-filter">{t("筛选项目", "Filter by project")}</Label>
          <select id="session-project-filter" className="max-w-full" value={projectID} onChange={(event) => {
            setProjectID(event.target.value);
            setCursors([]);
          }}>
            <option value="">{t("所有项目", "All projects")}</option>
            {projectChoices.data?.map((project) => <option key={project.project_id} value={project.project_id}>{project.name}</option>)}
          </select>
          {projectChoices.error && <ErrorPanel error={projectChoices.error} retry={() => void projectChoices.refetch()} />}
        </div>}
        <DataState query={sessions}>{(result) => <>
          {result.items.length > 0
            ? <DataTable columns={columns} data={result.items} label={t("会话列表", "Session list")} />
            : <Empty>{t("此范围内没有会话。", "No sessions in this scope.")}</Empty>}
          {(cursor || result.next_cursor) && <div className="flex gap-2">
            <Button type="button" size="sm" variant="outline" disabled={!cursor} onClick={() => setCursors(cursors.slice(0, -1))}>
              {t("上一页", "Previous")}
            </Button>
            <Button type="button" size="sm" variant="outline" disabled={!result.next_cursor} onClick={() => {
              if (result.next_cursor) setCursors([...cursors, result.next_cursor]);
            }}>{t("下一页", "Next")}</Button>
          </div>}
        </>}</DataState>
      </Section>
    </div>
  );
}

function OpenSessionForm({ initialProject = "", session }: { initialProject?: string; session?: Session }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const choices = useActiveProjects(true);
  const review = useMemo(() => newIdempotencyKey(), [api]);
  const [projectID, setProjectID] = useState(initialProject);
  const [mode, setMode] = useState<ResumeMode>("new_from_saved_revision");
  const [baseline, setBaseline] = useState("");
  const [workspaceID, setWorkspaceID] = useState("");
  const prefix = useId();
  const selected = choices.isSuccess ? choices.data.find((project) => project.project_id === projectID) : undefined;
  const [sourceRefs, setSourceRefs] = useState<Record<string, string>>({});
  const current = selected?.project_revision_manifest_id;
  const manifest = useQuery({
    queryKey: ["session-source-refs", actor.tenant_id, actor.user_id, projectID, current, review], gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<ProjectRevision>(resource("projects", projectID) + resource("revisions", current ?? ""), signal),
    enabled: mode === "new_from_remote_ref" && !!current,
  });
  const repositories = manifest.data?.items.filter((item) => item.source_type === "git" && item.project_repository_id) ?? [];
  const multiple = (manifest.data?.items.length ?? 0) > 1;
  const fields = repositories.map((item) => {
    const id = item.project_repository_id!;
    return { source_id: id, repository_id: id, remote_ref: (sourceRefs[id] ?? "").trim() };
  });
  const workspaces = useQuery({
    queryKey: ["workspaces", actor.tenant_id, projectID, "session-choices", actor.user_id, review], gcTime: 0, retry: false, refetchInterval: 5_000,
    queryFn: async ({ signal }) => {
      const workspaces: Workspace[] = [];
      let cursor: string | null = null;
      do {
        const page: Page<Workspace> = await api.read(queryPath("/workspaces", {
          project_id: projectID, cursor: cursor ?? undefined, limit: 200,
        }), signal);
        workspaces.push(...page.items);
        cursor = page.next_cursor;
      } while (cursor !== null);
      return workspaces;
    },
    enabled: !!selected && mode === "continue_workspace",
  });
  const submit = useMutation({
    mutationFn: () => api.write<Opening>("POST", "/sessions/open", {
      explicit_project_id: projectID,
      session_id: session?.session_id,
      resume_mode: mode,
      ...(mode === "continue_workspace" ? { workspace_id: workspaceID } : {
        baseline: mode === "new_from_remote_ref" ? multiple ? { source_refs: fields } : { remote_ref: baseline.trim() } : baseline.trim()
          ? { checkpoint_id: baseline.trim() } : { revision_id: selected?.project_revision_manifest_id },
      }),
    }, session?.version),
    onSuccess: (result) => {
      void queryClient.invalidateQueries({ queryKey: ["sessions", actor.tenant_id] });
      void queryClient.invalidateQueries({ queryKey: ["session", actor.tenant_id, result.session_id] });
      void queryClient.invalidateQueries({ queryKey: ["session-bindings", actor.tenant_id, result.session_id] });
      void queryClient.invalidateQueries({ queryKey: ["workspaces", actor.tenant_id] });
      navigate(resource("sessions", result.session_id), { state: { opening: result } });
    },
    onError: (error) => {
      if (error instanceof ApiError && error.code === "STALE_VERSION" && session) {
        void queryClient.invalidateQueries({ queryKey: ["session", actor.tenant_id, session.session_id] });
      }
    },
  });
  const missingBaseline = mode === "continue_workspace" ? workspaceID === "" : mode === "new_from_remote_ref"
    ? !repositories.length || manifest.isFetching || !!manifest.error || (multiple ? fields.some((item) => !item.remote_ref) : !baseline.trim()) : !(baseline.trim() || selected?.project_revision_manifest_id);
  function onSubmit(event: FormEvent) {
    event.preventDefault();
    if (projectID && !missingBaseline) submit.mutate();
  }
  return (
    <form className="flex flex-col gap-3" onSubmit={onSubmit}>
      <fieldset className="grid min-w-0 grid-cols-1 gap-3 sm:grid-cols-2" disabled={submit.isPending}>
        <div className="grid min-w-0 grid-cols-1 gap-2">
          <Label htmlFor={prefix + "-project"}>{t("会话项目", "Session project")}</Label>
          <select id={prefix + "-project"} className="w-full min-w-0" required value={projectID} onChange={(event) => {
            setProjectID(event.target.value);
            setSourceRefs({});
            setWorkspaceID("");
            setBaseline("");
            submit.reset();
          }}>
            <option value="">{t("选择项目", "Select a project")}</option>
            {projectID && choices.isLoading && <option value={projectID}>{projectID}</option>}
            {choices.isSuccess && choices.data.map((project) => <option key={project.project_id} value={project.project_id}>{project.name}</option>)}
          </select>
        </div>
        <div className="grid min-w-0 gap-2">
          <Label htmlFor={prefix + "-mode"}>{t("恢复方式", "Resume mode")}</Label>
          <select id={prefix + "-mode"} value={mode} onChange={(event) => {
            setMode(event.target.value as ResumeMode);
            setSourceRefs({});
            setBaseline("");
            setWorkspaceID("");
            submit.reset();
          }}>
            <option value="new_from_saved_revision">{t("从保存版本创建副本", "Create from a saved revision")}</option>
            <option value="continue_workspace">{t("继续工作副本", "Continue a workspace")}</option>
            <option value="new_from_remote_ref">{t("从 Git 引用创建副本", "Create from a Git ref")}</option>
          </select>
        </div>
        {mode === "continue_workspace" ? <div className="grid min-w-0 gap-2 sm:col-span-2">
          <Label htmlFor={prefix + "-workspace"}>{t("工作副本", "Workspace")}</Label>
          <select id={prefix + "-workspace"} required value={workspaceID} onChange={(event) => setWorkspaceID(event.target.value)}>
            <option value="">{workspaces.isFetching ? t("正在读取工作副本", "Loading workspaces") : t("选择工作副本", "Select a workspace")}</option>
            {selected && workspaces.isSuccess && workspaces.data.map((workspace) => <option key={workspace.workspace_id} value={workspace.workspace_id}>{workspace.name}</option>)}
          </select>
          {workspaces.error && <ErrorPanel error={workspaces.error} retry={() => void workspaces.refetch()} />}
          {workspaces.data?.length === 0 && <p className="text-sm text-muted-foreground">{t("此项目没有可见的工作副本。", "This project has no visible workspaces.")}</p>}
        </div> : <div className="grid min-w-0 gap-2 sm:col-span-2">
          {mode === "new_from_remote_ref" ? <>
            <p className="text-sm text-muted-foreground">{t("各仓库使用已授权的远端分支。非 Git 来源保留当前修订。新副本不包含本地未提交的修改。", "Use an authorized remote branch per repository. Other sources retain their fixed revision. The new copy excludes uncommitted local edits.")}</p>
            {manifest.error ? <ErrorPanel error={manifest.error} retry={() => void manifest.refetch()} /> : manifest.isFetching ?
              <p>{t("正在读取当前修订", "Loading revision")}</p> : projectID && !repositories.length ? <p role="alert">{t("请先在此项目登记 Git 来源。", "Register a Git source on this project first.")}</p> :
              repositories.map((item) => {
                const id = item.project_repository_id!;
                return <div key={id} className="grid min-w-0 gap-1">
                  <Label htmlFor={prefix + "-" + id} className="break-all">{t("Git 引用", "Git ref")}{multiple && " · " + item.mount_path}</Label>
                  <Input id={prefix + "-" + id} required maxLength={1024} placeholder="refs/heads/main"
                    autoComplete="off" value={multiple ? sourceRefs[id] ?? "" : baseline}
                    onChange={(event) => multiple ? setSourceRefs({ ...sourceRefs, [id]: event.target.value }) : setBaseline(event.target.value)} />
                  <code className="break-all text-xs text-muted-foreground">{id}</code>
                </div>;
              })}
          </> : <>
            <Label htmlFor={prefix + "-baseline"}>{t("检查点 ID（可选）", "Checkpoint ID (optional)")}</Label>
            <Input id={prefix + "-baseline"} value={baseline} onChange={(event) => setBaseline(event.target.value)} maxLength={128} />
          </>}
          {mode === "new_from_saved_revision" && selected?.project_revision_manifest_id && <p className="break-all text-sm text-muted-foreground">
            {t("默认使用当前项目版本", "Default project revision")} <code>{selected.project_revision_manifest_id}</code>
          </p>}
        </div>}
      </fieldset>
      {choices.error && <ErrorPanel error={choices.error} retry={() => void choices.refetch()} />}
      {submit.error && <ErrorPanel error={submit.error} />}
      <Button type="submit" className="w-fit" disabled={!selected || missingBaseline || submit.isPending || (mode === "continue_workspace" && !workspaces.isSuccess)}>
        {submit.isPending ? t("正在开启会话", "Opening session") : session ? t("恢复此会话", "Resume this session") : t("开启会话", "Open session")}
      </Button>
    </form>
  );
}

export function SessionDetail() {
  const id = useParams().id ?? "";
  return <SessionDetails key={id} id={id} />;
}

function SessionDetails({ id }: { id: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const location = useLocation();
  const queryClient = useQueryClient();
  const choices = useActiveProjects(true);
  const review = useMemo(() => newIdempotencyKey(), [api]);
  const names = new Map(choices.isSuccess ? choices.data.map((project) => [project.project_id, project.name]) : []);
  const path = resource("sessions", id);
  const key = ["session", actor.tenant_id, id, actor.user_id, review];
  const bindingKey = ["session-bindings", actor.tenant_id, id, actor.user_id, review];
  const opening = (location.state as { opening?: Opening } | null)?.opening;
  const session = useQuery({
    queryKey: key, gcTime: 0, retry: false, queryFn: ({ signal }) => api.read<Session>(path, signal),
    refetchInterval: (query) => query.state.data?.state === "active" ? 5_000 : false,
  });
  const source = opening?.resolution?.selected_project_id;
  const currentOpening = session.isSuccess && source && session.data.project_ids.includes(source) && opening?.session_id === id ? opening : undefined;
  const syncID = currentOpening?.sync_plan_id;
  const summary = useQuery({
    queryKey: ["workspaces", actor.tenant_id, actor.user_id, "session", id, session.data?.version, session.data?.workspace_ids, review],
    queryFn: ({ signal }) => readPages<Workspace>(api, "/workspaces", { session_id: id }, signal),
    enabled: session.isSuccess && !!session.data.workspace_ids.length,
    gcTime: 0, retry: false,
    refetchInterval: session.data?.state === "active" ? 5_000 : false,
  });
  const states = summary.isSuccess ? new Map(summary.data.map((entry) => [entry.workspace_id, entry])) : undefined;
  const bindings = useQuery({
    queryKey: [...bindingKey, session.data?.project_ids], gcTime: 0, retry: false, refetchInterval: 5_000, queryFn: ({ signal }) => api.read<{ items: Binding[] }>(path + "/project-bindings", signal),
    enabled: session.isSuccess,
  });
  const sync = useQuery({
    queryKey: ["session-sync-plan", actor.tenant_id, id, syncID, actor.user_id, review], gcTime: 0, retry: false, refetchInterval: 5_000,
    queryFn: ({ signal }) => api.read<SyncPlan>(path + resource("sync-plans", syncID ?? ""), signal),
    enabled: session.data?.state === "active" && session.data.binding_version === currentOpening?.binding_version
      && currentOpening?.stage === "needs_sync" && !!syncID,
  });
  const [projectID, setProjectID] = useState("");
  const [role, setRole] = useState<Binding["role"]>("primary");
  async function publish(updated: Session) {
    queryClient.setQueryData(key, updated);
    await Promise.all([
      queryClient.invalidateQueries({ queryKey: ["sessions", actor.tenant_id] }),
      queryClient.invalidateQueries({ queryKey: bindingKey }),
    ]);
  }
  async function readLatestVersion(bindingVersion: boolean) {
    const latest = await api.read<Session>(path);
    queryClient.setQueryData(key, latest);
    await queryClient.invalidateQueries({ queryKey: bindingKey });
    return bindingVersion ? latest.binding_version : latest.version;
  }
  if (session.isError) return <ErrorPanel error={session.error} retry={() => void session.refetch()} />;
  return <div className="page">
    <Link to="/sessions" className="console-link w-fit">{t("全部会话", "All sessions")}</Link>
    <DataState query={session}>{(item) => {
      const writable = actor.role !== "viewer" && item.state !== "closed";
      const observedOpening = item.state === "active" && item.binding_version === currentOpening?.binding_version
        ? currentOpening : undefined;
      const sandboxID = item.state === "active" ? item.sandbox_id ?? observedOpening?.sandbox_id : undefined;
      const operationID = sandboxID === observedOpening?.sandbox_id ? observedOpening?.operation_id ?? "" : "";
      return <>
        <PageHeading title={t("会话详情", "Session details")} description={id} action={writable && <ActionDialog
          trigger={t("关闭会话", "Close session")} title={t("关闭会话", "Close session")}
          description={t("关闭后仍可访问已保存的工作副本和检查点。", "Saved workspaces and checkpoints stay available after closing.")}
          variant="outline" version={item.version} refreshVersion={() => readLatestVersion(false)}
          onSubmit={async (_, version) => publish(await api.write<Session>("POST", path + "/close", undefined, version))}
        />} />
        <Section title={t("恢复状态", "Resume status")} action={<Freshness at={session.dataUpdatedAt} stale={session.isError} />}>
          <Facts items={[
            [t("状态", "Status"), <State value={item.state} />],
            ...(observedOpening && !sandboxID ? [[t("准备阶段", "Preparation stage"), <State value={observedOpening.stage} />] as [string, React.ReactNode]] : []),
            [t("最近活动", "Last activity"), <time dateTime={item.last_activity_at}>{date(item.last_activity_at)}</time>],
            [t("工作副本", "Workspaces"), <SessionLinks collection="workspaces" ids={item.workspace_ids} states={states} />],
          ]} />
          {summary.isError && <ErrorPanel error={summary.error} retry={() => void summary.refetch()} />}
          {sandboxID && <SessionSandboxStatus sandboxID={sandboxID} operationID={operationID} />}
          {observedOpening?.required_action === "configure_provider" && <Link className="console-link mt-3 inline-block" to="/runtime-providers">
            {t("查看运行提供方配置", "Review runtime configuration")}
          </Link>}
          {observedOpening?.stage === "needs_sync" && syncID && <div className="mt-3">
            {sync.isError ? <ErrorPanel error={sync.error} retry={() => void sync.refetch()} /> : <DataState query={sync}>{(plan) => <p className="break-all">
              {plan.required_action === "connect_local_connector" ? t("请在源目录运行 Connector。", "Run the Connector in the source directory.") : t("请上传缺少的内容。", "Upload the missing content.")}
              {" "}<code>{plan.sync_plan_id}</code>
            </p>}</DataState>}
          </div>}
        </Section>
        <Section title={t("项目绑定", "Project bindings")} action={writable && <ActionDialog
          trigger={t("绑定项目", "Bind project")} title={t("保存项目绑定", "Save project binding")}
          description={t("主项目用于恢复会话。切换项目后仍可访问此前的工作副本。", "The primary project is used for session recovery. Previous workspaces remain available after switching.")}
          variant="outline" version={item.binding_version} refreshVersion={() => readLatestVersion(true)}
          fields={<>
            <Label htmlFor="binding-project">{t("会话项目", "Session project")}</Label>
            <select id="binding-project" value={projectID} onChange={(event) => setProjectID(event.target.value)} required>
              <option value="">{t("选择项目", "Select a project")}</option>
              {choices.isSuccess && choices.data.map((project) => <option key={project.project_id} value={project.project_id}>{project.name}</option>)}
            </select>
            <Label htmlFor="binding-role">{t("角色", "Role")}</Label>
            <select id="binding-role" value={role} onChange={(event) => setRole(event.target.value as Binding["role"])}>
              <option value="primary">{t("主项目", "Primary project")}</option>
              <option value="auxiliary">{t("辅助项目", "Auxiliary project")}</option>
            </select>
            {choices.error && <ErrorPanel error={choices.error} retry={() => void choices.refetch()} />}
          </>}
          onSubmit={async (_, version) => {
            await publish(await api.write<Session>("POST", path + "/project-bindings", {
              project_id: projectID, role, expected_binding_version: version,
            }));
            setProjectID("");
          }}
        />}>
          {bindings.isError ? <ErrorPanel error={bindings.error} retry={() => void bindings.refetch()} /> : <DataState query={bindings}>{(data) => {
            const items = data.items.filter((binding) => item.project_ids.includes(binding.project_id));
            return items.length === 0
            ? <Empty>{t("此会话没有可见项目。", "This session has no visible projects.")}</Empty>
            : <ul className="divide-y">{items.map((binding) => <li key={binding.binding_id} className="flex min-w-0 flex-wrap items-center justify-between gap-2 py-2">
              <div className="min-w-0">
                <Link className="console-link block break-all" to={resource("projects", binding.project_id)}>{names.get(binding.project_id) ?? binding.project_id}</Link>
                <span className="text-sm text-muted-foreground">{binding.role === "primary" ? t("主项目", "Primary project") : t("辅助项目", "Auxiliary project")}</span>
              </div>
              {writable && <ActionDialog trigger={t("解除绑定", "Unbind")} title={t("解除项目绑定", "Unbind project")}
                description={t("会话将解除此项目绑定，工作副本仍可访问。", "The session will drop this project binding. Workspaces stay available.")}
                variant="outline" version={item.binding_version} refreshVersion={() => readLatestVersion(true)}
                onSubmit={async (_, version) => publish(await api.write<Session>(
                  "DELETE", path + resource("project-bindings", binding.binding_id), undefined, version,
                ))}
              />}
            </li>)}</ul>;
          }}</DataState>}
        </Section>
        {writable && <Section title={t("打开工作副本", "Open a workspace")}>
          <OpenSessionForm key={item.project_ids[0] ?? "unbound"} initialProject={item.project_ids[0]} session={item} />
        </Section>}
        {writable && item.project_ids[0] && <Section title={t("创建并行任务", "Create a parallel task")}>
          <Suspense fallback={<div role="status">{t("正在加载任务表单", "Loading task form")}</div>}>
            <CreateAgentTask key={item.project_ids[0]} sessionID={id} projectID={item.project_ids[0]} />
          </Suspense>
        </Section>}
      </>;
    }}</DataState>
  </div>;
}

function SessionSandboxStatus({ sandboxID, operationID }: { sandboxID: string; operationID: string }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const path = resource("sandboxes", sandboxID);
  const operation = useOperation(operationID);
  const review = useMemo(() => newIdempotencyKey(), [api]);
  const sandbox = useQuery({
    queryKey: ["sandbox", actor.tenant_id, sandboxID, actor.user_id, review], gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<Sandbox>(path, signal),
    refetchInterval: 2_000,
  });
  const readiness = useQuery({
    queryKey: ["sandbox-readiness", actor.tenant_id, sandboxID, actor.user_id, review], gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<Readiness>(path + "/readiness", signal),
    refetchInterval: 2_000,
    enabled: sandbox.isSuccess,
  });
  if (sandbox.isError) return <ErrorPanel error={sandbox.error} retry={() => void sandbox.refetch()} />;
  if (readiness.isError) return <ErrorPanel error={readiness.error} retry={() => void readiness.refetch()} />;
  const receipt = operation.isSuccess ? operation.data : undefined;
  return <div className="mt-3 grid gap-3">
    <div className="flex flex-wrap gap-4">
      <Link className="console-link" to={path}>{t("查看沙箱", "View sandbox")}</Link>
      {operationID && <Link className="console-link" to={resource("operations", operationID)}>{t("查看操作", "View operation")}</Link>}
    </div>
    {operation.error && <ErrorPanel error={operation.error} retry={() => void operation.refetch()} />}
    {receipt?.error_message && <p role="alert" className="break-all text-destructive">{receipt.error_message}</p>}
    <DataState query={sandbox}>{(instance) => <DataState query={readiness}>{(record) => {
      const activeGuest = instance.state === "RUNNING" && record.desired_state === "RUNNING" &&
        Date.parse(instance.hard_expires_at) > Date.now();
      const ready = activeGuest && record.guest_agent_ready && record.build_verified && record.workspace_ready && record.tools_ready;
      let stage = activeGuest ? "not_ready" : instance.state;
      if (receipt?.error_code === "PLAN_STALE") stage = "needs_revalidation";
      else if (receipt?.state === "failed" || receipt?.state === "cancelled") stage = receipt.state;
      else if (watchOperation(receipt) || ["PENDING", "CREATING", "STARTING"].includes(instance.state)) stage = "starting_sandbox";
      else if (ready && (!operationID || receipt?.state === "succeeded")) stage = "ready";
      return <Facts items={[
        [t("准备阶段", "Preparation stage"), <State value={stage} />],
        [t("镜像", "Image"), <State value={activeGuest && record.build_verified ? "ready" : "not_ready"} />],
        [t("Guest Agent", "Guest Agent"), <State value={activeGuest && record.guest_agent_ready ? "ready" : "not_ready"} />],
        [t("工作副本", "Workspace"), <State value={activeGuest && record.workspace_ready ? "ready" : "not_ready"} />],
        [t("工具链", "Toolchain"), <State value={activeGuest && record.tools_ready ? "ready" : "not_ready"} />],
      ]} />;
    }}</DataState>}</DataState>
  </div>;
}
