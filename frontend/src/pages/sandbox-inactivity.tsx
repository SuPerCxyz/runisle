import { useEffect, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { Facts, Section } from "@/components/page";
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip";
import { resource, type RuntimeBudget, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useInactivity } from "./inactivity-fields";

type Props = { item: Sandbox; budget: RuntimeBudget };
type Translate = ReturnType<typeof usePreferences>["t"];

function idleDuration(seconds: number | null | undefined, t: Translate) {
  if (!seconds) return t("关闭", "Off");
  if (!(seconds % 3600)) return seconds / 3600 + t(" 小时", " h");
  if (!(seconds % 60)) return seconds / 60 + t(" 分钟", " min");
  return seconds + t(" 秒", " sec");
}

function countdown(seconds: number) {
  return [Math.floor(seconds / 3600), Math.floor(seconds / 60) % 60, seconds % 60]
    .map(part => String(part).padStart(2, "0")).join(":");
}

function Instant({ at }: { at?: string | null }) {
  const { language, t } = usePreferences();
  if (!at) return <>{t("未排定", "Not scheduled")}</>;
  return <time className="tabular-nums" dateTime={at}>{new Date(at).toLocaleString(language, { hour12: false })}</time>;
}

function useServerTime(serverTime?: string) {
  const [clock, setClock] = useState(() => ({ serverTime, elapsed: 0 }));
  useEffect(() => {
    if (!serverTime) return;
    const sampled = performance.now();
    const timer = window.setInterval(() => setClock({ serverTime, elapsed: performance.now() - sampled }), 1000);
    return () => window.clearInterval(timer);
  }, [serverTime]);
  return Date.parse(serverTime ?? "") + (clock.serverTime === serverTime ? clock.elapsed : 0);
}

function Remaining({ seconds, compact = false }: { seconds: number; compact?: boolean }) {
  const { t } = usePreferences();
  const clock = countdown(Math.max(0, seconds));
  return <span className="tabular-nums text-muted-foreground">{seconds > 0 ? t("剩余 ", "Remaining ") + clock :
    compact ? t("已到期", "Due") : t("已到期，等待平台确认", "Due, waiting for confirmation")}</span>;
}

function NextAction({ item, budget, compact = false }: Props & { compact?: boolean }) {
  const { t } = usePreferences();
  const now = useServerTime(item.state === "DELETED" ? undefined : budget.server_time);
  if (item.state === "DELETED") return <>{t("已删除", "Deleted")}</>;
  const on = !["STOPPED", "KILLED"].includes(item.state);
  const due = (time?: string | null) => Date.parse(time ?? "") <= now;
  const protectedTask = budget.active_execution;
  // Match sandboxDue: overdue actions take priority order, future actions chronological order.
  const actions = [
    { at: item.delete_at, title: t("定时删除", "Scheduled deletion") },
    { at: protectedTask ? null : budget.idle_delete_at, title: t("闲置删除", "Idle deletion") },
    { at: on ? item.hard_expires_at : null, title: t("硬期限强停", "Hard deadline stop") },
    { at: on ? budget.runtime_limit_at : null, title: t("预算到期强停", "Runtime budget stop") },
    { at: protectedTask ? null : budget.idle_shutdown_at, title: t("闲置关机", "Idle shutdown") },
  ].filter(action => !!action.at);
  const next = actions.find(action => due(action.at)) ??
    actions.sort((a, b) => Date.parse(a.at!) - Date.parse(b.at!))[0];
  if (compact) return next?.at
    ? <span className="inline-flex items-baseline gap-x-1.5 whitespace-nowrap">
        {protectedTask && <span className="text-muted-foreground">{t("任务执行中", "Task running")} ·</span>}
        <strong className="font-medium">{next.title}</strong>
        {Number.isFinite(now) && <Remaining compact seconds={Math.ceil((Date.parse(next.at) - now) / 1000)} />}
      </span>
    : <span className="whitespace-nowrap text-muted-foreground">{protectedTask ? t("任务执行中，闲置动作暂缓", "Task running, idle actions deferred") : t("未排定", "Not scheduled")}</span>;
  return <div className="grid gap-0.5">
    {protectedTask && <span className="text-muted-foreground">{t("任务执行中，闲置动作暂缓", "Task running, idle actions deferred")}</span>}
    {next?.at ? <>
      <strong className="font-medium">{next.title}</strong>
      <Instant at={next.at} />
      {Number.isFinite(now) && <Remaining seconds={Math.ceil((Date.parse(next.at) - now) / 1000)} />}
    </> : t("未排定", "Not scheduled")}
  </div>;
}

export function InactivityCountdownCell({ item, budget }: Props) {
  const { t } = usePreferences();
  const now = useServerTime(item.state === "DELETED" ? undefined : budget.server_time);
  if (item.state === "DELETED") return <span className="whitespace-nowrap text-muted-foreground">—</span>;
  const shutdownSeconds = budget.idle_shutdown_seconds;
  const deleteSeconds = budget.idle_delete_seconds;
  if (!shutdownSeconds && !deleteSeconds) return <span className="whitespace-nowrap text-muted-foreground">{t("关闭", "Off")}</span>;
  const evaluate = (seconds: number | null | undefined, at?: string | null) => {
    if (!seconds) return { target: null as string | null, remaining: null as number | null, text: t("关闭", "Off") };
    if (!at) return { target: null as string | null, remaining: null as number | null, text: "—" };
    const targetMs = Date.parse(at);
    if (!Number.isFinite(targetMs) || !Number.isFinite(now)) return { target: at, remaining: null as number | null, text: "—" };
    const remaining = Math.ceil((targetMs - now) / 1000);
    return { target: at, remaining, text: remaining > 0 ? t("剩余 ", "Remaining ") + countdown(remaining) : t("已到期", "Due") };
  };
  const shutdown = evaluate(shutdownSeconds, budget.idle_shutdown_at);
  const deletion = evaluate(deleteSeconds, budget.idle_delete_at);
  return <Tooltip>
    <TooltipTrigger asChild>
      <span tabIndex={0} className="inline-block cursor-default whitespace-nowrap text-xs tabular-nums outline-none focus-visible:ring-2 focus-visible:ring-ring">
        {t("关机", "Shutdown")} {shutdown.text}
        <span className="text-muted-foreground"> · </span>
        {t("删除", "Deletion")} {deletion.text}
      </span>
    </TooltipTrigger>
    <TooltipContent side="top" align="start" className="max-w-sm whitespace-normal text-left">
      <div className="grid gap-1">
        <span className="font-medium">{t("运行周期倒计时", "Lifecycle countdown")}</span>
        <div>{t("闲置策略", "Inactivity policy")} · {t("关机", "Shutdown")} {idleDuration(shutdownSeconds, t)} / {t("删除", "Deletion")} {idleDuration(deleteSeconds, t)}</div>
        <div>{t("最近有效使用", "Last effective use")} · <Instant at={budget.last_activity_at} /></div>
        {shutdown.target && <div>{t("自动关机时间", "Auto-shutdown at")} · <Instant at={shutdown.target} />{shutdown.remaining !== null && <> · <Remaining compact seconds={shutdown.remaining} /></>}</div>}
        {deletion.target && <div>{t("自动删除时间", "Auto-delete at")} · <Instant at={deletion.target} />{deletion.remaining !== null && <> · <Remaining compact seconds={deletion.remaining} /></>}</div>}
        {budget.active_execution && <div>{t("任务执行中，闲置动作暂缓执行", "Task running; idle actions are deferred")}</div>}
        <div className="text-muted-foreground">{t("最近有效使用由启动/恢复、执行请求与完成、写入文件或目录、有效终端输入和调试交互刷新；查看、下载、修改策略、自动关机和页面轮询不刷新。自动关机不会推迟删除。",
          "Last effective use is refreshed by starting/resuming, accepted or completed executions, file or directory writes, valid terminal input and debugger interaction; viewing, downloading, policy edits, automatic shutdown and page polling do not refresh it. Automatic shutdown does not delay deletion.")}</div>
      </div>
    </TooltipContent>
  </Tooltip>;
}

export function InactivityFacts({ item, budget }: Props) {
  const { t } = usePreferences();
  return <Facts items={[
    [t("下一动作", "Next action"), <NextAction item={item} budget={budget} />],
    [t("最近有效使用", "Last effective use"), <Instant at={budget.last_activity_at} />],
    [t("显式硬期限", "Explicit hard limit"), <Instant at={budget.absolute_limit_at} />],
    [t("闲置关机", "Idle shutdown") + " · " + idleDuration(budget.idle_shutdown_seconds, t), <Instant at={budget.idle_shutdown_at} />],
    [t("闲置删除", "Idle deletion") + " · " + idleDuration(budget.idle_delete_seconds, t), <Instant at={budget.idle_delete_at} />],
    [t("固定删除时间", "Fixed deletion time"), <Instant at={item.delete_at} />],
  ]} />;
}

export function InactivityPanel({ item, budget, stale }: Props & { stale: boolean }) {
  const { t } = usePreferences();
  const { api, actor } = useApi();
  const cache = useQueryClient();
  const form = useInactivity(budget);
  const path = resource("sandboxes", item.sandbox_id);
  const due = (at?: string | null) => !!at && !!budget.server_time && Date.parse(at) <= Date.parse(budget.server_time);
  const expired = due(item.delete_at) || due(budget.idle_delete_at);
  const editable = !expired && !stale && ["RUNNING", "STOPPED", "PAUSED", "HIBERNATED", "KILLED"].includes(item.state);
  const refresh = () => Promise.all(["sandbox", "sandbox-readiness", "sandbox-events", "sandboxes"].map(kind =>
    cache.invalidateQueries({ queryKey: kind === "sandboxes" ? [kind, actor.tenant_id] : [kind, actor.tenant_id, item.sandbox_id] })));
  return <Section title={t("闲置策略", "Inactivity policy")}
    description={t("启动、恢复、执行任务、写入和交互会更新使用时间。浏览、下载、修改策略和自动关机不会续时。",
      "Starting, resuming, running tasks, writing and interacting count as use. Viewing, downloading, policy changes and automatic shutdown do not.")}
    action={budget.can_manage_inactivity && actor.role !== "viewer" && item.state !== "DELETED" && <ActionDialog
      trigger={t("编辑闲置策略", "Edit inactivity policy")} title={t("保存闲置策略", "Save inactivity policy")}
      description={t("可分别停用或恢复默认时长。停止后仍按最近使用时间计算删除期限。",
        "Disable or reset either timer. Deletion still counts from the last use after shutdown.")}
      variant="outline" version={item.version} disabled={!editable} onPrepare={form.reset}
      submitDisabled={!form.policy || form.invalid || !editable} fields={form.fields}
      refreshVersion={async () => {
        const fresh = await api.read<Sandbox>(path);
        await refresh();
        return fresh.version;
      }}
      onSubmit={async (_, version) => {
        await api.write<Sandbox>("PATCH", path + "/lifecycle-policy", { policy: form.policy }, version);
        await refresh();
      }} />}>
    <InactivityFacts item={item} budget={budget} />
    {expired && item.state !== "DELETED" && <p role="status" className="mt-3 text-sm text-muted-foreground">
      {t("已达删除期限，无法再修改策略。请查看平台处理结果。", "The deletion deadline has elapsed. Policy edits are locked. Check the platform result.")}
    </p>}
    {!expired && item.state === "STOPPED" && <p className="mt-3 text-sm text-muted-foreground">{t(
      "自动关机不会延长删除时间。删除前可尝试重新启动，仍须满足镜像、预算及期限要求。",
      "Automatic shutdown does not defer deletion. Restart before deletion requires a valid image, budget and deadlines.")}</p>}
  </Section>;
}
