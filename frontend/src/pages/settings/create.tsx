import { useCallback, useEffect, useId, useState } from "react";
import { Disclosure } from "@/components/disclosure";
import { ErrorPanel } from "@/components/page";
import { useApi, usePreferences } from "@/lib/context";
import { ConfigFields, usePersonal } from "./inheritance";
import { draft, encodeDraft, invalidDraft } from "./draft";
import { OUTBOUND_OFFLINE_ID, OUTBOUND_PUBLIC_ID, invalidNetwork } from "./model";
import { PolicySummary, useOutboundModes } from "./outbound";
import {
  mergeOutboundPolicies, OutboundPolicySelect, outboundPolicyDisplayName,
  selectableOutboundPolicies, useOutboundPolicies,
} from "./outbound-policies";
import { useProjectPolicy } from "./project";

export function useCreateSettings(project?: string) {
  const { actor } = useApi();
  const { t } = usePreferences();
  const policyFieldId = useId();
  const [value, change] = useState(() => draft());
  const personal = usePersonal(!!project && value.enabled);
  const { files, variables, skipFiles, skipVariables } = value;
  const input = encodeDraft(value);
  const policiesQuery = useOutboundPolicies(Boolean(project) && actor.role !== "viewer");
  const { query: projectQuery } = useProjectPolicy(project ?? "");
  const mergedPolicies = mergeOutboundPolicies(policiesQuery.data);
  const selectable = selectableOutboundPolicies(mergedPolicies, actor);
  const [chosenPolicyId, setChosenPolicyId] = useState("");
  useEffect(() => { setChosenPolicyId(""); }, [project]);
  const recommendedPolicyId = projectQuery.data?.outbound_policy_id || OUTBOUND_PUBLIC_ID;
  const policyId = chosenPolicyId || recommendedPolicyId;
  const selectedPolicy = selectable.find((item) => item.outbound_policy_id === policyId);
  const selectedMode = selectedPolicy?.outbound.mode ?? (policyId === OUTBOUND_OFFLINE_ID ? "disabled" : "business");
  const modes = useOutboundModes();
  const networkSummary = policyId === OUTBOUND_PUBLIC_ID ? t("默认允许公网出站", "Public outbound by default")
    : policyId === OUTBOUND_OFFLINE_ID ? t("断网", "Offline")
    : selectedPolicy ? `${outboundPolicyDisplayName(selectedPolicy, t)} · ${modes[selectedPolicy.outbound.mode]}`
    : modes[selectedMode];
  const online = selectedMode !== "disabled";
  const policiesLoading = Boolean(project) && policiesQuery.isPending;
  const blocked = online && (policiesLoading || policiesQuery.isError || !projectQuery.isSuccess ||
    !projectQuery.data.enabled || projectQuery.data.outbound.mode === "disabled" ||
    (selectedMode === "business" && projectQuery.data.outbound.mode !== "business") || !selectedPolicy);
  const reset = useCallback(() => {
    change(draft());
    setChosenPolicyId("");
  }, []);
  const projectConfig = projectQuery.data?.outbound_policy_id
    ? mergedPolicies.find((item) => item.outbound_policy_id === projectQuery.data!.outbound_policy_id)
    : undefined;
  const fields = <Disclosure dynamic className="min-w-0 rounded-lg border p-3"
    title={t("配置文件与出站网络", "Configuration and outbound network") + " · " +
      (value.enabled ? t("自动继承", "Inherit") : t("不继承", "Local only")) + " / " + networkSummary}>
    <div className="grid min-w-0 gap-3">
      {value.enabled && personal.isError && <ErrorPanel error={personal.error} retry={() => void personal.refetch()} />}
      <ConfigFields value={value} change={change} profile={personal.data} />
      {policiesQuery.isError && <ErrorPanel error={policiesQuery.error} retry={() => void policiesQuery.refetch()} />}
      <OutboundPolicySelect id={policyFieldId} policies={selectable} value={policyId}
        onChange={setChosenPolicyId} disabled={!project} />
      {policiesLoading && <p role="status" className="text-xs text-muted-foreground">
        {t("正在加载出站配置…", "Loading outbound profiles…")}</p>}
      {projectQuery.isError && <ErrorPanel error={projectQuery.error} retry={() => void projectQuery.refetch()} />}
      {projectQuery.isSuccess && <>
        <p className="text-sm font-medium">{t("项目授权上限", "Project access ceiling")}</p>
        <p className="text-xs text-muted-foreground">{projectQuery.data.outbound_policy_id
          ? `${t("引用配置", "Referenced profile")} · ${projectConfig ? outboundPolicyDisplayName(projectConfig, t) : projectQuery.data.outbound_policy_id}`
          : t("旧版内联规则", "Legacy inline rules")}</p>
        <PolicySummary value={projectQuery.data.outbound} enabled={projectQuery.data.enabled} />
        {blocked && <p role="alert" className="text-sm text-destructive">{t(
          "项目尚未启用所需出站授权。请联系管理员或选择断网配置。",
          "The project has not enabled the required outbound grant. Ask an administrator or choose the offline profile.")}</p>}
      </>}
    </div>
  </Disclosure>;
  return {
    fields, reset,
    invalid: !!(invalidDraft(value, personal.data) || blocked || !selectedPolicy || invalidNetwork(selectedPolicy.outbound)),
    input: {
      home_files: files.length ? input.home_files : undefined,
      variables: variables.length ? input.variables : undefined,
      inherit_personal: value.enabled ? undefined : false,
      exclude_files: skipFiles.length ? skipFiles : undefined,
      exclude_variables: skipVariables.length ? skipVariables : undefined,
      outbound_policy_id: policyId,
    },
  };
}
