import { useId, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, ErrorPanel, Freshness, Section } from "@/components/page";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { resource, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { ConfigFields, Inheritance, usePersonal } from "./inheritance";
import { draft, encodeDraft, invalidDraft } from "./draft";
import { OUTBOUND_OFFLINE_ID, OUTBOUND_PUBLIC_ID, type Settings } from "./model";
import { PolicySummary } from "./outbound";
import {
  mergeOutboundPolicies, OutboundPolicySelect, outboundPolicyDisplayName,
  selectableOutboundPolicies, useOutboundPolicies,
} from "./outbound-policies";

export function SandboxSettings({ item }: { item: Sandbox }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const path = resource("sandboxes", item.sandbox_id) + "/settings";
  const cache = useQueryClient();
  const key = ["sandbox-settings", actor.tenant_id, actor.user_id, item.sandbox_id];
  const view = useQuery({
    queryKey: key, queryFn: ({ signal }) => api.read<Settings>(path, signal),
    retry: false, gcTime: 0, refetchInterval: 5000,
  });
  const update = async (body: object, version?: number) => {
    const next = await api.write<Settings>("PATCH", path, body, version);
    cache.setQueryData(key, next);
    await Promise.all(["sandbox-settings","network-profile","sandbox","sandbox-readiness","audit","outbound-policies"].map(name =>
      cache.invalidateQueries({ queryKey: [name] })));
  };
  return <Section title={t("配置文件与出站网络", "Configuration and outbound network")} action={<Freshness at={view.dataUpdatedAt} />}>
    {view.isError ? <ErrorPanel error={view.error} retry={() => void view.refetch()} /> :
      <DataState query={view}>{data => data.supported && !data.can_manage ?
        <p className="text-sm text-muted-foreground">{t("仅沙箱所有者可管理文件和变量。管理员仅可管理资源和出站授权。", "Only the owner can manage files and variables. Administrators can manage resources and network access.")}</p>
        : data.supported ?
        <SettingsCard data={data} update={update} reload={async () => (await view.refetch({ throwOnError: true })).data!} />
        : <p className="text-sm text-muted-foreground">{t("此沙箱沿用原有隔离策略，不支持修改配置或网络。", "This sandbox uses its original isolation policy. Settings cannot be changed.")}</p>}</DataState>}
  </Section>;
}

function SettingsCard({ data, reload, update }: {
  data: Settings; reload: () => Promise<Settings>; update: (body: object, version?: number) => Promise<void>;
}) {
  const { actor } = useApi();
  const { t } = usePreferences();
  const policyFieldId = useId();
  const [value, change] = useState(() => draft(data));
  const personal = usePersonal(data.is_owner);
  const saved = draft(data);
  const input = encodeDraft(value);
  const policiesQuery = useOutboundPolicies();
  const mergedPolicies = mergeOutboundPolicies(policiesQuery.data);
  const selectablePolicies = selectableOutboundPolicies(mergedPolicies, actor);
  const initialPolicyId = data.outbound_policy_id ??
    (data.outbound.mode === "disabled" ? OUTBOUND_OFFLINE_ID : OUTBOUND_PUBLIC_ID);
  const [before, saveBefore] = useState<Settings>(data);
  const [networkPolicyId, changeNetwork] = useState(initialPolicyId);
  const [confirmed, confirm] = useState(false);
  function start(value: Settings) {
    saveBefore(value);
    confirm(false);
    change(draft(value));
    changeNetwork(value.outbound_policy_id ??
      (value.outbound.mode === "disabled" ? OUTBOUND_OFFLINE_ID : OUTBOUND_PUBLIC_ID));
  }
  const removed = [
    ...(before.home_files ?? []).filter(f => !value.files.some(d => d.saved?.path === f.path)).map(f => f.path),
    ...(before.variables ?? []).filter(v => !value.variables.some(d => d.saved?.name === v.name)).map(v => v.name),
  ];
  const modified = JSON.stringify(encodeDraft(draft(before))) !== JSON.stringify(input);
  const statuses = {
    offline: t("离线", "Offline"), pending: t("等待应用", "Pending"), applied: t("已应用", "Applied"),
    failed: t("应用失败，请检查操作记录", "Apply failed. Check the operation log."),
    expired: t("授权已过期", "Grant expired"),
  };
  const selectedPolicy = selectablePolicies.find((item) => item.outbound_policy_id === networkPolicyId);
  const selectedMode = selectedPolicy?.outbound.mode ??
    (networkPolicyId === OUTBOUND_OFFLINE_ID ? "disabled" : networkPolicyId === OUTBOUND_PUBLIC_ID ? "business" : data.outbound.mode);
  const online = selectedMode !== "disabled";
  const grantMissing = online && (!data.enabled || data.project_outbound.mode === "disabled" ||
    (selectedMode === "business" && data.project_outbound.mode !== "business"));
  const projectConfig = data.project_outbound_policy_id
    ? mergedPolicies.find((item) => item.outbound_policy_id === data.project_outbound_policy_id) : undefined;
  const requestConfig = data.outbound_policy_id
    ? mergedPolicies.find((item) => item.outbound_policy_id === data.outbound_policy_id) : undefined;
  return <div className="grid min-w-0 gap-4">
    {data.is_owner ? <>
    <Inheritance value={saved} profile={personal.data} />
    {personal.isError && <ErrorPanel error={personal.error} retry={() => void personal.refetch()} />}
    {data.inherit_personal && <p className="text-xs text-muted-foreground">
      {t("上次应用的个人版本", "Last applied personal version")} · {data.applied_personal_version || "—"}
      {data.personal_version !== data.applied_personal_version && t(" · 下次启动应用最新版本", " · Latest version applies at next start")}
    </p>}
    <div className="page-tools w-full [&>:first-child:not(button)]:me-auto">
      <h3 className="text-sm font-medium">{t("本机 HOME 配置文件", "Local HOME configuration files")} · {data.home_files?.length ?? 0}</h3>
      {data.can_manage && data.can_edit_files && <ActionDialog reloadDraft variant="outline"
        title={t("保存配置文件", "Save configuration files")} trigger={t("编辑配置文件", "Edit configuration files")}
        version={data.version} onPrepare={() => start(data)} onDismiss={() => change(draft())}
        refreshVersion={async () => { const fresh = await reload(); start(fresh); return fresh.version; }}
        description={t("下次启动时应用。只显示已托管文件的摘要，不回显原文。无法安全覆盖的文件将阻止应用。",
          "Applied at the next start. Only managed file metadata is shown. Conflicts block unsafe overwrites.")}
        fields={<><ConfigFields profile={personal.data} value={value} change={items => { confirm(false); change(items); }} />
          {removed.length > 0 && <Label className="flex gap-2 break-all"><Checkbox checked={confirmed} onCheckedChange={v => confirm(v === true)} />
            {t("确认移除以下配置", "Confirm removal of")} · {removed.join(", ")}</Label>}</>}
        submitDisabled={!modified || invalidDraft(value, personal.data) || (!!removed.length && !confirmed)}
        onSubmit={(_, version) => update(input, version)} />}
    </div>
    {!!data.home_files?.length && <div tabIndex={0} className="record-list gap-2">{data.home_files.map(f => <div key={f.path} className="min-w-0 text-sm">
      <code className="break-all">$HOME/{f.path}</code> · {f.size_bytes} B
      <div className="ms-4 inline font-mono text-xs text-muted-foreground">SHA256 · {f.sha256}</div>
    </div>)}</div>}
    <h3 className="text-sm font-medium">{t("本机环境变量", "Local environment variables")} · {data.variables?.length ?? 0}</h3>
    {!!data.variables?.length && <div tabIndex={0} className="record-list gap-2">{data.variables.map(v => <div key={v.name} className="min-w-0 text-sm">
      <code className="break-all">{v.name}</code> · {v.size_bytes} B
      <div className="ms-4 inline font-mono text-xs text-muted-foreground">SHA256 · {v.sha256}</div>
    </div>)}</div>}
    {data.can_manage && !data.can_edit_files && <p className="text-sm text-muted-foreground">{t("确认已停机后可修改或移除文件，下次启动时生效。",
      "Change or remove files after shutdown is confirmed. Changes apply at the next start.")}</p>}
    </> : <p className="text-sm text-muted-foreground">{t("启动时使用沙箱所有者的配置。只有所有者可管理文件和变量。",
      "Startup uses the owner's settings. Only the owner can manage files and variables.")}</p>}
    <div className="grid min-w-0 gap-4 border-t pt-4 md:grid-cols-2">
      <div className="grid min-w-0 gap-1">
        <p className="text-xs text-muted-foreground">{t("项目授权上限", "Project access ceiling")}</p>
        <p className="text-xs text-muted-foreground">{data.project_outbound_policy_id
          ? `${t("引用配置", "Referenced profile")} · ${projectConfig ? outboundPolicyDisplayName(projectConfig, t) : data.project_outbound_policy_id}`
          : t("旧版内联规则", "Legacy inline rules")}</p>
        <PolicySummary value={data.project_outbound} enabled={data.enabled} /></div>
      <div className="grid min-w-0 gap-1">
        <p className="text-xs text-muted-foreground">{t("沙箱请求", "Sandbox request")}</p>
        <p className="text-xs text-muted-foreground">{data.outbound_policy_id
          ? `${t("引用配置", "Referenced profile")} · ${requestConfig ? outboundPolicyDisplayName(requestConfig, t) : data.outbound_policy_id}`
          : t("旧版内联规则", "Legacy inline rules")}</p>
        <PolicySummary value={data.outbound} /></div>
    </div>
    <div className="page-tools w-full [&>:first-child:not(button)]:me-auto">
      <p className="text-sm">{data.nic_enabled ? t("网卡已配置", "NIC configured") : t("未配置网卡", "No NIC")} · {statuses[data.applied_state]}</p>
      {data.can_manage && data.can_edit_network && <ActionDialog reloadDraft variant="outline"
        title={t("保存出站规则", "Save outbound rules")} trigger={t("编辑出站规则", "Edit outbound rules")}
        version={data.version} onPrepare={() => start(data)}
        refreshVersion={async () => { const fresh = await reload(); start(fresh); return fresh.version; }}
        description={t("运行时收紧或撤销授权会影响当前连接。实际状态以节点应用回执为准。",
          "Tightening or revoking access affects existing connections. Check the host status after saving.")}
        fields={<>
          {policiesQuery.isError && <ErrorPanel error={policiesQuery.error} retry={() => void policiesQuery.refetch()} />}
          <OutboundPolicySelect id={policyFieldId} policies={selectablePolicies}
            value={networkPolicyId} onChange={changeNetwork} />
          {grantMissing && <p role="alert">{t("项目未启用此网络授权。", "This project has not granted network access.")}</p>}</>}
        submitDisabled={policiesQuery.isError || !selectedPolicy || !!grantMissing}
        onSubmit={(_, version) => update({ outbound_policy_id: networkPolicyId }, version)} />}
    </div>
    {data.can_manage && !data.can_edit_network && <p className="text-sm text-muted-foreground">{t("若当前没有网卡，请确认已停机后配置网络。", "If there is no NIC, shut down before configuring access.")}</p>}
    {data.outbound.mode !== "disabled" && !data.enabled && <p role="status" className="text-sm">{t(
      "项目授权已停用或撤销。沙箱保存的请求不能单独授予访问。",
      "Project access is paused or revoked. The saved sandbox request cannot grant access on its own.")}</p>}
  </div>;
}
