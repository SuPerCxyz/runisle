import { useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ActionDialog } from "@/components/action-dialog";
import { Choice, ChoiceItem } from "@/components/choice";
import { DataState, ErrorPanel, Section } from "@/components/page";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { useApi, usePreferences } from "@/lib/context";
import { resource, type Project } from "@/lib/api";
import { readPages } from "@/lib/environments";
import { OUTBOUND_OFFLINE_ID, OUTBOUND_PUBLIC_ID, rules, type ProjectPolicy } from "./model";
import { PolicySummary } from "./outbound";
import {
  invalidateOutboundPolicyCaches, mergeOutboundPolicies, OutboundPolicySelect,
  outboundPolicyDisplayName, useOutboundPolicies,
} from "./outbound-policies";

export function useProjectPolicy(project: string) {
  const { actor, api } = useApi();
  const path = resource("projects", project) + "/outbound";
  const key = ["project-outbound", actor.tenant_id, actor.user_id, project];
  const query = useQuery({
    queryKey: key, queryFn: ({ signal }) => api.read<ProjectPolicy>(path, signal),
    enabled: !!project, retry: false, gcTime: 0, refetchInterval: 10_000,
  });
  return { path, key, query };
}

export function ProjectNetwork() {
  const { actor, api } = useApi();
  const { t } = usePreferences();
  const [project, select] = useState("");
  const projects = useQuery({
    queryKey: ["projects", actor.tenant_id, actor.user_id, "network"],
    queryFn: ({ signal }) => readPages<Project>(api, "/projects", { state: "active" }, signal),
    enabled: actor.role === "admin", retry: false,
  });
  if (actor.role !== "admin") return null;
  return <Section title={t("项目网络授权", "Project network grants")}
    action={<Link className="console-link" to="/audit">{t("查看审计日志", "View audit log")}</Link>}>
    {projects.isError ? <ErrorPanel error={projects.error} /> : <DataState query={projects}>{items =>
      <div className="grid min-w-0 gap-3">
        <Choice aria-label={t("授权项目", "Project to configure")} value={project} onValueChange={select}>
          <ChoiceItem value="">{t("选择活动项目", "Select an active project")}</ChoiceItem>
          {items.map(p => <ChoiceItem key={p.project_id} value={p.project_id}>{p.name}</ChoiceItem>)}
        </Choice>
        {project && items.some(p => p.project_id === project) && <ManageProject key={project} project={project} />}
      </div>}</DataState>}
  </Section>;
}

function ManageProject({ project }: { project: string }) {
  const { query } = useProjectPolicy(project);
  return query.isError ? <ErrorPanel error={query.error} retry={() => void query.refetch()} /> :
    <DataState query={query}>{value => <GrantActions project={project} value={value} />}</DataState>;
}

function GrantActions({ project, value }: { project: string; value: ProjectPolicy }) {
  const { t } = usePreferences();
  const { api, actor } = useApi();
  const cache = useQueryClient();
  const policiesQuery = useOutboundPolicies(actor.role !== "viewer");
  const allPolicies = mergeOutboundPolicies(policiesQuery.data);
  const sharedPolicies = allPolicies.filter((item) => item.scope === "shared" && item.outbound.mode !== "disabled");
  const [selectedPolicyId, changeSelected] = useState(OUTBOUND_PUBLIC_ID);
  const [confirmed, confirm] = useState(false);
  const [snapshot, freeze] = useState(value);
  const configured = value.outbound.mode !== "disabled";
  const trigger = configured ? t("编辑授权", "Edit grant") : t("新增授权", "Add grant");
  const currentConfig = value.outbound_policy_id
    ? allPolicies.find((item) => item.outbound_policy_id === value.outbound_policy_id) : undefined;
  const currentLabel = value.outbound_policy_id
    ? (currentConfig ? outboundPolicyDisplayName(currentConfig, t) : value.outbound_policy_id)
    : t("旧版内联规则", "Legacy inline rules");
  function initialPolicyId(policy: ProjectPolicy) {
    const id = policy.outbound_policy_id;
    return id && sharedPolicies.some((item) => item.outbound_policy_id === id) ? id : OUTBOUND_PUBLIC_ID;
  }
  function action(kind: "edit" | "toggle" | "revoke", label: string) {
    const edit = kind === "edit";
    const revoke = kind === "revoke";
    const enabled = !revoke && (edit ? snapshot.enabled || snapshot.outbound.mode === "disabled" : !snapshot.enabled);
    const selected = sharedPolicies.find((item) => item.outbound_policy_id === selectedPolicyId);
    return <ActionDialog reloadDraft trigger={label} title={edit ? t("保存项目授权", "Save project grant") : label}
      variant={revoke ? "destructive" : "outline"} version={value.version}
      description={t("变更可能中断运行中沙箱的连接。撤销将切到断网配置，停用则保留当前配置。",
        "Changes may interrupt live connections. Revoking switches to the offline profile. Pausing keeps the current profile.")}
      onPrepare={() => { confirm(false); freeze(value); changeSelected(initialPolicyId(value)); }}
      fields={<>
        <p className="break-all text-sm">{project} · {t("影响沙箱", "Affected sandboxes")} {snapshot.affected_count}</p>
        {edit ? <>
          {policiesQuery.isError && <ErrorPanel error={policiesQuery.error} retry={() => void policiesQuery.refetch()} />}
          <OutboundPolicySelect label={t("出站配置", "Outbound profile")} policies={sharedPolicies}
            value={selectedPolicyId} onChange={(id) => { changeSelected(id); confirm(false); }} />
        </> : <PolicySummary value={snapshot.outbound} enabled={snapshot.enabled} />}
        <Label className="flex items-center gap-2"><Checkbox checked={confirmed} onCheckedChange={c => confirm(c === true)} />
          {enabled ? t("确认启用以上项目授权", "Confirm enabling this project grant") :
            edit ? t("保存后保持停用", "Keep paused after saving") :
            t("确认断开此项目的出站授权", "Confirm disconnecting this project")}</Label>
      </>}
      submitDisabled={!confirmed || (edit && (!selected || selected.outbound.mode === "disabled"))}
      refreshVersion={async () => {
        const fresh = await api.read<ProjectPolicy>(resource("projects", project) + "/outbound");
        cache.setQueryData(["project-outbound", actor.tenant_id, actor.user_id, project], fresh);
        freeze(fresh); confirm(false); changeSelected(initialPolicyId(fresh));
        return fresh.version;
      }}
      onSubmit={async (_, version) => {
        const body = revoke
          ? { enabled: false, outbound_policy_id: OUTBOUND_OFFLINE_ID }
          : edit
            ? { enabled, outbound_policy_id: selectedPolicyId }
            : value.outbound_policy_id
              ? { enabled, outbound_policy_id: value.outbound_policy_id }
              : { enabled, outbound: rules(snapshot.outbound) };
        await api.write("PUT", resource("projects", project) + "/outbound", body, version);
        await invalidateOutboundPolicyCaches(cache);
      }} />;
  }
  return <>
    <div className="grid min-w-0 gap-2">
      <p className="text-xs text-muted-foreground">{t("引用配置", "Referenced profile")} · {currentLabel}</p>
      <PolicySummary value={value.outbound} enabled={value.enabled} />
    </div>
    <p className="text-xs text-muted-foreground" role="status">
      {t("版本", "Version")} {value.version} · {t("影响沙箱", "Affected")} {value.affected_count} · {t("待节点确认", "Awaiting host")} {value.pending_count}
    </p>
    {value.can_manage && <div className="page-tools">
      {action("edit", trigger)}
      {configured && action("toggle", value.enabled ? t("停用授权", "Pause grant") : t("启用授权", "Enable grant"))}
      {configured && action("revoke", t("撤销授权", "Revoke grant"))}
    </div>}
  </>;
}
