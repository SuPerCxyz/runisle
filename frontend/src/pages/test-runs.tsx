import type { ManagedProject } from "@/components/project-access";
import { useEffect, useMemo, useState } from "react";
import { Link, useParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { ApiError, newIdempotencyKey, queryPath, resource, type Page } from "@/lib/api";
import { traceDocument } from "@/lib/test-trace";
import { readPages } from "@/lib/environments";
import { watchTestRun, type Attempt, type Job, type LockedPreview, type TestArtifact, type TestRun } from "@/lib/test-runs";
import { useApi, usePreferences } from "@/lib/context";
import { ActionDialog } from "@/components/action-dialog";
import { Button } from "@/components/ui/button";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { DataState, ErrorPanel, Empty, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Pager } from "@/components/data-table";
import { Field } from "./environment-profiles";
import { ProjectCollection } from "@/components/project-navigation";
import { PreviewPanel } from "./test-plans";

export function ProjectTestRuns() {
  const { id = "" } = useParams();
  return <ProjectCollection projectID={id}>{(project) => <TestRuns key={id} project={project} />}</ProjectCollection>;
}

function TestRuns({ project }: { project: ManagedProject }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [state, setState] = useState("");
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const projectID = project.project_id;
  const query = useQuery({ queryKey: ["test-runs", actor.tenant_id, projectID, state, cursor],
    queryFn: ({ signal }) => api.read<Page<TestRun>>(queryPath("/test-runs", { project_id: projectID, state, cursor, limit: 30 }), signal),
    refetchInterval: (query) => query.state.data?.items.some(watchTestRun) ? 3000 : false });
  return <>
    <PageHeading title={t("测试运行", "Test runs")} description={t("查看测试进度、覆盖结果和产物。", "Inspect test progress, coverage, and artifacts.")} />
    <Section title={t("项目运行记录", "Project test runs")} action={<Freshness at={query.dataUpdatedAt} stale={query.isError} />}>
      <div className="mb-3 w-fit"><Field label={t("运行状态", "Run status")}><select value={state} onChange={(event) => { setState(event.target.value); setCursors([]); }}>
        <option value="">{t("全部", "All")}</option><option value="queued">{t("已排队", "Queued")}</option><option value="running">{t("运行中", "Running")}</option>
        <option value="blocked">{t("受阻", "Blocked")}</option><option value="completed">{t("完成", "Completed")}</option><option value="failed">{t("失败", "Failed")}</option>
        <option value="cancelled">{t("已取消", "Cancelled")}</option>
      </select></Field></div>
      <DataState query={query}>{(page) => <>
        {page.items.length ? <ul className="divide-y rounded-md border">{page.items.map((run) => <li key={run.test_run_id} className="flex min-w-0 flex-wrap items-center justify-between gap-2 p-3">
          <div className="min-w-0"><Link className="console-link font-medium break-all" to={resource("projects", projectID) + resource("test-runs", run.test_run_id)}>{run.test_run_id}</Link>
            <p className="text-xs break-words text-muted-foreground">{date(run.created_at)} · {run.summary.required_passed}/{run.summary.required_total} {t("项必测通过", "required passed")}</p></div>
          <div className="flex flex-wrap gap-2"><State value={run.state} />{run.outcome !== run.state && <State value={run.outcome} />}</div>
        </li>)}</ul> : <Empty>{t("没有符合条件的测试运行。", "No test runs match this status.")}</Empty>}
        <Pager page={cursors.length + 1} next={page.next_cursor} onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
      </>}</DataState>
    </Section>
  </>;
}

export function ProjectTestRunDetail() {
  const { id = "", runID = "" } = useParams();
  return <ProjectCollection projectID={id}>{(project) => <RunDetail key={runID} project={project} runID={runID} />}</ProjectCollection>;
}

function RunDetail({ project, runID }: { project: ManagedProject; runID: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const projectID = project.project_id;
  const path = resource("test-runs", runID);
  const root = resource("projects", projectID);
  const review = useMemo(() => newIdempotencyKey(), [api]);
  const query = useQuery({ queryKey: ["test-run", actor.tenant_id, actor.user_id, review, projectID, runID], gcTime: 0,
    queryFn: ({ signal }) => api.read<TestRun>(queryPath(path, { project_id: projectID }), signal),
    refetchInterval: (observed) => watchTestRun(observed.state.data) ? 1000 : false });
  const locked = useQuery({ queryKey: ["test-run-preview", actor.tenant_id, actor.user_id, review, projectID, runID], gcTime: 0,
    queryFn: ({ signal }) => api.read<LockedPreview>(path + "/preview", signal), enabled: !!query.data });
  const artifacts = useQuery({ queryKey: ["test-run-artifacts", actor.tenant_id, actor.user_id, review, projectID, runID, query.data?.version], gcTime: 0,
    queryFn: ({ signal }) => readPages<TestArtifact>(api, path + "/artifacts", { project_id: projectID }, signal), enabled: !!query.data });
  const [retry, setRetry] = useState<LockedPreview>();
  const canEdit = project.can_write;
  async function refresh() {
    const value = await query.refetch({ throwOnError: true });
    if (!value.data) throw new Error("Missing test run");
    return value.data.version;
  }
  if (query.isError) return <ErrorPanel error={query.error} retry={() => void query.refetch()} />;
  return <DataState query={query}>{(run) => {
    const summary = run.summary;
    const blocked = run.jobs.filter((item) => item.required && item.state === "blocked").length;
    const originalRequired = locked.data?.original_required_total ?? summary.required_total;
    const failed = run.jobs.some((item) => ["failed", "error", "timed_out"].includes(item.state) && item.capability_status === "supported");
    return <>
      <PageHeading title={t("运行详情", "Test run details")} description={runID} action={<>
        {canEdit && (run.state === "queued" || run.state === "running") && <ActionDialog
          title={t("取消测试运行", "Cancel test run")} trigger={t("取消测试运行", "Cancel test run")} variant="outline"
          description={t("停止剩余任务并等待子资源清理确认。", "Stop remaining tasks and wait for resource cleanup confirmation.")}
          version={run.version} refreshVersion={refresh} onSubmit={async (_, version) => {
            await api.write<TestRun>("POST", path + "/cancel", { project_id: projectID }, version);
            await query.refetch();
          }} />}
        {canEdit && !watchTestRun(run) && failed && <ActionDialog title={t("预览失败复跑", "Preview failed cell rerun")} trigger={t("预览失败复跑", "Preview failed cell rerun")}
          variant="outline" description={t("使用原运行锁定的输入复核失败组合。", "Revalidate failed combinations using the original pinned inputs.")}
          version={run.version} refreshVersion={refresh} onSubmit={async (_, version) => {
            setRetry(undefined);
            setRetry(await api.write<LockedPreview>("POST", path + "/retry-previews", undefined, version));
          }} />}
      </>} />
      <Section title={t("运行覆盖", "Run coverage")} action={<div className="flex flex-wrap gap-2"><State value={run.state} />{run.outcome !== run.state && <State value={run.outcome} />}</div>}>
        <Facts className="grid-cols-2" items={[[t("覆盖状态", "Coverage status"), run.coverage_complete === undefined ? "—" : run.coverage_complete ? t("覆盖完整", "Complete coverage") : t("覆盖未完成", "Incomplete coverage")],
          [t("必测通过", "Required passed"), `${summary.required_passed} / ${originalRequired}`],
          [t("必测失败", "Required failed"), summary.required_failed], [t("必测受阻", "Required blocked"), blocked],
          [t("必测取消", "Required cancelled"), summary.required_cancelled], [t("必测跳过", "Required skipped"), summary.required_skipped],
          [t("等待执行", "Required pending"), summary.required_pending], [t("原计划未纳入本次", "Original cells outside this run"), originalRequired - summary.required_total],
          [t("可选失败", "Optional failures"), summary.optional_failed], [t("开始时间", "Started"), date(run.created_at)],
          [t("结束时间", "Finished"), run.finished_at ? date(run.finished_at) : "—"],
          [t("固定计划", "Pinned plan"), <Link className="console-link break-all" to={queryPath(root + resource("test-plans", run.test_plan_id), { revision: run.test_plan_revision_id })}>{run.test_plan_revision_id}</Link>]]} />
        {locked.data?.derived_from_run_id && <p className="mt-3">{t("复跑来源", "Source run")} <Link className="console-link break-all" to={root + resource("test-runs", locked.data.derived_from_run_id)}>{locked.data.derived_from_run_id}</Link></p>}
      </Section>
      {retry && <PreviewPanel preview={retry.preview} projectID={projectID} originalRequired={retry.original_required_total} startAllowed={canEdit} />}
      <Section title={t("每个组合的结果", "Cell results")} action={<Freshness at={query.dataUpdatedAt} stale={query.isError} />}>
        <ul className="divide-y rounded-md border">{run.jobs.map((job) => <JobResult job={job} key={job.job_id}
          selection={locked.data?.preview.cells.find((item) => item.cell_id === job.cell_id)?.selections.map((item) => item.value_id).join(" / ")} />)}</ul>
      </Section>
      <Section title={t("测试产物", "Test artifacts")} action={<Freshness at={artifacts.dataUpdatedAt} stale={artifacts.isError} />}>
        {artifacts.isError ? <ErrorPanel error={artifacts.error} retry={() => void artifacts.refetch()} /> : <DataState query={artifacts}>{(items) => items.length ? <ul className="divide-y rounded-md border">
          {items.map((artifact) => <ArtifactRow key={artifact.artifact_id} path={path} artifact={artifact} />)}
        </ul> : <Empty>{t("暂无可下载的产物。", "No artifacts are available for download.")}</Empty>}</DataState>}
      </Section>
      <DataState query={locked}>{(fixed) => <PreviewPanel preview={fixed.preview} originalRequired={fixed.original_required_total} projectID={projectID} startAllowed={false} />}</DataState>
    </>;
  }}</DataState>;
}

function JobResult({ job, selection }: { job: Job; selection?: string }) {
  const { t } = usePreferences();
  return <li className="min-w-0 p-3"><details>
    <summary className="cursor-pointer break-words"><span className="mr-3 font-medium">{selection || t("默认组合", "Default combination")}</span>
      <span className="mr-2 inline-block">{job.required ? t("必测", "Required") : t("可选", "Optional")}</span><State value={job.state} />
      {job.flaky && <span className="ml-2 text-muted-foreground">{t("重试后通过", "Passed after retry")}</span>}</summary>
    {job.error_code && <p className="mt-2 text-xs break-all">{job.error_code}</p>}
    {job.attempts.length ? <ol className="mt-2 grid gap-2">{job.attempts.map((entry) => <AttemptRow key={entry.attempt_id} entry={entry} />)}</ol> :
      <p className="mt-2 text-muted-foreground">{t("此组合没有执行记录。", "This cell has no execution attempts.")}</p>}
  </details></li>;
}

function AttemptRow({ entry }: { entry: Attempt }) {
  const { t, date } = usePreferences();
  return <li className="min-w-0 rounded-md border p-3">
    <p className="mb-2 flex flex-wrap items-center gap-2"><strong>{t(`尝试 ${entry.attempt_number}`, `Attempt ${entry.attempt_number}`)}</strong> <State value={entry.state} /></p>
    <Facts items={[[t("实测浏览器", "Observed browsers"), entry.observed_browsers.map((item) => `${item.brand} ${item.version} (${item.browser_os.family} ${item.browser_os.version})`).join(" · ") || "—"],
      [t("退出码", "Exit code"), entry.exit_code ?? "—"], [t("清理状态", "Cleanup"), <State value={entry.cleanup.state} />],
      [t("开始时间", "Started"), entry.started_at ? date(entry.started_at) : "—"], [t("结束时间", "Finished"), entry.finished_at ? date(entry.finished_at) : "—"],
      [t("测试分片", "Test shard"), entry.coverage ? `${entry.coverage.shard.index} / ${entry.coverage.shard.count}` : "—"],
      [t("框架重试次数", "Framework retries"), entry.framework_retry_count],
      [t("覆盖清单", "Coverage inventory"), <code className="break-all text-xs">{entry.coverage?.test_inventory_sha256 ?? "—"}</code>]]} />
    {entry.cleanup.reason && <p className="mt-2 text-muted-foreground">{entry.cleanup.reason}</p>}
    <div className="mt-2 flex flex-wrap gap-2">{entry.component_workspaces.map((item) => <Link className="console-link break-all" key={item.workspace_id} to={resource("workspaces", item.workspace_id)}>{item.component_key} / {item.workspace_id}</Link>)}</div>
  </li>;
}

const artifactSuffix: Record<string, string> = { screenshot: ".png", environment_proof: ".json", junit: ".xml", html_report: ".html",
  coverage: ".json", stdout: ".txt", stderr: ".txt", trace: ".zip", video: ".webm" };

function ArtifactRow({ path, artifact }: { path: string; artifact: TestArtifact }) {
  const { api } = useApi();
  const { t, date } = usePreferences();
  const until = Date.parse(artifact.expires_at ?? "");
  const [now, setNow] = useState(Date.now);
  const expired = !Number.isFinite(until) || until <= now;
  useEffect(() => {
    if (expired) return;
    const timer = setTimeout(() => setNow(Date.now()), Math.min(2_000_000_000, Math.max(1, until - Date.now() + 1)));
    return () => clearTimeout(timer);
  }, [expired, now, until]);
  const url = path + resource("artifacts", artifact.artifact_id);
  const suffix = artifactSuffix[artifact.kind] ?? "";
  const labels: Record<string, string> = { junit: t("JUnit 报告", "JUnit report"), html_report: t("HTML 报告", "HTML report"),
    coverage: t("用例覆盖", "Case coverage"), stdout: t("浏览器控制台", "Browser console"), stderr: t("浏览器警告和错误", "Browser warnings and errors"),
    trace: t("Playwright 追踪", "Playwright trace"), video: t("浏览器录像", "Browser video") };
  let kind = labels[artifact.kind] ?? artifact.kind;
  if (artifact.artifact_id.startsWith("merged-")) kind = t("分片汇总", "Merged shards") + " · " + kind;
  return <li className="flex min-w-0 flex-wrap items-center justify-between gap-3 p-3">
    <div className="min-w-0"><p className="font-medium">{kind} · {artifact.size_bytes} B</p>
      <p className="text-xs break-all text-muted-foreground">{artifact.sha256}</p>
      <p className="text-xs break-all text-muted-foreground">{artifact.cell_id} / {artifact.attempt_id}</p>
      <p className="text-xs text-muted-foreground">{artifact.expires_at ? `${t("到期", "Expires")} ${date(artifact.expires_at)}` : "—"}</p></div>
    <div className="flex flex-wrap gap-2">
      {expired ? <State value="expired" /> : <ArtifactPreview path={url} title={kind} artifact={artifact} />}
      {!expired && <ActionDialog title={t("下载测试产物", "Download test artifact")} trigger={t("下载", "Download")} variant="outline"
        description={t("按项目访问权限和保留期提供下载。", "Download requires project access and is subject to retention.")}
        onSubmit={async () => { await api.download(url, artifact.artifact_id + suffix, undefined, artifact); }} />}
    </div>
  </li>;
}

type PreviewProps = { path: string; title: string; artifact: TestArtifact };

function ArtifactPreview({ path, title, artifact }: PreviewProps) {
  const { t } = usePreferences();
  const [open, setOpen] = useState(false);
  const kind = artifact.kind;
  const log = kind === "stdout" || kind === "stderr";
  const trigger = log ? t("查看日志", "View log") : kind === "trace" ? t("查看追踪", "View trace") :
    kind === "html_report" ? t("预览 HTML 报告", "Preview HTML report") :
    kind === "coverage" ? t("查看覆盖", "View coverage") :
    kind === "environment_proof" ? t("采集状态", "Capture status") : undefined;
  if (!trigger || (kind === "trace" && artifact.redaction_state !== "redacted")) return null;
  const heading = log ? title : trigger;
  return <Dialog open={open} onOpenChange={setOpen}>
    <DialogTrigger asChild><Button type="button" variant="outline">{trigger}</Button></DialogTrigger>
    <DialogContent className="sm:max-w-3xl">
      <DialogHeader><DialogTitle>{heading}</DialogTitle><DialogDescription>
        {kind === "trace" ? t("仅展示已脱敏的动作、耗时和完成状态。", "Only sanitized actions, durations and completion status are shown.") :
          t("按项目权限和保留期读取已校验的产物。", "Access requires project permission and a retained artifact.")}
      </DialogDescription></DialogHeader>
      {open && <PreviewBody path={path} title={heading} artifact={artifact} />}
    </DialogContent>
  </Dialog>;
}

function PreviewBody({ path, title, artifact }: PreviewProps) {
  const { api, actor } = useApi();
  const { language } = usePreferences();
  const framed = artifact.kind === "trace" || artifact.kind === "html_report";
  const review = useMemo(() => newIdempotencyKey(), [api]);
  const preview = useQuery<string>({ queryKey: ["test-artifact-preview", actor.tenant_id, actor.user_id, review, path, artifact.sha256, language],
    gcTime: 0, retry: false, refetchOnWindowFocus: "always", refetchInterval: (state) => state.state.status === "success" ? 5000 : false,
    queryFn: async ({ signal }) => {
      const file = await api.verifiedTestArtifact(path, artifact, signal);
      if (file.type === "application/zip" && artifact.kind === "trace") return traceDocument(file, language === "zh-CN");
      if (artifact.kind === "html_report" && file.type.startsWith("text/html") && file.size <= 65536) return file.text();
      if (artifact.kind === "environment_proof" && file.type === "application/json") {
        return captureStatus(await file.text(), language === "zh-CN");
      }
      if (artifact.kind === "coverage" && file.type === "application/json" && file.size <= 65536) return JSON.stringify(JSON.parse(await file.text()), null, 2);
      if (!framed && file.type.startsWith("text/plain") && file.size <= 131072) return file.text();
      throw new ApiError(422, "ARTIFACT_UNVERIFIED", "Unexpected preview format.");
    } });
  if (preview.isError) return <ErrorPanel error={preview.error} retry={() => void preview.refetch()} />;
  return <DataState query={preview}>{(content) => framed ?
    <iframe title={title} sandbox="" referrerPolicy="no-referrer" srcDoc={content} className="h-[60dvh] w-full rounded-md border" /> :
    <pre tabIndex={0} className="max-h-[60dvh] overflow-auto whitespace-pre-wrap break-all rounded-md border p-4 text-xs">{content}</pre>
  }</DataState>;
}

function captureStatus(text: string, chinese: boolean) {
  const records: unknown = JSON.parse(text)?.browser_captures;
  const t = (zh: string, en: string) => chinese ? zh : en;
  const missing = t("此证据不含采集记录。", "This proof contains no capture records.");
  if (!Array.isArray(records) || !records.length || records.length > 4) return missing;
  const reasons = new Map([
    ["WEBDRIVER_LOGS_UNAVAILABLE", t("远端驱动未提供浏览器日志", "The driver did not provide browser logs")],
    ["NO_BROWSER_OUTPUT", t("浏览器无输出", "No browser output")],
    ["REDACTION_UNAVAILABLE", t("未能安全脱敏", "Could not sanitize the capture")],
    ["ARTIFACT_SIZE_LIMIT", t("超过产物大小限制", "Exceeded the artifact size limit")],
    ["CAPTURE_UNAVAILABLE", t("无法采集", "Capture unavailable")],
  ]);
  return records.map((item) => {
    if (!["stdout", "stderr", "trace", "video"].includes(item?.kind)) return missing;
    const captured = item.unavailable_reason === undefined && Number.isSafeInteger(item.size_bytes) &&
      item.size_bytes > 0 && item.size_bytes <= 1024 * 1024 && /^[a-f0-9]{64}$/.test(item.sha256);
    return item.kind + " · " + (captured ? t("已采集", "Captured") : reasons.get(item.unavailable_reason) ?? missing);
  }).join("\n");
}
