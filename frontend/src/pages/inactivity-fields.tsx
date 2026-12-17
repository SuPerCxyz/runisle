import { useId, useState } from "react";
import { RotateCcw } from "lucide-react";
import { Choice, ChoiceItem } from "@/components/choice";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import type { RuntimeBudget } from "@/lib/api";
import { usePreferences } from "@/lib/context";

export const inactivityDefaults = { idle_shutdown_seconds: 1800, idle_delete_seconds: 259200 };
type Field = keyof typeof inactivityDefaults;
type Duration = { value: string; unit: number; enabled: boolean };
const maximum = 315_360_000;

function duration(seconds: number | null | undefined, key: Field): Duration {
  const value = seconds ?? inactivityDefaults[key];
  const unit = value % 3600 === 0 ? 3600 : value % 60 === 0 ? 60 : 1;
  return { enabled: seconds !== null, value: String(value / unit), unit };
}
function read(field: Duration) {
  if (!field.enabled) return null;
  return /^\d+$/.test(field.value) ? Number(field.value) * field.unit : NaN;
}

export function useInactivity(budget?: RuntimeBudget) {
  const { t } = usePreferences();
  const id = useId();
  const [draft, setDraft] = useState<Partial<Record<Field, Duration>>>({});
  const current = (key: Field) => draft[key] ?? duration(budget?.[key], key);
  const shutdown = read(current("idle_shutdown_seconds"));
  const deletion = read(current("idle_delete_seconds"));
  const range = [shutdown, deletion].some(value => value !== null && (!Number.isInteger(value) || value < 1 || value > maximum));
  const order = shutdown !== null && deletion !== null && deletion <= shutdown;
  const immediatelyDue = draft.idle_delete_seconds && deletion && budget?.server_time && budget.last_activity_at &&
    Date.parse(budget.last_activity_at) + deletion * 1000 <= Date.parse(budget.server_time);
  const changed = Object.keys(draft).length > 0;
  const policy = changed ? {
    idle_shutdown_seconds: draft.idle_shutdown_seconds ? shutdown : undefined,
    idle_delete_seconds: draft.idle_delete_seconds ? deletion : undefined,
  } : undefined;

  function controls(key: Field, title: string) {
    const field = current(key);
    const enabled = field.enabled;
    const change = (patch: Partial<Duration>) => setDraft(old => ({ ...old, [key]: { ...field, ...patch } }));
    const restore = t("恢复默认", "Reset to default");
    return <div className="grid min-w-0 gap-1.5">
      <div className="flex items-center justify-between gap-2">
        <Label className="gap-2"><Checkbox checked={enabled} onCheckedChange={v => change({ enabled: v === true })} />{title}</Label>
        <Button type="button" variant="ghost" size="sm" aria-label={title + " · " + restore}
          onClick={() => change(duration(undefined, key))}><RotateCcw />{restore}</Button>
      </div>
      <div className="grid min-w-0 grid-cols-[minmax(0,1fr)_7rem] gap-2">
        <Input id={id + key} type="number" inputMode="numeric" aria-label={title + t("时长", " interval")}
          disabled={!enabled} min={1} step={1} max={Math.floor(maximum / field.unit)} required
          value={field.value} onChange={event => change({ value: event.target.value })} />
        <Choice value={String(field.unit)} aria-label={title + t("单位", " units")} disabled={!enabled}
          onValueChange={value => change({ unit: Number(value) })}>
          <ChoiceItem value="1">{t("秒", "Seconds")}</ChoiceItem>
          <ChoiceItem value="60">{t("分钟", "Minutes")}</ChoiceItem>
          <ChoiceItem value="3600">{t("小时", "Hours")}</ChoiceItem>
        </Choice>
      </div>
    </div>;
  }
  const fields = <fieldset className="grid min-w-0 gap-3 rounded-lg border p-3">
    <legend className="px-1 text-sm font-medium">{t("闲置策略", "Inactivity policy")}</legend>
    <p className="text-sm text-muted-foreground">{t(
      "从最近一次有效使用开始计时。默认 30 分钟关机、72 小时删除，自动关机不推迟删除。",
      "Both timers start at the last effective use. By default, shutdown after 30 minutes does not delay deletion after 72 hours.")}</p>
    {controls("idle_shutdown_seconds", t("闲置关机", "Idle shutdown"))}
    {controls("idle_delete_seconds", t("闲置删除", "Idle deletion"))}
    {(range || order) && <p role="alert" className="text-sm text-destructive">{range
      ? t("请输入正整数，换算后不能超过 315360000 秒。", "Enter whole positive values up to 315360000 seconds.")
      : t("闲置删除时长必须大于关机时长。", "Idle deletion must be later than shutdown.")}</p>}
    {immediatelyDue && !range && !order && <p role="alert" className="text-sm font-medium text-destructive">
      {t("按上次使用时间，新删除期限已经过去。保存后可能立即删除此沙箱。", "The new deletion deadline has already passed. Saving may delete this sandbox immediately.")}
    </p>}
    <p className="text-xs leading-relaxed text-muted-foreground">{t(
      "每次运行最多 24 小时，更早的期限或预算优先。关机后内存与临时文件会丢失，请先保存。修改策略不会续时，已到期的动作可能立即执行。",
      "Each run is capped at 24 hours. Earlier deadlines or budgets apply. Save your work before shutdown clears memory and temporary files. Edits do not reset inactivity and may trigger overdue actions immediately.")}</p>
  </fieldset>;
  return { fields, policy, invalid: range || order, reset: () => setDraft({}) };
}
