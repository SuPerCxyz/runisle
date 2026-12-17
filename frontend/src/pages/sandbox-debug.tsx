import { useId, useState } from "react";
import { useSearchParams } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, ErrorPanel, Facts, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ApiError, queryPath, resource, type Operation, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useOperation } from "./operations";

type Adapter = "delve" | "debugpy";
type Breakpoint = { path: string; line: number };
type DebugView = {
  debug_session_id: string;
  sandbox_id: string;
  workspace_id: string;
  state: "starting" | "running" | "paused" | "stopped" | "failed";
  adapter: Adapter;
  last_event?: string;
  stack_frames?: { frame_id: number; name: string; path?: string; line?: number }[];
  variables?: { name: string; value: string; type?: string }[];
  truncated?: boolean;
};

function debugPoints(raw: string): Breakpoint[] | null {
  const lines = raw.split(/\r?\n/).map((line) => line.trim()).filter(Boolean);
  if (lines.length > 1000) return null;
  const points: Breakpoint[] = [];
  for (const line of lines) {
    const pair = /^(.+):([1-9]\d*)$/.exec(line);
    if (!pair || Number(pair[2]) > 2_147_483_647) return null;
    points.push({ path: pair[1], line: Number(pair[2]) });
  }
  return points;
}

function BreakpointFields({ value, onChange }: { value: string; onChange: (value: string) => void }) {
  const { t } = usePreferences();
  const field = useId();
  return <div className="grid gap-2">
    <Label htmlFor={field}>{t("断点（每行相对路径:行号）", "Breakpoints (relative path:line per line)")}</Label>
    <textarea id={field} value={value} onChange={(event) => onChange(event.target.value)} maxLength={65_536}
      className="min-h-24 w-full rounded-md border bg-background p-3 font-mono text-sm" />
    {debugPoints(value) === null && <p role="alert" className="text-sm text-destructive">
      {t("请输入相对路径和大于零的行号。", "Enter a relative path and a positive line number.")}
    </p>}
  </div>;
}

export default function SandboxDebug({ sandbox, adapters }: { sandbox: Sandbox; adapters: Adapter[] }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [search, setSearch] = useSearchParams();
  const cache = useQueryClient();
  const form = useId();
  const id = search.get("debug") ?? "";
  const path = resource("debug-sessions", id);
  const [adapter, setAdapter] = useState<Adapter | "">("");
  const [program, setProgram] = useState("");
  const [cwd, setCwd] = useState(".");
  const [args, setArgs] = useState("[]");
  const [points, setPoints] = useState("");
  const [selection, setSelection] = useState<{ session: string; frame: number } | null>(null);
  const inspect = selection?.session === id ? selection.frame : null;
  const [stopping, setStopping] = useState("");
  const stopOperation = useOperation(stopping);
  const chosen = adapter || adapters[0] || "";
  const workspace = sandbox.workspace_ids[0];
  const queryKey = ["debug-session", actor.tenant_id, actor.user_id, sandbox.sandbox_id, id];
  const query = useQuery({
    queryKey: [...queryKey, inspect],
    gcTime: 0,
    queryFn: async ({ signal }) => {
      const value = await api.read<DebugView>(queryPath(path, { include_variables: inspect === null ? undefined : "true",
        frame_id: inspect ?? undefined }), signal);
      if (value.sandbox_id !== sandbox.sandbox_id) throw new ApiError(404, "NOT_FOUND", t("当前沙箱中没有此会话。", "This sandbox has no such session."));
      return value;
    },
    enabled: actor.role !== "viewer" && Boolean(id),
    refetchInterval: (entry) => entry.state.data?.state === "stopped" ||
      (entry.state.data?.state === "failed" && (!stopping || stopOperation.data?.state === "failed")) ? false : 1_250,
  });
  const mutate = useMutation({
    mutationFn: (action: string) => api.write<DebugView>("POST", path + "/actions", {
      action, breakpoints: action === "set_breakpoints" ? debugPoints(points) : undefined,
    }),
    onSuccess: async () => {
      // Resuming invalidates frame IDs. Refresh only the stack after stepping.
      setSelection(null);
      await cache.invalidateQueries({ queryKey: [...queryKey, null] });
    },
  });
  // A step from another client retires the selected frame. Recover the
  // current stack without retrying a stale variable request indefinitely.
  if (selection && (selection.session !== id ||
    query.error instanceof ApiError && query.error.code === "INVALID_DEBUG_STATE" ||
    query.data && query.data.state !== "paused")) {
    setSelection(null);
  }
  const allowed = actor.role !== "viewer";
  if (!allowed || !id && !adapters.length) return null;
  const canStart = Boolean(workspace && chosen && sandbox.state === "RUNNING" && sandbox.guest_agent_ready);
  const current = query.data;
  const active = current && !["stopped", "failed"].includes(current.state);
  const expired = current?.last_event === "expired";
  const awaitingStop = Boolean(stopping && (!stopOperation.data || ["pending", "running", "cancel_requested"].includes(stopOperation.data.state)));
  const run = (action: string) => {
    if (action !== "set_breakpoints" || debugPoints(points) !== null) mutate.mutate(action);
  };
  return <Section title={t("Guest 调试", "Guest debugger")} action={!active && canStart && <ActionDialog
    trigger={t("启动调试", "Start debugger")} title={t("启动 Guest 调试", "Start Guest debugger")}
    description={t("使用当前工作副本中的程序。Delve 需要已编译的 Go 可执行文件。", "Select a program in the attached workspace. Delve requires a compiled Go executable.")}
    submitDisabled={!program.trim() || !cwd.trim() || debugPoints(points) === null}
    fields={<>
      <Label htmlFor={form + "-adapter"}>{t("调试适配器", "Debug adapter")}</Label>
      <select id={form + "-adapter"} value={chosen} onChange={(event) => setAdapter(event.target.value as Adapter)}>
        {adapters.map((name) => <option key={name} value={name}>{name === "delve" ? "Go / Delve" : "Python / debugpy"}</option>)}
      </select>
      <Label htmlFor={form + "-program"}>{t("程序相对路径", "Relative program path")}</Label>
      <Input id={form + "-program"} required maxLength={4096} value={program} onChange={(event) => setProgram(event.target.value)} />
      <Label htmlFor={form + "-cwd"}>{t("工作目录相对路径", "Relative working directory")}</Label>
      <Input id={form + "-cwd"} required maxLength={4096} value={cwd} onChange={(event) => setCwd(event.target.value)} />
      <Label htmlFor={form + "-args"}>{t("程序参数（JSON 字符串数组）", "Program arguments (JSON string array)")}</Label>
      <Input id={form + "-args"} maxLength={65536} value={args} onChange={(event) => setArgs(event.target.value)} />
      <BreakpointFields value={points} onChange={setPoints} />
    </>}
    onSubmit={async () => {
      let values: unknown;
      try { values = JSON.parse(args); } catch { values = undefined; }
      if (!Array.isArray(values) || values.some((value) => typeof value !== "string")) {
        throw new ApiError(400, "INVALID_ARGUMENT", t("参数应是 JSON 字符串数组。", "Arguments must be a JSON array of strings."));
      }
      const created = await api.write<DebugView>("POST", resource("sandboxes", sandbox.sandbox_id) + "/debug-sessions", {
        workspace_id: workspace, adapter: chosen, program: program.trim(), args: values, working_dir: cwd.trim(), breakpoints: debugPoints(points),
      });
      setSelection(null);
      setStopping("");
      setSearch((previous) => { const next = new URLSearchParams(previous); next.set("debug", created.debug_session_id); return next; });
    }} />}>
    {id && <DataState query={query}>{(view) => <>
      <Facts items={[
        [t("状态", "State"), <State value={view.state} />],
        [t("调试适配器", "Debug adapter"), view.adapter],
        [t("最近事件", "Latest event"), view.last_event ?? "—"],
      ]} />
      {expired && <p role="status" className="mt-2 text-sm">{t("调试已到期。停止调试可核实进程回收结果。", "Debugging expired. Stop the session to verify process cleanup.")}</p>}
      {(active || expired) && <div className="mt-3 flex flex-wrap gap-2">
        {view.state === "running" && <Button variant="outline" onClick={() => run("pause")} disabled={mutate.isPending || awaitingStop}>{t("中断执行", "Pause program")}</Button>}
        {view.state === "paused" && <>
          <Button variant="outline" onClick={() => run("continue")} disabled={mutate.isPending || awaitingStop}>{t("继续执行", "Continue program")}</Button>
          <Button variant="outline" onClick={() => run("next")} disabled={mutate.isPending || awaitingStop}>{t("单步跳过", "Step over")}</Button>
          <Button variant="outline" onClick={() => run("step_in")} disabled={mutate.isPending || awaitingStop}>{t("单步进入", "Step in")}</Button>
          <Button variant="outline" onClick={() => run("step_out")} disabled={mutate.isPending || awaitingStop}>{t("单步退出", "Step out")}</Button>
        </>}
        {active && <ActionDialog trigger={t("编辑断点", "Edit breakpoints")} title={t("设置断点", "Set breakpoints")}
          variant="outline" description={t("替换当前会话的断点列表。", "Replace the breakpoints for this debug session.")}
          fields={<BreakpointFields value={points} onChange={setPoints} />} disabled={mutate.isPending || awaitingStop}
          submitDisabled={debugPoints(points) === null}
          onSubmit={async () => { await mutate.mutateAsync("set_breakpoints"); }} />}
        <ActionDialog trigger={t("停止调试", "Stop debugger")} title={t("停止调试", "Stop debugger")}
          variant="outline" description={t("结束调试会话并回收相关 Guest 进程。", "Stop the session and reap its Guest processes.")}
          disabled={awaitingStop} onSubmit={async () => {
            const operation = await api.write<Operation>("DELETE", path);
            setStopping(operation.operation_id);
            await cache.invalidateQueries({ queryKey });
          }} />
      </div>}
      {stopOperation.data && <p role="status" className="mt-2 text-sm">{t("清理状态", "Cleanup status")} <State value={stopOperation.data.state} /></p>}
      {mutate.error && <ErrorPanel error={mutate.error} />}
      {view.stack_frames?.length ? <ul className="mt-3 divide-y" aria-label={t("调用栈", "Call stack")}>
        {view.stack_frames.map((frame) => <li key={frame.frame_id} className="flex flex-wrap items-center gap-2 py-2">
          <code className="break-all text-xs">{frame.name}</code>
          {frame.path && <><code className="break-all text-xs">{frame.path}:{frame.line}</code>
            <Button variant="outline" size="sm" onClick={() => setSelection({ session: id, frame: frame.frame_id })}>{t("查看局部变量", "Inspect local variables")}</Button></>}
        </li>)}
      </ul> : null}
      {view.variables?.length ? <ul className="mt-3 divide-y" aria-label={t("局部变量", "Local variables")}>
        {view.variables.map((variable, index) => <li key={variable.name + index} className="break-all py-1 font-mono text-xs">
          {variable.name} = {variable.value}
        </li>)}
      </ul> : null}
      {view.truncated && <p className="mt-2 text-sm text-muted-foreground">{t("部分栈帧或变量已截断。", "Some stack frames or variables were truncated.")}</p>}
    </>}</DataState>}
  </Section>;
}
