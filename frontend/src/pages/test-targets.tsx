import type { ManagedProject } from "@/components/project-access";
import { useState } from "react";
import { useParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { queryPath, resource } from "@/lib/api";
import { readPages } from "@/lib/environments";
import type { TargetSpec, TestTarget } from "@/lib/test-runs";
import { useApi, usePreferences } from "@/lib/context";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Facts, PageHeading, Section, State } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Field } from "./environment-profiles";
import { ProjectCollection } from "@/components/project-navigation";

export function ProjectTestTargets() {
  const { id = "" } = useParams();
  return <ProjectCollection projectID={id}>{(project) => <Targets key={id} project={project} />}</ProjectCollection>;
}

function Targets({ project }: { project: ManagedProject }) {
  const { actor, api } = useApi();
  const { t } = usePreferences();
  const client = useQueryClient();
  const [state, setState] = useState("active");
  const projectID = project.project_id;
  const key = ["test-targets", actor.tenant_id, projectID];
  const visible = useQuery({ queryKey: [...key, state], queryFn: ({ signal }) => readPages<TestTarget>(api, "/test-targets", { project_id: projectID, state }, signal) });
  const canEdit = project.can_write;
  return <>
    <PageHeading title={t("测试目标", "Test targets")} description={t("保存目标地址、允许的来源与网络策略。", "Save target addresses, allowed origins, and network policies.")}
      action={canEdit && <TargetEditor projectID={projectID} />} />
    <Section title={t("项目目标", "Project targets")}>
      <div className="mb-3 w-fit"><Field label={t("目标状态", "Target status")}><select value={state} onChange={(event) => setState(event.target.value)}>
        <option value="active">{t("可用", "Active")}</option><option value="archived">{t("已归档", "Archived")}</option>
      </select></Field></div>
      <DataState query={visible}>{(items) => items.length ? <ul className="divide-y rounded-md border">{items.map((target) =>
        <li key={target.target_id} className="min-w-0 px-4 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="min-w-0 font-medium break-all">{target.name}</h3>
            <div className="flex flex-wrap items-center gap-2"><State value={target.verification_state} />
              {canEdit && target.state === "active" && <><TargetEditor key={target.version} projectID={projectID} target={target} />
                <ActionDialog trigger={t("归档目标", "Archive target")} title={t("归档测试目标", "Archive test target")}
                  description={t("已有运行继续显示其固定目标版本。", "Existing runs keep their pinned target revision.")} variant="outline" version={target.version}
                  refreshVersion={async () => (await api.read<TestTarget>(queryPath(resource("test-targets", target.target_id), { project_id: projectID }))).version}
                  onSubmit={async (_, version) => {
                    await api.write("POST", resource("test-targets", target.target_id) + "/archive", { project_id: projectID }, version);
                    await client.invalidateQueries({ queryKey: key });
                  }} /></>}
            </div>
          </div>
          <div className="mt-3"><Facts items={[[t("目标类型", "Target type"), target.spec.kind === "sandbox_service" ? t("沙箱服务", "Sandbox service") : t("外部 URL", "External URL")],
            [t("目标版本", "Target version"), target.version], [t("网络策略 ID", "Network policy ID"), <code className="break-all">{target.spec.network_policy_id}</code>],
            [t("允许的来源", "Allowed origins"), <span className="break-all">{target.spec.allowed_origins.join(", ")}</span>],
            [t("健康检查", "Health check"), target.spec.health_path ?? "—"],
            [t("目标地址或组件", "URL or component"), <span className="break-all">{target.spec.base_url ?? target.spec.service_component_key}</span>]]} /></div>
        </li>)}</ul> : <Empty>{t("没有符合条件的测试目标。", "No test targets match this status.")}</Empty>}</DataState>
    </Section>
  </>;
}

function TargetEditor({ projectID, target }: { projectID: string; target?: TestTarget }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const client = useQueryClient();
  const old = target?.spec;
  const [kind, setKind] = useState<TargetSpec["kind"]>(old?.kind ?? "sandbox_service");
  const [origin, setOrigin] = useState(old?.allowed_origins.join("\n") ?? "");
  const [policy, setPolicy] = useState(old?.network_policy_id ?? "");
  const [component, setComponent] = useState(old?.service_component_key ?? "runner");
  const [url, setURL] = useState(old?.base_url ?? "");
  const [proof, setProof] = useState(old?.ownership_proof_ref ?? "");
  const [refs, setRefs] = useState(old?.credential_secret_refs.join(", ") ?? "");
  const [health, setHealth] = useState(old?.health_path ?? "");
  const title = target ? t("保存目标新版本", "Save new target revision") : t("新建测试目标", "New test target");
  const path = target ? resource("test-targets", target.target_id) : "/test-targets";
  return <ActionDialog title={title} trigger={title} description={t("凭证字段只接受已登记的引用。", "Credential fields accept registered references.")}
    name={{ label: t("目标名称", "Target name"), initial: target?.name }} variant={target ? "outline" : "default"} version={target?.version}
    refreshVersion={target ? async () => (await api.read<TestTarget>(queryPath(path, { project_id: projectID }))).version : undefined}
    fields={<>
      <Field label={t("目标类型", "Target type")}><select value={kind} onChange={(event) => setKind(event.target.value as TargetSpec["kind"])}>
        <option value="sandbox_service">{t("沙箱服务", "Sandbox service")}</option><option value="external_url">{t("外部 URL", "External URL")}</option>
      </select></Field>
      {kind === "external_url" ? <>
        <Field label={t("目标 URL", "Target URL")}><Input type="url" value={url} onChange={(event) => setURL(event.target.value)} required /></Field>
        <Field label={t("所有权证明引用", "Ownership proof reference")}><Input value={proof} onChange={(event) => setProof(event.target.value)} maxLength={128} required /></Field>
      </> : <Field label={t("服务组件键", "Service component key")}><Input value={component} onChange={(event) => setComponent(event.target.value)} maxLength={128} required /></Field>}
      <Field label={t("允许的来源（每行一个）", "Allowed origins (one per line)")}>
        <textarea className="rounded-md border bg-background p-2" rows={2} value={origin} onChange={(event) => setOrigin(event.target.value)} required /></Field>
      <Field label={t("网络策略 ID", "Network policy ID")}><Input value={policy} onChange={(event) => setPolicy(event.target.value)} maxLength={128} required /></Field>
      <Field label={t("健康检查路径", "Health check path")}><Input value={health} onChange={(event) => setHealth(event.target.value)} maxLength={2048} /></Field>
      <Field label={t("凭证引用（逗号分隔）", "Credential references (comma separated)")}><Input value={refs} onChange={(event) => setRefs(event.target.value)} /></Field>
    </>}
    onSubmit={async (name, version) => {
      const spec: TargetSpec = { kind, network_policy_id: policy.trim(), allowed_origins: origin.split(/\r?\n/).map((entry) => entry.trim()).filter(Boolean),
        credential_secret_refs: refs.split(",").map((entry) => entry.trim()).filter(Boolean), ...(health.trim() ? { health_path: health.trim() } : {}),
        ...(kind === "external_url" ? { base_url: url.trim(), ownership_proof_ref: proof.trim() } : { service_component_key: component.trim() }) };
      await api.write(target ? "PATCH" : "POST", path, { project_id: projectID, name, spec }, version);
      await client.invalidateQueries({ queryKey: ["test-targets", actor.tenant_id, projectID] });
    }} />;
}
