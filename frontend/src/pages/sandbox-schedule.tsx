import { Checkbox } from "@/components/ui/checkbox";
import { DatePicker } from "@/components/date-picker";
import { useId, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { Facts, Section } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { resource, type Readiness, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

export function SandboxSchedule({ item, schedule, stale }: { item: Sandbox; schedule: Readiness; stale: boolean }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [deleteTime, setDeleteTime] = useState("");
  const [warningValue, setWarningValue] = useState("");
  const [saveBefore, setSaveBefore] = useState<boolean>();
  const fields = useId();
  const cache = useQueryClient();
  const sandbox = item.sandbox_id;
  const path = resource("sandboxes", sandbox);
  const admin = actor.role === "admin";
  const due = schedule.delete_at !== null && schedule.delete_at !== undefined && Date.parse(schedule.delete_at) <= (schedule.runtime_budget?.server_time ? Date.parse(schedule.runtime_budget.server_time) : Date.now());
  const editable = !stale && !due && item.state !== "DELETED" && schedule.desired_state !== "DELETED";
  const version = async () => (await api.read<Sandbox>(path)).version;
  const warnBefore = schedule.warning_before_seconds ?? 0;
  const refresh = () => Promise.all([
    cache.invalidateQueries({ queryKey: ["sandboxes", actor.tenant_id] }),
    cache.invalidateQueries({ queryKey: ["sandbox", actor.tenant_id, sandbox] }),
    cache.invalidateQueries({ queryKey: ["sandbox-readiness", actor.tenant_id, sandbox] }),
    cache.invalidateQueries({ queryKey: ["sandbox-events", actor.tenant_id, sandbox] }),
  ]);
  async function save(policy: { delete_at?: string | null; warning_before_seconds?: number; checkpoint_before_delete?: boolean }, expected?: number) {
    await api.write<Sandbox>("PATCH", path + "/lifecycle-policy", { policy }, expected);
    setDeleteTime("");
    setWarningValue("");
    setSaveBefore(undefined);
    void refresh();
  }
  const instant = (value?: string | null) => value
    ? <time dateTime={value}>{date(value)}</time>
    : t("未设置", "Not set");

  return <Section title={t("定时删除与提醒", "Scheduled deletion and reminders")} action={actor.role !== "viewer" && <>
      <ActionDialog trigger={t("设置期限与提醒", "Edit deletion and reminders")} title={t("保存期限与提醒", "Save deletion and reminders")}
        description={t("定时删除回收沙箱资源。项目和检查点按原保留策略存放。", "Scheduled deletion reclaims sandbox resources. Project and checkpoint retention still apply.")}
        variant="outline" version={item.version} refreshVersion={version} disabled={!editable}
        submitDisabled={!deleteTime && !warningValue && saveBefore === undefined}
        fields={<>
          {admin && <>
            <Label htmlFor={fields + "-delete"}>{t("删除时间（本地时间）", "Delete at (local time)")}</Label>
            <DatePicker id={fields + "-delete"} step={1} value={deleteTime} onValueChange={(choice) => setDeleteTime(choice)} />
          </>}
          {item.workspace_ids.length > 0 && <Label className="flex items-center gap-2">
            <Checkbox checked={saveBefore ?? schedule.checkpoint_before_delete ?? true}
              onCheckedChange={(checked) => setSaveBefore(checked === true)} />
            {t("回收前尝试保存工作副本", "Try saving the workspace before reclamation")}
          </Label>}
          <Label htmlFor={fields + "-warning"}>{t("提前提醒秒数（0 为关闭）", "Seconds before reminder (0 to turn off)")}</Label>
          <Input id={fields + "-warning"} type="number" min={0} max={86_400} step={1} value={warningValue}
            placeholder={String(warnBefore)} onChange={(event) => setWarningValue(event.target.value)} />
        </>}
        onSubmit={(_, expected) => save({
          delete_at: admin && deleteTime ? new Date(deleteTime).toISOString() : undefined,
          checkpoint_before_delete: saveBefore,
          warning_before_seconds: warningValue ? Number(warningValue) : undefined,
        }, expected)}
      />
      {admin && schedule.delete_at && <ActionDialog
        trigger={t("取消定时删除", "Cancel scheduled deletion")} title={t("取消定时删除", "Cancel scheduled deletion")}
        description={t("仅取消固定删除时间，闲置策略和硬期限仍然生效。", "Only the fixed deletion date is cleared. Inactivity timers and hard limits still apply.")}
        variant="outline" version={item.version} refreshVersion={version} disabled={!editable}
        onSubmit={(_, expected) => save({ delete_at: null }, expected)} />}
  </>}>
    <Facts items={[
      [t("定时删除", "Scheduled deletion"), instant(schedule.delete_at)],
      [t("提醒提前量", "Reminder lead time"), warnBefore ? `${warnBefore.toLocaleString()} ${t("秒", "sec")}` : t("关闭", "Off")],
      [t("最近提醒", "Last reminder"), instant(schedule.warned_at)],
      ...(item.workspace_ids.length ? [
        [t("回收前自动保存", "Save before reclamation"), schedule.checkpoint_before_delete === false ? t("关闭", "Off") : t("开启", "On")],
        ...(schedule.checkpoint_interval_seconds ? [
          [t("周期保存间隔", "Periodic save interval"), schedule.checkpoint_interval_seconds + t(" 秒", " seconds")],
        ] satisfies Parameters<typeof Facts>[0]["items"] : []),
      ] satisfies Parameters<typeof Facts>[0]["items"] : []),
    ]} />
  </Section>;
}
