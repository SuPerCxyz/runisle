import { useEffect, useRef, useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { Download, File, LoaderCircle, RefreshCw, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { ActionDialog } from "@/components/action-dialog";
import { Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Freshness, PageHeading, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { ApiError, artifactFilename, queryPath, type Page, type SandboxArtifact } from "@/lib/api";
import { formatArtifactBytes, MAX_SANDBOX_ARTIFACT_BYTES } from "@/lib/artifacts";
import { useApi, usePreferences } from "@/lib/context";

export const artifactURL = "/sandboxes?view=artifacts";

export function ArtifactIndex() {
  const { t } = usePreferences();
  return <div className="page">
    <Link to="/sandboxes" className="console-link w-fit">{t("全部沙箱", "All sandboxes")}</Link>
    <ArtifactList />
  </div>;
}

export function ArtifactList({ sandboxID }: { sandboxID?: string }) {
  const { t } = usePreferences();
  const { api, actor } = useApi();
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const [notice, setNotice] = useState(false);
  const [activeDownload, setActiveDownload] = useState<string>();
  const query = useQuery({
    queryKey: ["sandbox-artifacts", actor.tenant_id, actor.user_id, sandboxID, cursor],
    queryFn: ({ signal }) => api.read<Page<SandboxArtifact>>(queryPath("/sandbox-artifacts",
      { sandbox_id: sandboxID, cursor, limit: 10 }), signal),
    gcTime: 0, retry: false, refetchInterval: 30_000, refetchOnWindowFocus: "always",
  });
  const usage = useQuery({
    queryKey: ["sandbox-artifact-usage", actor.tenant_id, actor.user_id],
    queryFn: ({ signal }) => api.sandboxArtifactUsage(signal),
    gcTime: 0, retry: false, refetchInterval: 30_000, refetchOnWindowFocus: "always",
  });
  // The server filters deleted or expired exports. Client clocks may be ahead or behind.
  const reload = () => {
    void query.refetch();
    void usage.refetch();
  };
  const refresh = () => {
    setNotice(false);
    reload();
  };
  useEffect(() => {
    if (activeDownload && query.data && !query.data.items.some((item) => item.artifact_id === activeDownload)) {
      setActiveDownload(undefined);
    }
  }, [activeDownload, query.data]);

  const title = t("已导出产物", "Exported artifacts");
  const maxSize = formatArtifactBytes(MAX_SANDBOX_ARTIFACT_BYTES);
  const description = t(`由 Agent 显式保存，单件最大 ${maxSize}；账户产物空间内默认长期保存。仅本人可下载和删除。`,
    `Saved explicitly by the agent. Each file can be up to ${maxSize} and is kept long-term within the account artifact quota. Only the owner can download or delete it.`);
  const action = <div className="page-tools">
    <Freshness at={query.dataUpdatedAt} stale={query.isError} />
    <Button type="button" size="icon" variant="ghost" aria-label={t("刷新产物", "Refresh artifacts")} title={t("刷新产物", "Refresh artifacts")}
      onClick={refresh} disabled={query.isFetching}>
      <RefreshCw className={query.isFetching ? "motion-safe:animate-spin" : ""} />
    </Button>
  </div>;
  const usageSummary = <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 rounded-md border bg-muted/30 px-3 py-2 text-sm" role="status"
    aria-label={t("账户产物空间", "Account artifact storage")}>
    {usage.isError ? <div className="min-w-0 flex-1"><ErrorPanel error={usage.error} retry={() => void usage.refetch()} /></div> :
      usage.data ? <>
        <span>
          {t("账户产物空间", "Account artifact storage")} · {t("已使用", "Used")}{" "}
          <strong className="tabular-nums" title={`${usage.data.used_bytes} B`}>{formatArtifactBytes(usage.data.used_bytes)}</strong>
          {" / "}
          <span className="tabular-nums" title={`${usage.data.quota_bytes} B`}>{formatArtifactBytes(usage.data.quota_bytes)}</span>
        </span>
        <span className="text-muted-foreground">
          {t("进行中预留", "Reserved")}{" "}
          <span className="tabular-nums" title={`${usage.data.reserved_bytes} B`}>{formatArtifactBytes(usage.data.reserved_bytes)}</span>
        </span>
        {usage.data.quota_bytes > 0 && <meter className="h-2 min-w-24 flex-1" min={0}
          max={Math.max(1, usage.data.quota_bytes)} value={Math.min(usage.data.used_bytes, usage.data.quota_bytes)}
          aria-label={t("产物空间用量", "Artifact storage usage")} />}
      </> : <span className="text-muted-foreground">{t("正在读取产物空间用量…", "Loading artifact storage usage…")}</span>}
  </div>;
  const rows = <>
    {usageSummary}
    {notice && <p role="status" className="mb-3 text-sm text-muted-foreground">{t("该产物已删除或不可访问。", "The artifact was deleted or is no longer accessible.")}</p>}
    {query.isError ? <ErrorPanel error={query.error} retry={refresh} /> :
      <DataState query={query}>{(page) => {
        return page.items.length ? <ul tabIndex={0} className="record-list divide-y rounded-md border">
          {page.items.map(item => <ArtifactRow key={item.artifact_id} item={item} details={!!sandboxID}
            downloadBlocked={!!activeDownload && activeDownload !== item.artifact_id}
            onDownloadStart={() => setActiveDownload(item.artifact_id)}
            onDownloadEnd={() => setActiveDownload((current) => current === item.artifact_id ? undefined : current)}
            onUnavailable={() => { setNotice(true); reload(); }}
            onDeleted={refresh} />)}
        </ul> : <Empty>{t("暂无可下载的产物。请让 Agent 在沙箱运行时保存所需文件。",
          "No artifacts to download. Ask the agent to save files while the sandbox is running.")}</Empty>;
      }}</DataState>}
    <Pager page={cursors.length + 1} next={query.isError ? null : query.data?.next_cursor ?? null}
      onBack={() => { setNotice(false); setCursors(cursors.slice(0, -1)); }}
      onNext={(next) => { setNotice(false); setCursors([...cursors, next]); }} />
  </>;
  if (sandboxID) return <section aria-label={title} className="min-w-0">
    <Section title={title} description={description} action={action}>{rows}</Section>
  </section>;
  return <>
    <PageHeading title={t("我的产物", "My artifacts")}
      description={t("仅显示本人显式导出且仍有权限的文件。未删除的长期保存产物在沙箱销毁后仍可下载。",
        "Only files you explicitly exported and can still access appear here. Kept artifacts remain downloadable after sandbox destruction unless deleted.")} refresh={false} action={action} />
    <section aria-label={title} className="min-w-0">
      <p className="mb-3 text-muted-foreground">{description}</p>
      {rows}
    </section>
  </>;
}

type DownloadIssue = "unverified" | "gone" | "failed" | "streaming";

function ArtifactRow({ item, details, downloadBlocked, onDownloadStart, onDownloadEnd, onUnavailable, onDeleted }: {
  item: SandboxArtifact;
  details: boolean;
  downloadBlocked: boolean;
  onDownloadStart: () => void;
  onDownloadEnd: () => void;
  onUnavailable: () => void;
  onDeleted: () => void;
}) {
  const { api } = useApi();
  const { t, date } = usePreferences();
  const controller = useRef<AbortController | null>(null);
  const [pending, setPending] = useState(false);
  const [progress, setProgress] = useState<{ loaded: number; total: number }>();
  const [issue, setIssue] = useState<DownloadIssue>();
  useEffect(() => () => controller.current?.abort(), []);
  async function download() {
    if (controller.current || issue === "gone" || downloadBlocked) return;
    const active = new AbortController();
    controller.current = active;
    onDownloadStart();
    setPending(true);
    setIssue(undefined);
    setProgress(undefined);
    let lastUpdate = 0;
    try {
      const result = await api.downloadSandboxArtifact(item, active.signal, (next) => {
        const now = performance.now();
        if (next.loaded === next.total || now - lastUpdate >= 100) {
          lastUpdate = now;
          setProgress(next);
        }
      });
      if (active.signal.aborted || result === "cancelled") return;
      toast.success(result === "saved"
        ? t("校验通过，文件已保存", "Verified. File saved.")
        : t("校验通过，已发起下载", "Verified. Download started."));
    } catch (error) {
      if (active.signal.aborted) return;
      if (error instanceof ApiError && [403, 404, 410].includes(error.status)) {
        setIssue("gone");
        onUnavailable();
      } else if (error instanceof ApiError && error.code === "ARTIFACT_STREAMING_UNSUPPORTED") {
        setIssue("streaming");
      } else if (error instanceof ApiError && ["ARTIFACT_UNVERIFIED", "DIGEST_UNAVAILABLE"].includes(error.code)) {
        setIssue("unverified");
      } else setIssue("failed");
    } finally {
      controller.current = null;
      onDownloadEnd();
      setPending(false);
      setProgress(undefined);
    }
  }
  const filename = artifactFilename(item.filename);
  const bytes = item.size_bytes;
  const percent = progress && progress.total > 0 ? Math.min(100, Math.floor((progress.loaded / progress.total) * 100)) : null;
  const downloadLabel = pending
    ? percent !== null ? t(`下载中 ${percent}%`, `Downloading ${percent}%`) : t("下载中", "Downloading")
    : t("下载", "Download");
  if (issue === "gone") return null;
  return <li className="justify-between">
    <div className="flex min-w-0 items-start gap-3">
      <File className="mt-1 hidden size-5 shrink-0 text-muted-foreground sm:block" aria-hidden />
      <div className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 text-xs text-muted-foreground">
        <div className="flex min-w-0 items-baseline gap-2">
          <strong className="min-w-0 text-sm font-medium text-foreground wrap-anywhere">{filename}</strong>
          <span className="tabular-nums" title={`${bytes} B`}>{formatArtifactBytes(bytes)}</span>
        </div>
        <p className="flex flex-wrap gap-x-4 gap-y-1">
          <span>{t("保存于", "Saved")} <time dateTime={item.created_at}>{date(item.created_at)}</time></span>
          {item.expires_at
            ? <span>{t("到期于", "Expires")} <time dateTime={item.expires_at}>{date(item.expires_at)}</time></span>
            : <span>{t("长期保存", "Kept")}</span>}
        </p>
        {!details && <p className="break-all">{t("项目", "Project")} <code>{item.project_id}</code> · {t("沙箱", "Sandbox")} <code>{item.sandbox_id}</code></p>}
        <p className="break-all">SHA-256 · <code>{item.sha256}</code></p>
        {issue && <p role="alert" className="text-sm text-destructive">
          {issue === "unverified" ? t("无法验证附件完整性，已停止下载。", "Could not verify the file. Download stopped.") :
            issue === "streaming" ? t("此浏览器不支持大文件流式保存，请使用支持文件系统流式保存的 Chromium 浏览器，或改用 MCP 分块读取。",
              "This browser cannot stream large files to disk. Use Chromium with File System Access streaming or read chunks via MCP.") :
              t("下载未完成，请检查连接后重试。", "Download failed. Check your connection and retry.")}
        </p>}
      </div>
    </div>
    <div className="flex flex-wrap items-center justify-end gap-2">
      {pending && <Button type="button" size="sm" variant="outline" onClick={() => controller.current?.abort()}>
        {t("取消", "Cancel")}
      </Button>}
      <Button type="button" size="sm" variant="outline" disabled={pending || downloadBlocked} onClick={() => void download()}>
        {pending ? <LoaderCircle className="motion-safe:animate-spin" /> : <Download />}
        {downloadLabel}
      </Button>
      <ActionDialog variant="destructive" disabled={pending || downloadBlocked}
        trigger={<><Trash2 aria-hidden="true" />{t("删除", "Delete")}</>}
        title={t("删除产物", "Delete artifact")}
        description={t(`永久删除「${filename}」并释放账户产物空间，删除后无法恢复。`,
          `Permanently delete “${filename}” and release account artifact storage. This cannot be undone.`)}
        onSubmit={async () => {
          await api.deleteSandboxArtifact(item.artifact_id);
          toast.success(t("已删除产物并释放配额", "Artifact deleted and quota released."));
          onDeleted();
        }} />
    </div>
  </li>;
}
