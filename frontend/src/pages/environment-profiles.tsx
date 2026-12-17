import { Choice, ChoiceItem } from "@/components/choice";
import { useId, useState, type ReactNode } from "react";
import { Link, useNavigate, useParams, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { queryPath, resource, type Page, type RuntimeProvider } from "@/lib/api";
import { readPages, type CatalogImage, type Profile, type ProfileSpec, type Requirement } from "@/lib/environments";
import { useApi, usePreferences } from "@/lib/context";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";

const defaultSpec: ProfileSpec = { selection: { mode: "capability_match" }, runtime_instance_ids: [], tool_requirements: [], platform: { os: "linux", architecture: "amd64" },
  required_capabilities: [], secret_refs: [], resource_limits: { vcpu: 1, memory_mb: 512 }, working_directory: ".",
  package_install_policy: "allow_declared", fallback_policy: "none" };

export function Field({ label, children }: { label: string; children: ReactNode }) {
  return <label className="grid min-w-0 content-start gap-1.5"><span className="text-sm font-medium">{label}</span>{children}</label>;
}

export function EnvironmentProfiles() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [state, setState] = useState("active");
  const query = useQuery({ queryKey: ["profiles", actor.tenant_id, state],
    queryFn: ({ signal }) => readPages<Profile>(api, "/environment-profiles", { state }, signal) });
  return <div className="page">
    <PageHeading title={t("环境配置", "Environment profiles")} description={t("保存镜像选择、运行资源和工具要求。", "Save image selection, compute limits, and tool requirements.")}
      action={<>
        <Freshness at={query.dataUpdatedAt} stale={query.isError} />
        {actor.role !== "viewer" && <ProfileEditor />}
      </>} />
    <section className="min-w-0" aria-label={t("配置列表", "Profiles")}>
      <div className="page-tools mb-3"><Field label={t("配置状态", "Profile status")}><Choice value={state} onValueChange={(choice) => setState(choice)}>
        <ChoiceItem value="active">{t("可用", "Active")}</ChoiceItem><ChoiceItem value="archived">{t("已归档", "Archived")}</ChoiceItem><ChoiceItem value="">{t("全部", "All")}</ChoiceItem>
      </Choice></Field></div>
      <DataState query={query}>{(profiles) => profiles.length ? <ul tabIndex={0} className="record-list divide-y rounded-md border">
        {profiles.map((profile) => <li key={profile.profile_id} className="justify-between">
          <div className="flex items-baseline gap-3"><Link className="console-link font-medium break-all" to={resource("environment-profiles", profile.profile_id)}>{profile.name}</Link>
            <p className="text-xs break-all text-muted-foreground">{t(`修订 ${profile.revision_number}`, `Revision ${profile.revision_number}`)} · {profile.spec.selection.mode}</p></div>
          <State value={profile.state} />
        </li>)}
      </ul> : <Empty>{t("没有可见的环境配置。", "No environment profiles are visible.")}</Empty>}</DataState>
    </section>
  </div>;
}

export function EnvironmentProfileDetail() {
  const { id = "" } = useParams();
  const [params] = useSearchParams();
  const revision = params.get("revision") ?? "";
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const client = useQueryClient();
  const path = resource("environment-profiles", id);
  const query = useQuery({ queryKey: ["profile", actor.tenant_id, id, revision],
    queryFn: ({ signal }) => api.read<Profile>(queryPath(path, { profile_revision_id: revision }), signal) });
  const latest = useQuery({ queryKey: ["profile", actor.tenant_id, id, ""], enabled: !!revision, queryFn: ({ signal }) => api.read<Profile>(path, signal) });
  return <div className="page">
    <Link className="console-link w-fit" to="/environment-profiles">{t("全部环境配置", "All environment profiles")}</Link>
    <DataState query={query}>{(profile) => <>
      <PageHeading title={profile.name} description={profile.description} action={actor.role !== "viewer" && <>
        {profile.state === "active" && !revision && <ProfileEditor key={profile.profile_revision_id} initial={profile} edit />}
        <ProfileEditor key={`copy-${profile.profile_revision_id}`} initial={profile} />
        {profile.state === "active" && !revision && <ActionDialog trigger={t("归档配置", "Archive profile")}
          title={t("归档环境配置", "Archive environment profile")} description={t("新绑定不再使用该配置。历史修订仍可查看。", "New bindings can no longer use this profile. Saved revisions remain readable.")}
          variant="outline" version={profile.version} refreshVersion={async () => (await query.refetch({ throwOnError: true })).data!.version}
          onSubmit={async (_, version) => {
            await api.write("POST", path + "/archive", undefined, version);
            await client.invalidateQueries({ queryKey: ["profiles", actor.tenant_id] });
            await query.refetch();
          }} />}
      </>} />
      <Section title={t("固定配置", "Saved profile")} action={<State value={profile.state} />}>
        <Facts items={[[t("修订", "Revision"), <code className="break-all text-xs">{profile.profile_revision_id}</code>],
          [t("修订号", "Revision number"), profile.revision_number], [t("保存时间", "Saved"), date(profile.created_at)],
          [t("镜像选择", "Image selection"), profile.spec.selection.mode === "pinned_template" ? <Link className="console-link break-all" to={resource("image-catalog", profile.spec.selection.template_revision_id)}>{profile.spec.selection.template_revision_id}</Link> : t("匹配能力", "Match capabilities")],
          [t("计算资源", "Compute"), `${profile.spec.resource_limits.vcpu} vCPU / ${profile.spec.resource_limits.memory_mb} MiB`],
          [t("摘要", "SHA-256"), <code className="break-all text-xs">{profile.spec_sha256}</code>]]} />
        <p className="mt-3 text-muted-foreground">{profile.spec.tool_requirements.map((item) => `${item.name} ${item.version_constraint}`).join(" · ") || t("未指定工具版本要求", "No tool version requirements")}</p>
        {revision && latest.data && latest.data.profile_revision_id !== profile.profile_revision_id && <div className="mt-4 border-t pt-3">
          <Link className="console-link" to={path}>{t("查看当前修订", "View current revision")}</Link>
          <Facts items={[[t("历史工具要求", "Saved tool requirements"), profile.spec.tool_requirements.map((item) => `${item.name} ${item.version_constraint}`).join(" · ") || "—"],
            [t("当前工具要求", "Current tool requirements"), latest.data.spec.tool_requirements.map((item) => `${item.name} ${item.version_constraint}`).join(" · ") || "—"]]} />
        </div>}
      </Section>
    </>}</DataState>
  </div>;
}

function ProfileEditor({ initial, edit = false }: { initial?: Profile; edit?: boolean }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const navigate = useNavigate();
  const client = useQueryClient();
  const [spec, setSpec] = useState(initial?.spec ?? defaultSpec);
  const [description, setDescription] = useState(initial?.description ?? "");
  const [runtimeIDs, setRuntimeIDs] = useState(spec.runtime_instance_ids.join(", "));
  const providers = useQuery({ queryKey: ["runtime-providers", actor.tenant_id],
    queryFn: ({ signal }) => api.read<Page<RuntimeProvider>>("/runtime-providers", signal) });
  const imageQuery = useQuery({ queryKey: ["image-catalog", actor.tenant_id, "enabled"],
    queryFn: ({ signal }) => readPages<CatalogImage>(api, "/image-catalog", { catalog_status: "enabled" }, signal) });
  const title = edit ? t("创建配置修订", "Create profile revision") : initial ? t("复制为新配置", "Copy as new profile") : t("新建环境配置", "New environment profile");
  const path = initial && edit ? resource("environment-profiles", initial.profile_id) : "/environment-profiles";
  const template = spec.selection.mode === "pinned_template" ? spec.selection.template_revision_id : "";
  const selectedAvailable = !template || imageQuery.data?.some((image) => image.current_template_revision_id === template);
  const baseID = useId();
  function changeTool(index: number, input: Partial<Requirement>) {
    setSpec({ ...spec, tool_requirements: spec.tool_requirements.map((item, position) => position === index ? { ...item, ...input } : item) });
  }
  return <ActionDialog title={title} trigger={title} variant={initial ? "outline" : "default"}
    description={t("保存项目可绑定的固定配置修订。", "Save a profile revision that projects can bind to.")}
    name={{ label: t("配置名称", "Profile name"), initial: initial && !edit ? `${initial.name} ${t("副本", "copy")}` : initial?.name }}
    version={edit ? initial?.version : undefined} refreshVersion={edit ? async () => (await api.read<Profile>(path)).version : undefined}
    fields={<>
      <Field label={t("描述", "Description")}><Input value={description} onChange={(event) => setDescription(event.target.value)} maxLength={4096} /></Field>
      <Field label={t("镜像修订", "Image revision")}><Choice value={template} onValueChange={(choice) => setSpec({ ...spec, selection: choice
        ? { mode: "pinned_template", template_revision_id: choice } : { mode: "capability_match" } })}>
        <ChoiceItem value="">{t("按实测能力匹配", "Match observed capabilities")}</ChoiceItem>
        {template && !selectedAvailable && <ChoiceItem value={template}>{template}</ChoiceItem>}
        {imageQuery.data?.map((image) => <ChoiceItem value={image.current_template_revision_id} key={image.image_id}>{image.name} / {image.current_template_revision_id}</ChoiceItem>)}
      </Choice></Field>
      {imageQuery.isError && <p className="text-sm text-destructive">{t("未能读取镜像目录。", "The image catalog could not be read.")}</p>}
      <Field label={t("允许的运行实例 ID（逗号分隔）", "Allowed runtime instance IDs (comma separated)")}>
        <Input value={runtimeIDs} onChange={(event) => setRuntimeIDs(event.target.value)} required />
      </Field>
      {providers.data?.items.length ? <div className="flex flex-wrap gap-2">{providers.data.items.map((provider) => <Button key={provider.runtime_instance_id}
        type="button" size="sm" variant="outline" onClick={() => setRuntimeIDs([...new Set([...runtimeIDs.split(",").map((id) => id.trim()).filter(Boolean), provider.runtime_instance_id])].join(", "))}>
        {provider.runtime_instance_id}
      </Button>)}</div> : <p className="text-sm text-muted-foreground">{t("当前没有可见运行实例。可保存已知的实例 ID，执行前仍会复核。", "No runtime instances are visible. You can save known IDs for verification before execution.")}</p>}
      <div className="grid gap-3 sm:grid-cols-2">
        <Field label={t("操作系统", "Operating system")}><Input value={spec.platform?.os ?? "linux"} onChange={(event) => setSpec({ ...spec,
          platform: { ...spec.platform, os: event.target.value, architecture: spec.platform?.architecture ?? "amd64" } })} required /></Field>
        <Field label={t("架构", "Architecture")}><Choice value={spec.platform?.architecture ?? "amd64"} onValueChange={(choice) => setSpec({ ...spec,
          platform: { ...spec.platform, os: spec.platform?.os ?? "linux", architecture: choice } })}>
          <ChoiceItem>amd64</ChoiceItem><ChoiceItem>arm64</ChoiceItem>
        </Choice></Field>
        <Field label="vCPU"><Input type="number" min={1} max={8} required value={spec.resource_limits.vcpu} onChange={(event) => setSpec({ ...spec, resource_limits: { ...spec.resource_limits, vcpu: Number(event.target.value) } })} /></Field>
        <Field label={t("内存（MiB）", "Memory (MiB)")}><Input type="number" min={128} max={16384} required value={spec.resource_limits.memory_mb} onChange={(event) => setSpec({ ...spec, resource_limits: { ...spec.resource_limits, memory_mb: Number(event.target.value) } })} /></Field>
      </div>
      {spec.tool_requirements.map((item, index) => <div className="grid items-end gap-2 sm:grid-cols-2" key={`${baseID}-${index}`}>
        <Field label={t("工具名称", "Tool name")}><Input required maxLength={64} value={item.name} onChange={(event) => changeTool(index, { name: event.target.value })} /></Field>
        <Field label={t("版本要求", "Version requirement")}><Input required maxLength={128} value={item.version_constraint} onChange={(event) => changeTool(index, { version_constraint: event.target.value })} /></Field>
        <Field label={t("用途", "Purpose")}><Choice value={item.purpose} onValueChange={(choice) => changeTool(index, { purpose: choice })}>
          {["runtime", "compiler", "package_manager", "debugger", "test_runner", "browser", "system_library", "utility"].map((purpose) => <ChoiceItem key={purpose}>{purpose}</ChoiceItem>)}
        </Choice></Field>
        <Button type="button" variant="outline" onClick={() => setSpec({ ...spec, tool_requirements: spec.tool_requirements.filter((_, position) => position !== index) })}>{t("移除要求", "Remove requirement")}</Button>
      </div>)}
      <Button type="button" variant="outline" className="w-fit" onClick={() => setSpec({ ...spec, tool_requirements: [...spec.tool_requirements,
        { name: "", version_constraint: "", purpose: "runtime", required: true }] })}>{t("添加工具要求", "Add tool requirement")}</Button>
    </>}
    onSubmit={async (name, version) => {
      const saved = await api.write<Profile>(edit ? "PATCH" : "POST", path, { name, description, spec: { ...spec, runtime_instance_ids: runtimeIDs.split(",").map((id) => id.trim()).filter(Boolean) } }, version);
      client.setQueryData(["profile", actor.tenant_id, saved.profile_id, ""], saved);
      await client.invalidateQueries({ queryKey: ["profiles", actor.tenant_id] });
      navigate(resource("environment-profiles", saved.profile_id));
    }} />;
}
