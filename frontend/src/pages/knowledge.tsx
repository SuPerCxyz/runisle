import { useProjectAccess } from "@/components/project-access";
import { useEffect, useId, useState, type FormEvent, type ReactNode } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery, useQueryClient, type UseQueryResult } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ApiError, queryPath, resource, type ManifestFile, type Operation, type Page, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useActiveProjects } from "./sessions";

type KnowledgeIndex = {
  index_id: string;
  project_revision_manifest_id: string;
  source_id?: string;
  workspace_id: string | null;
  checkpoint_id: string | null;
  index_kinds: string[];
  indexer_version: string;
  indexed_at: string;
  entry_count: number;
};

type KnowledgeEntry = {
  entry_id: string;
  project_revision_manifest_id: string;
  source_id: string;
  source_revision_id: string;
  source_type: string;
  checkpoint_id: string | null;
  workspace_id: string | null;
  path: string;
  content_sha256: string;
  line_start: number;
  line_end: number;
  excerpt: string;
  indexed_at: string;
  stale: boolean;
};

const guarded = { gcTime: 0, staleTime: 0, refetchInterval: 5_000, retry: false };
const indexerVersion = "runisle-text-v2";

function AuthorizedData<T>({ query, children }: {
  query: UseQueryResult<T, Error>; children: (data: T) => ReactNode;
}) {
  if (query.isError) return <ErrorPanel error={query.error} retry={() => void query.refetch()} />;
  return <DataState query={query}>{children}</DataState>;
}

export default function Knowledge() {
  const { t } = usePreferences();
  const choices = useActiveProjects(true);
  const [params, setParams] = useSearchParams();
  const id = params.get("project") ?? "";
  const projects = choices.isSuccess ? choices.data : [];
  return <div className="page">
    <PageHeading title={t("项目知识", "Project knowledge")} />
    <div className="flex flex-wrap items-center gap-2">
      <Label htmlFor="knowledge-project">{t("项目", "Project")}</Label>
      <select className="max-w-full" id="knowledge-project" value={id} onChange={(event) => {
        const val = event.target.value;
        setParams(val ? { project: val } : {});
      }}>
        <option value="">{t("选择项目", "Select a project")}</option>
        {id && !projects.some((project) => project.project_id === id) && <option value={id}>{id}</option>}
        {projects.map((project) => <option key={project.project_id} value={project.project_id}>{project.name}</option>)}
      </select>
    </div>
    {id ? <ProjectKnowledge key={params.toString()} id={id} /> : <DataState query={choices}>{() => <Empty>
      {t("选择项目以查看版本索引。", "Select a project to see its indexed revisions.")}
    </Empty>}</DataState>}
  </div>;
}

const indexKinds = ["text", "documents", "dependencies", "symbols", "task_records"] as const;
const kindLabel: Record<typeof indexKinds[number], [string, string]> = {
  text: ["正文", "Text"], documents: ["文档", "Documents"], dependencies: ["依赖", "Dependencies"],
  symbols: ["符号", "Symbols"], task_records: ["个人任务与测试记录", "Task and test history"],
};

function ProjectKnowledge({ id }: { id: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const cache = useQueryClient();
  const path = resource("projects", id);
  const [params] = useSearchParams();
  const access = useProjectAccess(id);
  const projectKey = ["knowledge-project", actor.tenant_id, actor.user_id, id];
  const indexKey = ["knowledge-indexes", actor.tenant_id, actor.user_id, id];
  const searchKey = ["knowledge-search", actor.tenant_id, actor.user_id, id];
  const project = useQuery({ ...guarded, queryKey: projectKey, queryFn: ({ signal }) => api.read<Project>(path, signal) });
  const unavailable = project.error instanceof ApiError && [403, 404].includes(project.error.status);
  useEffect(() => {
    if (unavailable) {
      // The header switcher keeps a separate list of project titles.
      void cache.invalidateQueries({ queryKey: ["projects", actor.tenant_id] });
    }
  }, [unavailable, cache, actor.tenant_id]);
  const [cursors, setCursors] = useState<string[]>([]);
  const [kinds, setKinds] = useState<string[]>(["text", "documents", "dependencies", "symbols"]);
  const [pattern, setPattern] = useState("");
  const [request, setRequest] = useState<{ term: string; revision: string; workspace?: string; checkpoint?: string; source?: string }>();
  const [scope, setScope] = useState<(Pick<KnowledgeIndex, "project_revision_manifest_id" | "source_id" |
    "workspace_id" | "checkpoint_id"> & { index_id?: string }) | undefined>(() => {
    const revision = params.get("revision");
    const workspace = params.get("workspace_id");
    const checkpoint = params.get("checkpoint_id");
    return revision && workspace && checkpoint ? {
      project_revision_manifest_id: revision, workspace_id: workspace, checkpoint_id: checkpoint,
    } : undefined;
  });
  const [entryID, setEntryID] = useState("");
  const [notice, setNotice] = useState("");
  const indexes = useQuery({
    ...guarded,
    queryKey: [...indexKey, cursors.at(-1)],
    queryFn: ({ signal }) => api.read<Page<KnowledgeIndex>>(queryPath(path + "/knowledge/indexes", {
      cursor: cursors.at(-1), limit: 25,
    }), signal),
    enabled: project.isSuccess,
  });
  const results = useQuery({
    ...guarded,
    queryKey: [...searchKey, request],
    enabled: !!request && project.isSuccess,
    queryFn: ({ signal }) => api.read<Page<KnowledgeEntry>>(queryPath(path + "/knowledge/search", {
      revision: request?.revision, query: request?.term, workspace_id: request?.workspace,
      checkpoint_id: request?.checkpoint, source_id: request?.source, limit: 50,
    }), signal),
  });
  function search(event: FormEvent) {
    event.preventDefault();
    const revision = scope?.project_revision_manifest_id ?? project.data?.project_revision_manifest_id;
    if (revision && pattern.trim()) {
      setEntryID("");
      setRequest({
        term: pattern.trim(), revision, workspace: scope?.workspace_id ?? undefined,
        checkpoint: scope?.checkpoint_id ?? undefined, source: scope?.source_id,
      });
    }
  }
  async function refresh() {
    await Promise.all([cache.invalidateQueries({ queryKey: indexKey }), cache.invalidateQueries({ queryKey: searchKey })]);
  }
  async function build(item: Project, version?: number, index?: KnowledgeIndex) {
    await api.write<Operation>("POST", path + "/knowledge/indexes", {
      revision: index?.project_revision_manifest_id ?? item.project_revision_manifest_id,
      source_id: index?.source_id, workspace_id: index?.workspace_id ?? undefined, checkpoint_id: index?.checkpoint_id ?? undefined,
      index_kinds: index?.index_kinds ?? kinds,
    }, version);
    setEntryID("");
    setNotice(index ? t("原范围已重建", "Original scope rebuilt") : t("索引已保存", "Index saved"));
    await refresh();
  }
  const prefix = useId();
  return <AuthorizedData query={project}>{(item) => <>
    <Link className="console-link w-fit" to={path}>{item.name}</Link>
    <Section title={t("搜索已索引内容", "Search indexed content")}>
      <form className="grid min-w-0 gap-2" onSubmit={search}>
        <Label htmlFor={prefix + "-query"}>{t("文件名或关键词", "Filename or keyword")}</Label>
        <div className="flex min-w-0 flex-wrap gap-2">
          <Input id={prefix + "-query"} className="min-w-36 flex-1" value={pattern} onChange={(event) => setPattern(event.target.value)}
            maxLength={4096} required />
          <Button type="submit" disabled={!pattern.trim() || (!scope && !item.project_revision_manifest_id)}>{t("搜索", "Search")}</Button>
        </div>
        <p className="break-all text-sm text-muted-foreground">
          {scope ? t("选定索引版本", "Selected index revision") : t("当前项目版本", "Current project revision")}{" "}
          <code>{scope?.project_revision_manifest_id ?? item.project_revision_manifest_id ?? "—"}</code>
          {scope?.checkpoint_id && <span className="block">{t("个人检查点", "Private checkpoint")} · <code>{scope.checkpoint_id}</code></span>}
          {scope?.source_id && <span className="block">{t("所选来源", "Selected source")} · <code>{scope.source_id}</code></span>}
          {scope && <Button type="button" variant="ghost" size="sm" onClick={() => {
            setScope(undefined);
            setRequest(undefined);
            setEntryID("");
          }}>{t("切回当前版本", "Use current revision")}</Button>}
        </p>
      </form>
      {request && <div className="mt-4">
        <AuthorizedData query={results}>{(response) => response.items.length === 0
          ? <Empty>{t("此版本没有匹配条目。", "No matching entries in this revision.")}</Empty>
          : <ul className="divide-y">{response.items.map((entry) => <li key={entry.entry_id} className="grid min-w-0 gap-2 py-3">
            <div className="flex flex-wrap items-center gap-2">
              <Button type="button" variant="link" className="h-auto min-w-0 whitespace-normal break-all p-0 text-left"
                onClick={() => setEntryID(entry.entry_id)}>{entry.path}{entry.line_start ? " · " + entry.line_start : ""}</Button>
              {entry.stale && <State value="stale" />}
            </div>
            <pre className="max-h-28 overflow-auto whitespace-pre-wrap break-all text-xs text-muted-foreground">{entry.excerpt}</pre>
          </li>)}</ul>}</AuthorizedData>
      </div>}
    </Section>
    {entryID && results.isSuccess && results.data.items.some((item) => item.entry_id === entryID) && <EntryDetails key={entryID} projectPath={path} id={entryID} />}
    <Section title={t("版本索引", "Revision indexes")} action={access.isSuccess && access.data.can_write && item.state === "active" && !!item.project_revision_manifest_id
      && <ActionDialog trigger={t("构建索引", "Build index")} title={t("构建版本索引", "Build revision index")}
        description={t("从当前固定项目版本生成所选索引。", "Build the selected indexes from the current pinned project revision.")}
        submitDisabled={kinds.length === 0} version={item.version} refreshVersion={async () => (await api.read<Project>(path)).version}
        fields={<fieldset className="grid min-w-0 gap-2">
          <legend className="mb-1 text-sm">{t("索引内容", "Index contents")}</legend>
          {indexKinds.map((kind) => <label key={kind} className="flex items-center gap-2">
            <input type="checkbox" checked={kinds.includes(kind)} onChange={(event) => setKinds(event.target.checked
              ? [...kinds, kind] : kinds.filter((value) => value !== kind))} />{t(...kindLabel[kind])}
          </label>)}
          {kinds.includes("task_records") && <p className="text-sm text-muted-foreground">
            {t("含任务记录的整个索引仅本人可见。包含自己的任务及项目测试结果，不收录原始测试日志。", "The full index is private. It includes your tasks and project test results, without raw test logs.")}
          </p>}
        </fieldset>}
        onSubmit={(_, version) => build(item, version)}
      />}>
      <p className="mb-3 text-sm text-muted-foreground">
        {t("排除敏感路径、常见凭据、二进制、缓存和超过 128 KiB 的文件。Go 支持声明检索。查看来源后再修改当前工作副本。", "Sensitive paths, common credentials, binaries, caches and files over 128 KiB are excluded. Go declarations are indexed. Check the source before editing.")}
      </p>
      {notice && <p role="status" className="mb-2">{notice}</p>}
      <Freshness at={indexes.dataUpdatedAt} stale={indexes.isError} />
      <AuthorizedData query={indexes}>{(list) => <>
        {list.items.length === 0 && <Empty>{t("还没有授权可见的索引。", "There are no indexes visible to your account.")}</Empty>}
        <ul className="divide-y">{list.items.map((entry) => <li key={entry.index_id} className="flex min-w-0 flex-wrap items-center justify-between gap-2 py-3">
          <div className="min-w-0">
            <code className="break-all text-xs">{entry.project_revision_manifest_id}</code>
            <p className="break-all text-sm">{entry.index_kinds.map((k) => t(...kindLabel[k as keyof typeof kindLabel])).join(" · ")}</p>
            <p className="break-all text-xs text-muted-foreground">
              {entry.workspace_id || entry.index_kinds.includes("task_records") ? t("仅本人", "Private") : t("项目可见", "Project")}
              {" · "}{entry.indexer_version}{entry.source_id && " · " + entry.source_id}{entry.checkpoint_id && " · " + entry.checkpoint_id}
            </p>
            {entry.indexer_version !== indexerVersion && <p role="status" className="text-sm">
              {t("旧版摘要已隐藏，请按原范围重建。", "Legacy excerpts are hidden. Rebuild this scope to search.")}
            </p>}
            <p className="text-sm text-muted-foreground">{entry.entry_count} {t("条目", "entries")} · <time dateTime={entry.indexed_at}>{date(entry.indexed_at)}</time></p>
          </div>
          <div className="flex flex-wrap gap-2">
            <Button variant="outline" type="button" disabled={entry.indexer_version !== indexerVersion} onClick={() => { setScope(entry); setRequest(undefined); setEntryID(""); }}>
              {t("搜索此版本", "Search this revision")}
            </Button>
            {access.isSuccess && access.data.can_write && item.state === "active" && <ActionDialog
              trigger={t("重建索引", "Rebuild index")} title={t("重建原范围", "Rebuild original scope")}
              description={t("按原版本、来源、检查点和索引类型重新读取。旧条目引用会失效。", "Reread the pinned revision, source, checkpoint and index kinds. Old entry references will expire.")}
              variant="outline" version={item.version} refreshVersion={async () => (await api.read<Project>(path)).version}
              onSubmit={(_, version) => build(item, version, entry)}
            />}
            {access.isSuccess && access.data.can_write && item.state === "active" && <ActionDialog
              trigger={t("删除索引", "Delete index")} title={t("删除版本索引", "Delete revision index")}
              description={t("删除索引及其检索条目。项目源文件仍可访问。", "Remove the index and its search entries. Project source files stay available.")}
              variant="outline" version={item.version} refreshVersion={async () => (await api.read<Project>(path)).version}
              onSubmit={async (_, version) => {
                await api.write<Operation>("DELETE", path + resource("knowledge/indexes", entry.index_id), undefined, version);
                if (scope?.index_id === entry.index_id) {
                  setScope(undefined);
                  setRequest(undefined);
                }
                setEntryID("");
                setNotice(t("索引已删除", "Index deleted"));
                await refresh();
              }}
            />}
          </div>
        </li>)}</ul>
        <Pager page={cursors.length + 1} next={list.next_cursor}
          onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
      </>}</AuthorizedData>
    </Section>
  </>}</AuthorizedData>;
}

function EntryDetails({ projectPath, id }: { projectPath: string; id: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [sourceOpen, setSourceOpen] = useState(false);
  const entry = useQuery({
    ...guarded,
    queryKey: ["knowledge-entry", actor.tenant_id, actor.user_id, projectPath, id],
    queryFn: ({ signal }) => api.read<KnowledgeEntry>(projectPath + resource("knowledge/entries", id), signal),
  });
  const source = useQuery({
    gcTime: 0,
    queryKey: ["knowledge-source", actor.tenant_id, actor.user_id, projectPath, entry.data?.project_revision_manifest_id, entry.data?.source_id],
    queryFn: ({ signal }) => api.read<{ files: ManifestFile[] }>(projectPath + resource("revisions", entry.data?.project_revision_manifest_id ?? "")
      + resource("sources", entry.data?.source_id ?? ""), signal),
    enabled: sourceOpen && entry.isSuccess && !!entry.data?.source_id && !entry.data?.workspace_id,
  });
  return <Section title={t("条目来源", "Entry source")}>
    <AuthorizedData query={entry}>{(item) => <>
      {item.stale && <State value="stale" />}
      <Facts items={[
        [t("来源类型", "Source type"), item.source_type],
        [t("来源 ID", "Source ID"), <code className="break-all text-xs">{item.source_id}</code>],
        [t("来源版本", "Source revision"), <code className="break-all text-xs">{item.source_revision_id}</code>],
        [t("检查点", "Checkpoint"), <code className="break-all text-xs">{item.checkpoint_id ?? "—"}</code>],
        [t("路径", "Path"), <code className="break-all text-xs">{item.path}</code>],
        [t("行号", "Lines"), item.line_start ? item.line_start + "–" + item.line_end : "—"],
        [t("索引时间", "Indexed"), <time dateTime={item.indexed_at}>{date(item.indexed_at)}</time>],
        [t("固定版本", "Pinned revision"), <code className="break-all text-xs">{item.project_revision_manifest_id}</code>],
        [t("内容摘要", "Content digest"), <code className="break-all text-xs">{item.content_sha256}</code>],
      ]} />
      <pre className="max-h-52 overflow-auto whitespace-pre-wrap break-all rounded border p-3 text-xs">{item.excerpt}</pre>
      {item.source_type === "task_record" ? <Link className="console-link" to={resource("agent-tasks", item.source_id)}>{t("查看原任务", "Open task")}</Link>
        : item.source_type === "test_result" ? <Link className="console-link" to={projectPath + resource("test-runs", item.source_id)}>{t("查看测试结果", "Open test result")}</Link>
        : item.workspace_id ? <Link className="console-link" to={resource("workspaces", item.workspace_id)}>{t("打开工作副本", "Open workspace")}</Link>
        : item.source_id && <Button variant="outline" type="button" className="w-fit" aria-expanded={sourceOpen} onClick={() => setSourceOpen(!sourceOpen)}>
          {sourceOpen ? t("收起来源清单", "Hide source manifest") : t("打开来源清单", "Open source manifest")}
        </Button>}
      {sourceOpen && item.source_id && <AuthorizedData query={source}>{(manifest) => <ul className="max-h-52 overflow-auto divide-y rounded border">
        {manifest.files.map((file) => <li key={file.path} className="break-all p-2 text-xs">
          <code>{file.path}</code> · {file.size} {t("字节", "bytes")}
        </li>)}
      </ul>}</AuthorizedData>}
    </>}</AuthorizedData>
  </Section>;
}
