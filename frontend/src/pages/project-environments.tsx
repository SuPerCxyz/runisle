import { Choice, ChoiceItem } from "@/components/choice";
import type { ManagedProject } from "@/components/project-access";
import { useState } from "react";
import { Link, useParams, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { queryPath, resource } from "@/lib/api";
import { environmentRoles, readPages, taskKinds, type Binding, type Bindings, type EnvironmentContext, type EnvironmentPlan, type EnvironmentRole,
  type HistoryEvent, type Profile, type Resolution, type Scope, type TaskKind } from "@/lib/environments";
import { useApi, usePreferences } from "@/lib/context";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Facts, Freshness, PageHeading, State } from "@/components/page";
import { Pager } from "@/components/data-table";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ProjectCollection } from "@/components/project-navigation";
import { Field } from "./environment-profiles";


function scopeText(scope: Scope) {
  return scope.kind === "project" ? "project" : scope.kind === "source" ? scope.source_id : `${scope.source_id} / ${scope.path}`;
}

export function ProjectEnvironments() {
  const { id = "" } = useParams();
  return <ProjectCollection projectID={id}>{(project) => <EnvironmentBindings key={id} project={project} />}</ProjectCollection>;
}

export function ProjectEnvironmentHistory() {
  const { id = "" } = useParams();
  return <ProjectCollection projectID={id}>{(project) => <EnvironmentHistory key={id} project={project} />}</ProjectCollection>;
}

function EnvironmentBindings({ project }: { project: ManagedProject }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const client = useQueryClient();
  const path = resource("projects", project.project_id) + "/environment-bindings";
  const enabled = project.can_write;
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const items = useQuery({ queryKey: ["bindings", actor.tenant_id, project.project_id, cursor],
    queryFn: ({ signal }) => api.read<Bindings>(queryPath(path, { cursor, limit: 30 }), signal) });
  const profiles = useQuery({ queryKey: ["profiles", actor.tenant_id, "all"],
    queryFn: ({ signal }) => readPages<Profile>(api, "/environment-profiles", {}, signal) });
  const profileNames = new Map(profiles.data?.map((profile) => [profile.profile_id, profile.name]));
  return <>
    <PageHeading title={t("项目环境配置", "Project environments")} description={t("按任务和角色选择已保存的环境。", "Select a saved environment by task and role.")}
      action={<>
        <Freshness at={items.dataUpdatedAt} stale={items.isError} />
        {items.data && enabled && <BindingEditor project={project} version={items.data.bindings_version}
          profiles={(profiles.data ?? []).filter((item) => item.state === "active")} />}
      </>} />
    <section className="min-w-0" aria-label={t("任务绑定", "Task bindings")}>
      <DataState query={items}>{(page) => <>
        {page.items.length ? <ul tabIndex={0} className="record-list divide-y rounded-md border">{page.items.map((entry) => <li key={entry.binding_id} className="justify-between">
          <div className="flex w-full items-center justify-between gap-3">
            <div className="flex items-baseline gap-4"><Link className="console-link font-medium break-all" to={queryPath(resource("environment-profiles", entry.profile_id), { revision: entry.profile_revision_id })}>
              {profileNames.get(entry.profile_id) ?? entry.profile_id}</Link>
              <p className="mt-1 break-words text-muted-foreground">{entry.task_kind} · {entry.role} · {scopeText(entry.scope)}{entry.target_id ? ` · ${entry.target_id}` : ""}</p>
              <p className="mt-1 break-all text-xs text-muted-foreground">{entry.policy.selection} · {date(entry.created_at)} · {entry.profile_revision_id}</p></div>
            {enabled && <ActionDialog trigger={t("解除绑定", "Remove binding")} title={t("解除环境绑定", "Remove environment binding")}
              variant="outline" description={t("后续任务会重新选择环境。已有运行记录保留。", "Future tasks will resolve their environment again. Existing runs remain recorded.")}
              version={entry.version} onSubmit={async (_, version) => {
                await api.write<Binding>("DELETE", path + "/" + encodeURIComponent(entry.binding_id), undefined, version);
                await client.invalidateQueries({ queryKey: ["bindings", actor.tenant_id, project.project_id] });
              }} />}
          </div>
        </li>)}</ul> : <Empty>{t("这个项目还没有环境绑定。", "This project has no environment bindings yet.")}</Empty>}
        <Pager page={cursors.length + 1} next={page.next_cursor} onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
      </>}</DataState>
    </section>
  </>;
}

function BindingEditor({ project, profiles, version }: { project: ManagedProject; profiles: Profile[]; version: number }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const client = useQueryClient();
  const projectPath = resource("projects", project.project_id);
  const path = projectPath + "/environment-bindings";
  const [profileID, setProfile] = useState("");
  const [task, setTask] = useState<TaskKind>("develop");
  const [role, setRole] = useState<EnvironmentRole>("workspace");
  const [policy, setPolicy] = useState<"pinned_revision" | "follow_latest_compatible">("pinned_revision");
  return <div className="flex flex-wrap gap-2">
    <Link className="console-link content-center" to="/environment-profiles">{t("管理配置", "Manage profiles")}</Link>
    <ActionDialog title={t("绑定环境配置", "Bind environment profile")} trigger={t("绑定配置", "Bind profile")}
      description={t("为指定任务保存一个配置修订。", "Save a profile revision for this task context.")} disabled={!profiles.length}
      version={version} refreshVersion={async () => (await api.read<Bindings>(path)).bindings_version}
      fields={<>
        <Field label={t("环境配置修订", "Environment profile revision")}><Choice required value={profileID} onValueChange={(choice) => setProfile(choice)}>
          <ChoiceItem value="">{t("选择配置修订", "Choose a profile revision")}</ChoiceItem>
          {profiles.map((profile) => <ChoiceItem value={profile.profile_id} key={profile.profile_id}>{profile.name} / {profile.revision_number}</ChoiceItem>)}
        </Choice></Field>
        <div className="grid gap-3 sm:grid-cols-2">
          <Field label={t("任务类型", "Task type")}><Choice value={task} onValueChange={(choice) => { setTask(choice as TaskKind); }}>
            {taskKinds.map((value) => <ChoiceItem key={value}>{value}</ChoiceItem>)}
          </Choice></Field>
          <Field label={t("组件角色", "Component role")}><Choice value={role} onValueChange={(choice) => setRole(choice as EnvironmentRole)}>
            {environmentRoles.map((value) => <ChoiceItem key={value}>{value}</ChoiceItem>)}
          </Choice></Field>
          <Field label={t("更新策略", "Update policy")}><Choice value={policy} onValueChange={(choice) => setPolicy(choice as typeof policy)}>
            <ChoiceItem value="pinned_revision">{t("固定修订", "Pin revision")}</ChoiceItem><ChoiceItem value="follow_latest_compatible">{t("跟随兼容修订", "Follow latest compatible")}</ChoiceItem>
          </Choice></Field>
        </div>
      </>}
      onSubmit={async (_, expected) => {
        const profile = profiles.find((item) => item.profile_id === profileID);
        if (!profile) throw new Error("Select a profile.");
        const scope: Scope = { kind: "project" };
        await api.write("POST", path, { scope, task_kind: task, role, profile_id: profile.profile_id,
          profile_revision_id: profile.profile_revision_id, policy: { selection: policy, fallback: "none", revalidate_on_dependency_change: true } }, expected);
        await client.invalidateQueries({ queryKey: ["bindings", actor.tenant_id, project.project_id] });
      }} />
  </div>;
}

function EnvironmentHistory({ project }: { project: ManagedProject }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [params, setParams] = useSearchParams();
  const task = params.get("task") ?? "";
  const [outcome, setOutcome] = useState("");
  const [profile, setProfile] = useState("");
  const [build, setBuild] = useState("");
  const [scope, setScope] = useState("");
  const [selected, setSelected] = useState<HistoryEvent>();
  const path = resource("projects", project.project_id) + "/environment-history";
  const query = useQuery({ queryKey: ["environment-history", actor.tenant_id, project.project_id, task],
    queryFn: ({ signal }) => readPages<HistoryEvent>(api, path, { task_kind: task }, signal) });
  const plan = useQuery({ queryKey: ["environment-plan", actor.tenant_id, selected?.desired_plan_id], enabled: !!selected,
    queryFn: ({ signal }) => api.read<EnvironmentPlan>(resource("environments/plans", selected?.desired_plan_id ?? ""), signal) });
  const [resolved, setResolved] = useState<Resolution>();
  return <section className="grid min-w-0 gap-4" aria-label={t("环境使用历史", "Environment history")}>
    <PageHeading title={t("项目环境历史", "Project environment history")} action={<Freshness at={query.dataUpdatedAt} stale={query.isError} />} />
    <div className="page-tools items-end [&>div]:w-full sm:[&>div]:w-44">
      <Field label={t("历史任务", "History task")}><Choice value={task} onValueChange={(choice) => setParams(choice ? { task: choice } : {})}>
        <ChoiceItem value="">{t("全部任务", "All tasks")}</ChoiceItem>{taskKinds.map((kind) => <ChoiceItem key={kind}>{kind}</ChoiceItem>)}
      </Choice></Field>
      <Field label={t("结果", "Outcome")}><Choice value={outcome} onValueChange={(choice) => setOutcome(choice)}>
        <ChoiceItem value="">{t("全部结果", "All outcomes")}</ChoiceItem>{[...new Set(query.data?.map((event) => event.outcome))].map((value) => <ChoiceItem key={value}>{value}</ChoiceItem>)}
      </Choice></Field>
      <Field label={t("范围", "Scope")}><Input type="search" value={scope} onChange={(event) => setScope(event.target.value)} /></Field>
      <Field label={t("绑定 ID", "Binding ID")}><Input type="search" value={profile} onChange={(event) => setProfile(event.target.value)} /></Field>
      <Field label={t("实测镜像", "Observed build")}><Input type="search" value={build} onChange={(event) => setBuild(event.target.value)} /></Field>
    </div>
    <DataState query={query}>{(items) => {
      const filtered = items.filter((entry) => (!outcome || entry.outcome === outcome) && (!scope || scopeText(entry.environment_context.scope).includes(scope)) &&
        (!profile || entry.binding_id?.includes(profile)) && (!build || entry.observed_template_revision_id?.includes(build)));
      return filtered.length ? <ul tabIndex={0} className="record-list divide-y rounded-md border">{filtered.map((entry) => <li key={entry.history_id} className="justify-between">
        <div className="flex items-baseline gap-4"><Button type="button" variant="link" className="h-auto p-0 text-left" aria-expanded={entry.history_id === selected?.history_id}
          onClick={() => { setSelected(entry.history_id === selected?.history_id ? undefined : entry); setResolved(undefined); }}>{entry.environment_context.task_kind} / {entry.environment_context.role}</Button>
          <p className="text-xs text-muted-foreground">{date(entry.recorded_at)}</p></div><State value={entry.outcome} />
      </li>)}</ul> : <Empty>{t("没有符合条件的环境历史。", "No environment history matches these filters.")}</Empty>;
    }}</DataState>
    {selected && <div className="mt-4 rounded-md border p-3" aria-label={t("历史详情", "History details")}>
      <DataState query={plan}>{(requested) => <>
        <Facts items={[[t("计划镜像", "Requested image"), requested.template_revision_id], [t("实测镜像", "Observed image"), selected.observed_template_revision_id ?? "—"],
          [t("计划配置修订", "Requested profile revision"), requested.profile_revision_id ?? "—"],
          [t("本次选中工具", "Selected tools"), requested.selected_tools.map((tool) => `${tool.name} ${tool.version}`).join(" · ") || "—"],
          [t("实测工具", "Observed tools"), selected.observed_tools.map((tool) => `${tool.name} ${tool.version}`).join(" · ") || "—"],
          [t("依赖指纹", "Dependency fingerprint"), <code className="break-all text-xs">{selected.dependency_fingerprint}</code>]]} />
        {project.can_write && project.project_revision_manifest_id && <div className="mt-3"><ActionDialog
          title={t("按历史配置重新解析", "Resolve from history")} trigger={t("重新解析环境", "Resolve environment")}
          variant="outline" description={t("使用项目当前版本复核环境要求。", "Revalidate the environment against the current project revision.")}
          onSubmit={async () => {
            const intent: EnvironmentContext = selected.environment_context;
            const response = await api.write<Resolution>("POST", "/environments/resolve", { project_id: project.project_id,
              project_revision_manifest_id: project.project_revision_manifest_id, environment_context: intent,
              ...(requested.profile_id && requested.profile_revision_id ? { environment_request: { mode: "profile", profile_id: requested.profile_id,
                profile_revision_id: requested.profile_revision_id } } : {}) });
            setResolved(response);
          }} /></div>}
        {resolved && <div className="mt-3" role="status"><State value={resolved.environment_resolution.status} />
          <p>{resolved.environment_resolution.reasons.join(" ")}</p>{resolved.plan && <code className="break-all">{resolved.plan.plan_id}</code>}
        </div>}
      </>}</DataState>
      <Button variant="ghost" size="sm" onClick={() => setSelected(undefined)}>{t("关闭历史详情", "Close history details")}</Button>
    </div>}
  </section>;
}
