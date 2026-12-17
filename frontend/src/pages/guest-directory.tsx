import { useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { ArrowUp, File, Folder, Link2, RefreshCw } from "lucide-react";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, ErrorPanel, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { ApiError, queryPath, resource, watchOperation, type Operation, type Page, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { GuestUpload, maxArtifactBytes, useGuestDownload } from "./guest-transfer";
import { useOperation } from "./operations";

type Entry = { path: string; type: "file" | "directory" | "symlink"; size_bytes: number; modified_at?: string };
type Props = {
  project: string; path: string; version: number; writable: boolean; native: boolean;
  selected?: { path: string; sha256: string };
  onRead: (name: string) => void;
  refresh: () => Promise<void>;
};

function leaf(path: string) { return path.slice(path.lastIndexOf("/") + 1); }
function parent(path: string) { return path.includes("/") ? path.slice(0, path.lastIndexOf("/")) : "."; }

export function GuestDirectory({ project, path, version, writable, native, selected, onRead, refresh }: Props) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const cache = useQueryClient();
  const [directory, setDirectory] = useState(".");
  const [cursors, setCursors] = useState<string[]>([]);
  const [pending, setPending] = useState<{ id: string; path: string }>();
  const download = useGuestDownload(path);
  const [saved, setSaved] = useState<{ name: string; operation: string }>();
  const [notice, setNotice] = useState("");
  const [watchCursor, setWatchCursor] = useState("");
  const settled = useRef("");
  const operation = useOperation(pending?.id ?? "");
  const locked = !!pending && (!operation.data || watchOperation(operation.data));
  const prefix = ["guest-directory", actor.tenant_id, actor.user_id, path];
  const cursor = cursors.at(-1);
  const listing = useQuery({
    queryKey: [...prefix, directory, cursor ?? ""],
    queryFn: ({ signal }) => api.read<Page<Entry>>(queryPath(path + "/files/list", { path: directory, cursor, limit: 30 }), signal),
    retry: false,
  });
  function reload() {
    setCursors([]);
    return cache.invalidateQueries({ queryKey: prefix });
  }
  function open(name: string) {
    setDirectory(name); setCursors([]); setWatchCursor(""); setNotice(""); setSaved(undefined); download.reset(); watch.reset();
  }
  const watch = useMutation({
    mutationFn: () => api.read<Page<unknown>>(queryPath(path + "/files/watch", {
      path: directory, cursor: watchCursor, wait_seconds: watchCursor ? 3 : 0,
    })),
    onSuccess: async (result) => {
      setWatchCursor(result.next_cursor ?? "");
      setNotice(!watchCursor ? t("已记录目录状态", "Directory baseline recorded")
        : result.items.length ? t("目录有变化，列表已刷新", "Directory changed. Listing refreshed.")
        : t("未检测到目录变化", "No directory changes detected"));
      if (result.items.length) await reload();
    },
    onError: () => setWatchCursor(""),
  });
  useEffect(() => {
    const receipt = operation.data;
    if (!pending || !receipt || watchOperation(receipt) || settled.current === pending.id) return;
    settled.current = pending.id;
    if (receipt.state === "succeeded") {
      if (selected?.path === pending.path) onRead("");
      setSaved(undefined);
      setNotice(t("已删除 ", "Removed ") + pending.path);
    }
    void Promise.all([reload(), refresh()]);
  });
  const currentVersion = async () => (await api.read<Sandbox>(path)).version;
  const enabled = writable && !locked && !listing.isError && !watch.isPending;
  const canDelete = native && actor.role === "admin";
  function remove(entry: Entry) {
    if (!canDelete || entry.type === "symlink" || entry.type === "file" && entry.path !== selected?.path) return null;
    const title = entry.type === "file" ? t("删除文件", "Delete file") : t("删除空目录", "Delete empty folder");
    const sha = entry.type === "file" ? selected?.sha256 : undefined;
    return <ActionDialog trigger={title} title={title} variant="destructive"
      description={t("将从此 Guest 删除 ", "Remove from this Guest ") + entry.path}
      version={version} refreshVersion={currentVersion} disabled={!enabled}
      onSubmit={async (_, expected) => {
        const receipt = await api.write<Operation>("POST", path + "/files/delete",
          { path: entry.path, expected_sha256: sha }, expected);
        setPending({ id: receipt.operation_id, path: entry.path });
        setNotice("");
      }} />;
  }
  const unavailable = listing.error instanceof ApiError && listing.error.code === "UNSUPPORTED_CAPABILITY";
  if (unavailable) return <p className="text-sm text-muted-foreground">
    {t("当前模板不支持目录浏览，可按路径读取文件。", "This template cannot browse directories. Read a file by path below.")}
  </p>;
  return <div className="min-w-0 rounded-md border p-3">
    <div className="mb-3 flex flex-wrap items-center gap-2">
      <Button type="button" variant="outline" size="sm" disabled={directory === "." || watch.isPending}
        onClick={() => open(parent(directory))}><ArrowUp aria-hidden />{t("上一级", "Up")}</Button>
      <code className="min-w-0 flex-1 break-all text-xs">{directory === "." ? "/workspace" : "/workspace/" + directory}</code>
      <Button type="button" variant="outline" size="sm" disabled={listing.isFetching} onClick={() => void reload()}>
        <RefreshCw aria-hidden />{t("刷新目录", "Refresh folder")}</Button>
      <Button type="button" variant="outline" size="sm" disabled={watch.isPending || listing.isError} onClick={() => watch.mutate()}>
        {watch.isPending ? t("检查中", "Checking") : watchCursor ? t("检查变化", "Check changes") : t("记录目录状态", "Watch folder")}
      </Button>
      {writable && <GuestUpload path={path} project={project} directory={directory} version={version}
        selected={selected && parent(selected.path) === directory ? selected : undefined} disabled={!enabled}
        onSaved={async (name, operation) => {
          setSaved({ name, operation });
          setNotice("");
          onRead(name);
          await Promise.all([reload(), refresh()]);
        }} />}
      {writable && <ActionDialog trigger={t("新建目录", "New folder")} title={t("创建目录", "Create folder")}
        description={directory === "." ? "/workspace" : "/workspace/" + directory} name={{ label: t("目录名", "Folder name") }}
        version={version} refreshVersion={currentVersion} disabled={!enabled}
        onSubmit={async (name, expected) => {
          if (name === "." || name === ".." || /[\\/]/.test(name)) throw new ApiError(400, "INVALID_ARGUMENT",
            t("请填写单个目录名。", "Enter a single folder name."));
          const child = directory === "." ? name : directory + "/" + name;
          await api.write("POST", path + "/files/mkdir", { path: child }, expected);
          setNotice(t("已创建 ", "Created ") + child);
          await Promise.all([reload(), refresh()]);
        }} />}
    </div>
    <p className="mb-2 text-xs text-muted-foreground">{t("上传和下载上限为 8 MiB。下载产物仅供本人使用，最长保留 15 分钟。",
      "Uploads and downloads are limited to 8 MiB. Private downloads expire within 15 minutes.")}</p>
    {download.error && <ErrorPanel error={download.error} />}
    {download.isSuccess && <p role="status" className="break-all text-sm">{t("已校验下载文件 ", "Download verified ") + download.data}</p>}
    {saved && <p role="status" className="flex min-w-0 flex-wrap gap-2 break-all text-sm">
      {t("已上传 ", "Uploaded ") + saved.name}
      <Link className="console-link" to={resource("operations", saved.operation)}>{t("上传操作", "Upload operation")}</Link>
    </p>}
    {watch.error && <ErrorPanel error={watch.error} />}
    {notice && <p role="status" className="mb-2 break-all text-sm">{notice}</p>}
    {pending && <DataState query={operation}>{(receipt) => <div className="mb-2 flex flex-wrap gap-2">
      <Link className="console-link" to={resource("operations", pending.id)}>{t("删除操作", "Deletion")}</Link>
      <State value={receipt.state} />
      {receipt.error_message && <span role="alert" className="break-all text-destructive">{receipt.error_message}</span>}
    </div>}</DataState>}
    <DataState query={listing}>{(page) => <>
      {!page.items.length ? <Empty>{t("目录中没有可见文件。", "No visible entries in this folder.")}</Empty>
        : <ul className="divide-y">{page.items.map((item) => {
          const Icon = item.type === "directory" ? Folder : item.type === "file" ? File : Link2;
          return <li key={item.path} className="flex min-w-0 flex-wrap items-center gap-2 py-2">
            <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden />
            <button type="button" className="console-link min-w-0 flex-1 break-all text-left disabled:text-muted-foreground"
              disabled={item.type === "symlink" || watch.isPending || listing.isError}
              onClick={() => item.type === "directory" ? open(item.path) : onRead(item.path)}>{leaf(item.path)}</button>
            <span className="text-xs text-muted-foreground">{item.type === "file" ? item.size_bytes.toLocaleString() + " B"
              : item.type === "directory" ? t("目录", "Folder") : t("符号链接", "Symlink")}</span>
            {item.modified_at && <time className="hidden text-xs text-muted-foreground sm:block" dateTime={item.modified_at}>{date(item.modified_at)}</time>}
            {item.type === "file" && <Button size="sm" variant="outline"
              aria-label={t("下载 ", "Download ") + leaf(item.path)}
              disabled={download.isPending || item.size_bytes > maxArtifactBytes || listing.isError}
              onClick={() => download.mutate(item.path)}>
              {download.isPending && download.variables === item.path ? t("正在校验", "Verifying") : t("下载", "Download")}
            </Button>}
            {remove(item)}
          </li>;
        })}</ul>}
      {(cursor || page.next_cursor) && <div className="flex gap-2">
        <Button size="sm" variant="outline" disabled={!cursor} onClick={() => setCursors(cursors.slice(0, -1))}>{t("上一页", "Previous")}</Button>
        <Button size="sm" variant="outline" disabled={!page.next_cursor || listing.isError}
          onClick={() => setCursors([...cursors, page.next_cursor!])}>{t("下一页", "Next")}</Button>
      </div>}
    </>}</DataState>
  </div>;
}
