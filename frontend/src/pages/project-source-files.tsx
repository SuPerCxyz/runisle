import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { DataState, Empty } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { resource, type ManifestFile, type ProjectRevision } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type SourceManifest = { files: ManifestFile[]; tombstones: string[] };
const pageSize = 25;

export function ProjectSourceFiles({ projectID, revisionID, source }: {
  projectID: string; revisionID: string; source: ProjectRevision["items"][number];
}) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [open, setOpen] = useState(false);
  const [filter, setFilter] = useState("");
  const [page, setPage] = useState(0);
  const sourceID = source.project_repository_id ?? source.project_source_id;
  const manifest = useQuery({
    queryKey: ["project-source", actor.tenant_id, projectID, revisionID, sourceID],
    enabled: open && !!sourceID,
    queryFn: ({ signal }) => api.read<SourceManifest>(
      resource("projects", projectID) + resource("revisions", revisionID) + resource("sources", sourceID!), signal),
  });
  return <div className="mt-3 grid min-w-0 gap-2 border-t pt-3">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <p className="min-w-0 break-all text-xs"><code>{source.mount_path || "/"}</code> · {source.source_type} · <code>{source.source_revision_id}</code></p>
      {sourceID && <Button type="button" size="sm" variant="outline" aria-expanded={open} onClick={() => setOpen(!open)}>
        {t("查看来源文件", "View source files")}
      </Button>}
    </div>
    {open && <DataState query={manifest}>{(saved) => {
      const search = filter.trim().toLowerCase();
      const files = (saved.files ?? []).filter((file) => file.path.toLowerCase().includes(search));
      const deleted = (saved.tombstones ?? []).filter((path) => path.toLowerCase().includes(search));
      const total = files.length + deleted.length;
      const offset = page * pageSize;
      const visible = files.slice(offset, offset + pageSize);
      const removed = deleted.slice(Math.max(0, offset - files.length), Math.max(0, offset + pageSize - files.length));
      return <>
        <label className="grid gap-1">{t("筛选文件路径", "Filter file paths")}<Input type="search" value={filter}
          onChange={(event) => { setFilter(event.target.value); setPage(0); }} /></label>
        {total ? <ul aria-label={t("来源文件清单", "Source file manifest")} className="divide-y">
          {visible.map((file) => <li key={file.path} className="grid gap-1 py-2">
            <code className="break-all whitespace-pre-wrap">{file.path}</code>
            <span className="break-all text-xs text-muted-foreground">{file.link_target ? t("链接目标", "Link target") : "SHA-256"} · {file.link_target || file.sha256} · {file.size} {t("字节", "bytes")}</span>
          </li>)}
          {removed.map((path) => <li key={path} className="py-2">{t("已删除", "Deleted")} · <code className="break-all whitespace-pre-wrap">{path}</code></li>)}
        </ul> : <Empty>{search ? t("没有匹配此路径的记录。", "No paths match this filter.") :
          t("此来源版本中没有文件。", "This source revision contains no files.")}</Empty>}
        {total > pageSize && <div className="flex flex-wrap items-center gap-2">
          <Button type="button" size="sm" variant="outline" disabled={!page} onClick={() => setPage(page - 1)}>{t("上一页", "Previous")}</Button>
          <span>{page + 1} / {Math.ceil(total / pageSize)}</span>
          <Button type="button" size="sm" variant="outline" disabled={offset + pageSize >= total} onClick={() => setPage(page + 1)}>{t("下一页", "Next")}</Button>
        </div>}
      </>;
    }}</DataState>}
  </div>;
}
