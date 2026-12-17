import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Facts, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { queryPath, resource, watchOperation, type Operation, type Page, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useOperation } from "./operations";

type Sample = {
  source: string; stale: boolean; observed_at: string; cpu_percent: number | null;
  disk_used_bytes: number; memory_bytes: number;
};
type Process = { pid: number; state: string; execution_id?: string };
type Log = { event_id: string; type: string; message: string; operation_id?: string; occurred_at: string };

function mib(bytes: number) { return (bytes / 1048576).toFixed(1) + " MiB"; }

export function GuestInspection({ path, version, native }: { path: string; version: number; native: boolean }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [source, setSource] = useState("lifecycle");
  const [cursor, setCursor] = useState("");
  const [termination, setTermination] = useState("");
  const op = useOperation(termination);
  const key = [actor.tenant_id, actor.user_id, path];
  const metrics = useQuery({
    queryKey: ["guest-metrics", ...key],
    queryFn: ({ signal }) => api.read<Page<Sample>>(path + "/metrics", signal), enabled: native, refetchInterval: 10000,
  });
  const processes = useQuery({
    queryKey: ["guest-processes", ...key],
    queryFn: ({ signal }) => api.read<Page<Process>>(path + "/processes?limit=200", signal), enabled: native, refetchInterval: 2000,
  });
  const logs = useQuery({
    queryKey: ["guest-logs", ...key, source, cursor],
    queryFn: ({ signal }) => api.read<Page<Log>>(queryPath(path + "/logs", { source, cursor, limit: 30 }), signal),
  });
  return <div className="grid min-w-0 gap-3">
    {native && <>
      <DataState query={metrics}>{({ items }) => items.map((sample) => <Facts key={sample.observed_at} items={[
        [t("采样来源", "Sample source"), sample.source],
        [t("采样时间", "Observed"), date(sample.observed_at) + (sample.stale ? t("（已过期）", " (stale)") : "")],
        ["CPU", sample.cpu_percent == null ? t("无数据", "Unavailable") : sample.cpu_percent.toFixed(1) + "%"],
        [t("已用内存", "Memory in use"), mib(sample.memory_bytes)],
        [t("工作盘用量", "Workspace disk use"), mib(sample.disk_used_bytes)],
      ]} />)}</DataState>
      <h4 className="font-medium">{t("Guest 作业进程", "Guest job processes")}</h4>
      {termination && <DataState query={op}>{(receipt) => <div className="flex flex-wrap items-center gap-2">
        <Link className="console-link" to={resource("operations", termination)}>{t("执行操作", "Execution operation")}</Link>
        <State value={receipt.state} />
        {receipt.error_message && <span role="alert">{receipt.error_message}</span>}
      </div>}</DataState>}
      <DataState query={processes}>{({ items }) => !items.length
        ? <Empty>{t("当前没有运行中的 Guest 作业。", "No Guest jobs running.")}</Empty>
        : <ul className="divide-y">{items.map((process) =>
          <li key={process.pid} className="flex flex-wrap items-center gap-3 py-2">
            <code>PID {process.pid}</code><State value={process.state} />
            {process.execution_id && <code className="min-w-0 flex-1 break-all text-xs">{process.execution_id}</code>}
            {actor.role === "admin" && process.execution_id && <ActionDialog
              variant="destructive" trigger={t("终止进程组", "Kill process group")}
              title={t("终止整个执行任务", "Kill the entire execution")}
              description={t("这会结束以下执行 ID 的全部进程。", "All processes of this execution will stop. ") + process.execution_id}
              disabled={processes.isError || !!termination && (!op.data || watchOperation(op.data))}
              version={version} refreshVersion={async () => (await api.read<Sandbox>(path)).version}
              onSubmit={async (_, expected) => {
                const receipt = await api.write<Operation>("POST", path + "/processes/kill", {
                  pid: process.pid, execution_id: process.execution_id, signal: "KILL",
                }, expected);
                setTermination(receipt.operation_id);
              }} />}
          </li>)}</ul>}</DataState>
    </>}
    <div className="flex flex-wrap items-center gap-2">
      <h4 className="mr-auto font-medium">{t("状态日志", "Status logs")}</h4>
      {["lifecycle", "execution"].map((value) =>
        <Button key={value} size="sm" variant={source === value ? "secondary" : "outline"} aria-pressed={source === value}
          onClick={() => { setSource(value); setCursor(""); }}>
          {value === "lifecycle" ? t("生命周期日志", "Lifecycle logs") : t("执行日志", "Execution logs")}
        </Button>)}
      <Button size="sm" variant="outline" disabled={logs.isFetching} onClick={() => void logs.refetch()}>{t("刷新日志", "Reload logs")}</Button>
    </div>
    <DataState query={logs}>{({ items, next_cursor }) => <>
      {items.length ? <ol className="max-h-72 divide-y overflow-auto">
        {items.map((entry) => <li key={entry.event_id} className="flex flex-wrap items-center gap-2 py-2 text-xs">
          <time dateTime={entry.occurred_at}>{date(entry.occurred_at)}</time>
          <code className="break-all">{entry.type}</code>
          <State value={entry.message} />
          {entry.operation_id && <Link className="console-link" to={resource("operations", entry.operation_id)}>{t("操作详情", "Operation details")}</Link>}
        </li>)}
      </ol> : <Empty>{t("暂无日志。", "No logs yet.")}</Empty>}
      <div className="flex gap-2">
        {cursor && <Button size="sm" variant="outline" onClick={() => setCursor("")}>{t("返回首页", "First page")}</Button>}
        {next_cursor && <Button size="sm" variant="outline" onClick={() => setCursor(next_cursor)}>{t("下一页", "Next page")}</Button>}
      </div>
    </>}</DataState>
  </div>;
}
