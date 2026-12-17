import { inactivityDefaults } from "./inactivity-fields";
import { Choice, ChoiceItem } from "@/components/choice";
import { useId, useState } from "react";
import { ActionDialog } from "@/components/action-dialog";
import { Facts, Freshness, Section } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { resource, type IdleAction, type Readiness, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

const maxPolicySeconds = 315_360_000;

export type BudgetFields = {
  runtime?: string;
  idle?: string;
  action?: IdleAction;
};

export function useIdleActionLabel(e2b: boolean) {
  const { t } = usePreferences();
  const labels: Record<IdleAction, string> = {
    pause: e2b ? t("暂停并保留运行内存快照", "Pause and retain a memory snapshot") : t("暂停计算并保留内存", "Pause compute and retain memory"),
    hibernate: t("休眠并释放计算资源", "Hibernate and release compute"),
    stop: t("正常关闭 Guest", "Gracefully stop the Guest"),
    delete: t("回收沙箱", "Delete the sandbox"),
  };
  return (action: IdleAction) => labels[action];
}

export function RuntimeBudgetFields({ fields, actions, e2b, change, runtimeOnly }: {
  runtimeOnly?: boolean;
  fields: BudgetFields;
  actions: IdleAction[];
  e2b: boolean;
  change: (patch: BudgetFields) => void;
}) {
  const { t } = usePreferences();
  const label = useIdleActionLabel(e2b);
  const prefix = useId();
  return <>
    <div className="grid gap-2">
      <Label htmlFor={prefix + "-runtime"}>{t("最大累计运行秒数", "Maximum cumulative running seconds")}</Label>
      <Input id={prefix + "-runtime"} type="number" min={1} max={maxPolicySeconds} value={fields.runtime ?? ""}
        onChange={(event) => change({ runtime: event.target.value })} placeholder={t("留空则关闭", "Leave blank to disable")} />
    </div>
    {!runtimeOnly && <div className="grid gap-2">
      <Label htmlFor={prefix + "-idle"}>{t("空闲超时秒数", "Idle timeout seconds")}</Label>
      <Input id={prefix + "-idle"} type="number" min={1} max={maxPolicySeconds} disabled={!actions.length} value={fields.idle ?? ""}
        onChange={(event) => change({ idle: event.target.value })} placeholder={t("留空则关闭", "Leave blank to disable")} />
    </div>}
    {!runtimeOnly && !!actions.length && <div className="grid gap-2">
      <Label htmlFor={prefix + "-action"}>{t("空闲动作", "Idle action")}</Label>
      <Choice id={prefix + "-action"} value={fields.action ?? ""} required={Boolean(fields.idle)}
        onValueChange={(choice) => change({ action: choice ? choice as IdleAction : undefined })}>
        <ChoiceItem value="" disabled={Boolean(fields.action)}>{t("选择空闲动作", "Select an idle action")}</ChoiceItem>
        {actions.map((action) => <ChoiceItem key={action} value={action}>{label(action)}</ChoiceItem>)}
      </Choice>
    </div>}
  </>;
}

export function runtimePolicyInput(fields: BudgetFields, runtimeOnly = false) {
  const duration = (value?: string) => value === undefined ? undefined : value === "" ? null : Number(value);
  return { max_runtime_seconds: duration(fields.runtime),
    ...(!runtimeOnly && { idle_timeout_seconds: duration(fields.idle), idle_action: fields.action }),
  };
}

export function SandboxBudget({ item, readiness, observedAt, stale, refresh }: {
  item: Sandbox;
  readiness: Readiness;
  observedAt: number;
  stale: boolean;
  refresh: () => Promise<unknown>;
}) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [changes, setChanges] = useState<BudgetFields>({});
  const [extension, setExtension] = useState("");
  const extensionID = useId();
  const budget = readiness.runtime_budget;
  const e2b = item.provider_kind === "e2b_runtime";
  const label = useIdleActionLabel(e2b);
  if (!budget) return null;
  const dual = !!budget.inactivity_policy_enabled;
  const configured = budget.idle_action ?? undefined;
  const restricted = (budget.inactivity_policy_available && !budget.can_manage_inactivity) ||
    (configured === "delete" && actor.role !== "admin");
  const runtimeOnly = dual || !!restricted;
  const actions = (readiness.supported_idle_actions ?? []).filter((action) => action === configured ||
    (action !== "delete" || actor.role === "admin") && (!e2b || action !== "pause"));
  const settings = {
    runtime: changes.runtime ?? (budget.max_runtime_seconds === null ? "" : String(budget.max_runtime_seconds)),
    idle: changes.idle ?? (budget.idle_timeout_seconds === null ? "" : String(budget.idle_timeout_seconds)),
    action: changes.action ?? configured,
  };
  const editable = !stale && !["DELETED", "KILLED", "STOPPED"].includes(item.state) && readiness.desired_state !== "DELETED";
  const deadline = Math.min(Date.parse(item.hard_expires_at), readiness.delete_at ? Date.parse(readiness.delete_at) : Infinity);
  const available = budget.max_runtime_seconds !== null && budget.runtime_limit_at
    ? Math.max(0, Math.min(maxPolicySeconds - budget.max_runtime_seconds, Math.floor((deadline - Date.parse(budget.runtime_limit_at)) / 1000))) : 0;
  const sandboxPath = resource("sandboxes", item.sandbox_id);
  const instant = (value: string | null) => value ? <time dateTime={value}>{date(value)}</time> : t("未排定", "Not scheduled");
  const seconds = (value: number | null) => value === null ? t("关闭", "Off") : `${value.toLocaleString()} ${t("秒", "sec")}`;
  return <Section title={dual ? t("累计运行预算", "Cumulative runtime budget") : t("累计运行与空闲策略", "Runtime and idle policy")} action={<><Freshness at={observedAt} stale={stale} />
    {actor.role !== "viewer" && <>
      {item.state === "RUNNING" && available > 0 && <ActionDialog
        trigger={t("延长运行预算", "Extend runtime budget")} title={t("确认延长运行预算", "Confirm runtime extension")}
        description={t("保留已计时长和空闲时间。硬期限与定时删除时间不变。", "Elapsed and idle time, the hard deadline and scheduled deletion are unchanged.") +
          (e2b ? t("E2B 异步同步上游截止时间，请核对运行服务回执。", " E2B updates the provider deadline asynchronously. Check the provider receipt.") : "")}
        variant="outline" version={item.version} disabled={!editable}
        refreshVersion={async () => {
          const fresh = await api.read<Sandbox>(sandboxPath);
          await refresh();
          return fresh.version;
        }}
        fields={<div className="grid gap-2">
          <Label htmlFor={extensionID}>{t("增加秒数", "Additional seconds")}</Label>
          <Input id={extensionID} type="number" min={1} max={available} required value={extension} onChange={(event) => setExtension(event.target.value)} />
          <span className="text-sm text-muted-foreground">{t("最多可增加", "Available extension")} {seconds(available)}</span>
        </div>}
        submitDisabled={!Number.isInteger(Number(extension)) || Number(extension)<1 || Number(extension)>available}
        onSubmit={async (_, expected) => {
          await api.write<Sandbox>("POST", sandboxPath + "/extend-ttl", { extend_seconds: Number(extension) }, expected);
          setExtension("");
          await refresh();
        }} />}
      {!dual && budget.inactivity_policy_available && budget.can_manage_inactivity && !restricted &&
        <ActionDialog trigger={t("恢复双项默认策略", "Restore both default timers")} title={t("确认恢复默认策略", "Confirm default timers")}
          description={t("替换当前单项空闲动作。从最近一次使用算起，30 分钟后关机，72 小时后删除。已到期时可能立即执行，请先保存工作。",
            "Replace the single idle action with shutdown after 30 minutes and deletion after 72 hours from the last use. Save work first. Overdue actions may run immediately.")}
          version={item.version} variant="outline"
          disabled={stale || item.state === "DELETED" || readiness.desired_state === "DELETED"}
          refreshVersion={async () => {
            const fresh = await api.read<Sandbox>(sandboxPath);
            await refresh();
            return fresh.version;
          }}
          onSubmit={async (_, expected) => {
            await api.write<Sandbox>("PATCH", sandboxPath + "/lifecycle-policy", { policy: inactivityDefaults }, expected);
            await refresh();
          }} />}
      <ActionDialog key={String(runtimeOnly)} trigger={runtimeOnly ? t("编辑运行预算", "Edit runtime budget") : t("编辑运行与空闲策略", "Edit runtime and idle policy")} title={runtimeOnly ? t("保存运行预算", "Save runtime budget") : t("保存运行与空闲策略", "Save runtime and idle policy")}
        onPrepare={() => setChanges({})}
        description={runtimeOnly ? t("累计运行时间达到预算后将强制停机。", "The sandbox is forcibly stopped when its runtime budget is exhausted.") : t("累计时长在暂停或休眠期间停止计时。终端输入、文件写入和有效工作租约可推迟空闲动作。", "The running clock pauses during pause or hibernation. Terminal input, file writes, and valid work leases defer idle actions.")}
        variant="outline" version={item.version} refreshVersion={async () => {
          const fresh = await api.read<Sandbox>(sandboxPath);
          await refresh();
          return fresh.version;
        }} disabled={!editable}
        submitDisabled={!Object.keys(changes).length || !!settings.idle && !settings.action}
        fields={<RuntimeBudgetFields runtimeOnly={runtimeOnly} fields={settings} actions={actions} e2b={e2b}
          change={(patch) => setChanges((current) => ({ ...current, ...patch }))} />}
        onSubmit={async (_, expected) => {
          await api.write<Sandbox>("PATCH", sandboxPath + "/lifecycle-policy", { policy: runtimePolicyInput(changes, runtimeOnly) }, expected);
          setChanges({});
          await refresh();
        }} />
    </>}
  </>}>
    <Facts items={[
      [t("已计运行时长", "Elapsed running time"), seconds(Math.floor(budget.running_elapsed_seconds))],
      [t("最大累计运行时长", "Maximum cumulative runtime"), seconds(budget.max_runtime_seconds)],
      [t("累计运行截止时间", "Runtime budget deadline"), instant(budget.runtime_limit_at)],
      ...(dual ? [] : [
      [t("空闲超时", "Idle timeout"), seconds(budget.idle_timeout_seconds)],
      [t("空闲动作", "Idle action"), configured ? label(configured) : t("未设置", "Not set")],
      [t("最近可信活动", "Last trusted activity"), instant(budget.last_activity_at)],
      [t("空闲截止时间", "Idle deadline"), instant(readiness.desired_state === "RUNNING" && item.state === "RUNNING" ? budget.idle_deadline_at : null)],
      ] satisfies Parameters<typeof Facts>[0]["items"]),
    ]} />
  </Section>;
}
