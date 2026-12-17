import { useId, useState, type FormEvent } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { ActionDialog } from "@/components/action-dialog";
import { DataTable, Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { queryPath, resource, type Execution, type Operation, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useOperation } from "./operations";

type AgentTask = {
  task_id: string;
  project_id: string;
  session_id: string;
  version: number;
  state: string;
  created_at: string;
  agent_run_ids: string[];
};

type AgentRun = {
  agent_run_id: string;
  workspace_id: string;
  state: string;
  result_summary: string;
  checkpoint_id: string | null;
  operation_ids: string[];
};

export function CreateAgentTask({ sessionID, projectID }: { sessionID: string; projectID: string }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const navigate = useNavigate();
  const cache = useQueryClient();
  const prefix = useId();
  const [goal, setGoal] = useState("");
  const [workers, setWorkers] = useState("2");
  const [base, setBase] = useState("");
  const [plan, setPlan] = useState("");
  const create = useMutation({
    mutationFn: () => api.write<AgentTask>("POST", "/agent-tasks", {
      session_id: sessionID, project_id: projectID, goal: goal.trim(), max_parallel_agents: Number(workers),
      workspace_id: base.trim() || undefined, plan_id: plan.trim() || undefined,
    }),
    onSuccess: (task) => {
      cache.setQueryData(["agent-task", actor.tenant_id, task.task_id], task);
      void cache.invalidateQueries({ queryKey: ["agent-tasks", actor.tenant_id] });
      navigate(resource("agent-tasks", task.task_id));
    },
  });
  function submit(event: FormEvent) {
    event.preventDefault();
    if (goal.trim()) create.mutate();
  }
  return <form onSubmit={submit} className="grid gap-3">
    <fieldset disabled={create.isPending} className="grid min-w-0 gap-3 sm:grid-cols-2">
      <div className="grid min-w-0 gap-2 sm:col-span-2">
        <Label htmlFor={prefix + "-goal"}>{t("任务目标", "Task goal")}</Label>
        <textarea className="min-h-20 rounded-md border bg-background px-3 py-2" id={prefix + "-goal"}
          value={goal} onChange={(event) => setGoal(event.target.value)} maxLength={16384} required />
      </div>
      <div className="grid min-w-0 gap-2">
        <Label htmlFor={prefix + "-workers"}>{t("并行副本数", "Parallel workspaces")}</Label>
        <Input id={prefix + "-workers"} type="number" min={1} max={32} value={workers} onChange={(event) => setWorkers(event.target.value)} required />
      </div>
      <div className="grid min-w-0 gap-2">
        <Label htmlFor={prefix + "-source"}>{t("来源工作副本 ID（可选）", "Source workspace ID (optional)")}</Label>
        <Input id={prefix + "-source"} value={base} onChange={(event) => setBase(event.target.value)} maxLength={128} />
      </div>
      <div className="grid min-w-0 gap-2 sm:col-span-2">
        <Label htmlFor={prefix + "-plan"}>{t("固定环境计划 ID（可选）", "Pinned environment plan ID (optional)")}</Label>
        <Input id={prefix + "-plan"} value={plan} onChange={(event) => setPlan(event.target.value)} maxLength={128} />
      </div>
    </fieldset>
    {create.error && <ErrorPanel error={create.error} />}
    <Button type="submit" className="w-fit" disabled={create.isPending || !goal.trim()}>
      {create.isPending ? t("正在创建任务", "Creating task") : t("创建任务", "Create task")}
    </Button>
  </form>;
}

export function AgentTasks() {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const tasks = useQuery({
    queryKey: ["agent-tasks", actor.tenant_id, cursor],
    queryFn: ({ signal }) => api.read<Page<AgentTask>>(queryPath("/agent-tasks", { cursor, limit: 25 }), signal),
  });
  const columns: ColumnDef<AgentTask>[] = [
    { accessorKey: "task_id", header: t("任务 ID", "Task ID"), cell: ({ row }) =>
      <Link className="console-link block max-w-44 break-all whitespace-normal" to={resource("agent-tasks", row.original.task_id)}>{row.original.task_id}</Link> },
    { accessorKey: "state", header: t("状态", "Status"), cell: ({ row }) => <State value={row.original.state} /> },
    { accessorKey: "created_at", header: t("创建时间", "Created"), cell: ({ row }) =>
      <time dateTime={row.original.created_at}>{date(row.original.created_at)}</time> },
  ];
  return <div className="page">
    <PageHeading title={t("Agent 任务", "Agent tasks")} />
    <Section title={t("我的任务", "My tasks")} action={<Freshness at={tasks.dataUpdatedAt} stale={tasks.isError} />}>
      <DataState query={tasks}>{(page) => <>
        {page.items.length > 0 ? <DataTable data={page.items} columns={columns} label={t("任务列表", "Task list")} />
          : <Empty action={<Link className="console-link" to="/sessions">{t("打开业务会话", "Open a session")}</Link>}>
            {t("还没有任务。可从已绑定项目的会话创建。", "No tasks yet. Create one from a session with a project binding.")}
          </Empty>}
        <Pager page={cursors.length + 1} next={page.next_cursor}
          onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
      </>}</DataState>
    </Section>
  </div>;
}

export function AgentTaskDetail() {
  const id = useParams().id ?? "";
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const path = resource("agent-tasks", id);
  const key = ["agent-task", actor.tenant_id, id];
  const task = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => api.read<AgentTask>(path, signal),
    refetchInterval: ({ state }) => ["running", "pending", "cancel_requested"].includes(state.data?.state ?? "") ? 1500 : false,
  });
  const [cancelID, setCancelID] = useState("");
  const cancellation = useOperation(cancelID);
  return <div className="page">
    <Link className="console-link w-fit" to="/agent-tasks">{t("全部任务", "All tasks")}</Link>
    <DataState query={task}>{(item) => {
      const canCancel = actor.role !== "viewer" && ["pending", "blocked", "running", "cancel_requested"].includes(item.state);
      return <>
        <PageHeading title={t("Agent 任务详情", "Agent task details")} description={item.task_id} action={canCancel && <ActionDialog
          trigger={t("取消任务", "Cancel task")} title={t("取消任务", "Cancel task")}
          description={t("后台会等待 Guest 停止，已确认的检查点继续保留。", "The worker waits for Guest activity to stop. Confirmed checkpoints remain available.")}
          variant="outline" version={item.version}
          refreshVersion={async () => (await api.read<AgentTask>(path)).version}
          onSubmit={async (_, version) => {
            const op = await api.write<Operation>("POST", path + "/cancel", {}, version);
            setCancelID(op.operation_id);
            await cache.invalidateQueries({ queryKey: key });
          }}
        />} />
        <Section title={t("任务状态", "Task status")} action={<Freshness at={task.dataUpdatedAt} stale={task.isError} />}>
          <Facts items={[
            [t("状态", "Status"), <State value={item.state} />],
            [t("项目", "Project"), <Link className="console-link break-all" to={resource("projects", item.project_id)}>{item.project_id}</Link>],
            [t("业务会话", "Session"), <Link className="console-link break-all" to={resource("sessions", item.session_id)}>{item.session_id}</Link>],
          ]} />
          {cancelID && <div className="mt-3"><DataState query={cancellation}>{(op) => <p className="flex flex-wrap items-center gap-2">
            <Link className="console-link" to={resource("operations", op.operation_id)}>{t("取消操作记录", "Cancellation operation")}</Link>
            <State value={op.state} />
          </p>}</DataState></div>}
        </Section>
        <Section title={t("执行记录", "Runs")}>
          <div className="divide-y">{item.agent_run_ids.map((run) => <AgentRunDetails key={run} id={run} task={item} />)}</div>
        </Section>
      </>;
    }}</DataState>
  </div>;
}

function AgentRunDetails({ id, task }: { id: string; task: AgentTask }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const path = resource("agent-runs", id);
  const key = ["agent-run", actor.tenant_id, id, task.version];
  const run = useQuery({
    queryKey: key, queryFn: ({ signal }) => api.read<AgentRun>(path, signal),
    refetchInterval: ["running", "pending", "cancel_requested"].includes(task.state) ? 1500 : false,
  });
  const prefix = useId();
  const [outcome, setOutcome] = useState<"succeeded" | "failed">("succeeded");
  const [summary, setSummary] = useState("");
  const [checkpoint, setCheckpoint] = useState("");
  async function invalidate() {
    await Promise.all([
      cache.invalidateQueries({ queryKey: ["agent-task", actor.tenant_id, task.task_id] }),
      cache.invalidateQueries({ queryKey: ["agent-tasks", actor.tenant_id] }),
      cache.invalidateQueries({ queryKey: key }),
    ]);
  }
  const refreshVersion = async () => (await api.read<AgentTask>(resource("agent-tasks", task.task_id))).version;
  return <div className="min-w-0 py-4 first:pt-0 last:pb-0"><DataState query={run}>{(item) => <>
    <div className="flex flex-wrap items-center gap-2"><code className="break-all text-xs">{item.agent_run_id}</code><State value={item.state} /></div>
    <Facts items={[
      [t("工作副本", "Workspace"), <Link className="console-link break-all" to={resource("workspaces", item.workspace_id)}>{item.workspace_id}</Link>],
      [t("恢复点", "Checkpoint"), <code className="break-all text-xs">{item.checkpoint_id ?? "—"}</code>],
    ]} />
    {item.result_summary && <p className="break-words whitespace-pre-wrap">{item.result_summary}</p>}
    {item.operation_ids.map((op) => <RunOperation key={op} id={op} />)}
    {actor.role !== "viewer" && task.state !== "cancel_requested" && (
      ["failed", "cancelled"].includes(item.state) ? <ActionDialog
        trigger={t("重试执行", "Retry run")} title={t("重试执行", "Retry run")}
        description={t("从确认的检查点准备一份新的工作副本。", "Prepare a new workspace from the confirmed checkpoint.")}
        variant="outline" version={task.version} refreshVersion={refreshVersion}
        onSubmit={async (_, version) => {
          await api.write<AgentRun>("POST", path + "/retry", {}, version);
          await invalidate();
        }}
      /> : ["pending", "running", "blocked"].includes(item.state) && <ActionDialog
        trigger={t("记录结果", "Record outcome")} title={t("记录结果", "Record outcome")}
        description={t("成功结果需有已结束的 Guest 命令和确认的检查点。", "A successful outcome requires completed Guest execution and a confirmed checkpoint.")}
        variant="outline" version={task.version} refreshVersion={refreshVersion}
        fields={<>
          <Label htmlFor={prefix + "-outcome"}>{t("执行结果", "Outcome")}</Label>
          <select id={prefix + "-outcome"} value={outcome} onChange={(event) => setOutcome(event.target.value as typeof outcome)}>
            <option value="succeeded">{t("成功", "Succeeded")}</option><option value="failed">{t("失败", "Failed")}</option>
          </select>
          <Label htmlFor={prefix + "-summary"}>{t("结果说明", "Summary")}</Label>
          <textarea id={prefix + "-summary"} className="min-h-20 rounded-md border bg-background px-3 py-2"
            value={summary} onChange={(event) => setSummary(event.target.value)} maxLength={16384} required />
          <Label htmlFor={prefix + "-checkpoint"}>{t("检查点 ID（可选）", "Checkpoint ID (optional)")}</Label>
          <Input id={prefix + "-checkpoint"} value={checkpoint} onChange={(event) => setCheckpoint(event.target.value)} maxLength={128} />
        </>}
        onSubmit={async (_, version) => {
          await api.write<AgentRun>("POST", path + "/finish", {
            state: outcome, result_summary: summary.trim(), checkpoint_id: checkpoint.trim() || undefined,
          }, version);
          await invalidate();
        }}
      />
    )}
  </>}</DataState></div>;
}

function RunOperation({ id }: { id: string }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const op = useOperation(id);
  const executionID = op.data?.resource_id?.startsWith("exec_") ? op.data.resource_id : "";
  const [showOutput, setShowOutput] = useState(false);
  const result = useQuery({
    queryKey: ["execution", actor.tenant_id, executionID],
    queryFn: ({ signal }) => api.read<Execution>(resource("executions", executionID), signal),
    enabled: showOutput && !!executionID,
    refetchInterval: op.data?.state === "running" ? 1500 : false,
  });
  return <DataState query={op}>{(item) => <>
    <div className="flex flex-wrap items-center gap-2 text-sm">
      <Link className="console-link break-all" to={resource("operations", id)}>{id}</Link><State value={item.state} />
      {executionID && <Button type="button" size="sm" variant="outline" onClick={() => setShowOutput((value) => !value)} aria-expanded={showOutput}>
        {showOutput ? t("收起输出", "Hide output") : t("查看输出", "View output")}
      </Button>}
    </div>
    {showOutput && executionID && <DataState query={result}>{(log) => <div className="grid gap-2">
      <Facts items={[[t("退出码", "Exit code"), log.exit_code ?? "—"], [t("状态", "Status"), <State value={log.state} />]]} />
      {log.stdout && <pre className="max-h-64 overflow-auto rounded border p-2 text-xs">{log.stdout}</pre>}
      {log.stderr && <pre className="max-h-64 overflow-auto rounded border p-2 text-xs text-destructive">{log.stderr}</pre>}
      {log.output_truncated && <p className="text-xs text-muted-foreground">{t("输出已截断。", "Output was truncated.")}</p>}
    </div>}</DataState>}
  </>}</DataState>;
}
