import { useRef, useState } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { LoaderCircle, Trash2 } from "lucide-react";
import { toast } from "sonner";
import { ErrorPanel, Facts } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { ApiError } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { imagePath, imageURL, type VmImage } from "@/lib/vm-images";
import { formatSize } from "./disk";

type Preview = Pick<VmImage, "template_revision_id" | "name" | "revision_number" | "version" | "state"> & {
  reserved_bytes: number; has_artifact: boolean; allowed: boolean; blockers: string[];
};

const reasons: Record<string, [string, string]> = {
  published: ["请先在详情中禁用已发布的修订。", "Disable this published revision in its details first."],
  processing: ["任务或清理正在进行，请等待完成或在详情中取消任务。", "A job or cleanup is in progress. Wait for completion or cancel the job in its details."],
  sandbox: ["沙箱仍在使用此修订。", "A sandbox uses this revision."],
  snapshot: ["快照仍引用此修订。", "A snapshot references this revision."],
  dependent: ["其他镜像修订仍依赖此修订。", "Another revision depends on this revision."],
  profile: ["环境配置仍引用此修订。", "An environment profile references this revision."],
  runtime_unavailable: ["运行节点暂不可用，请恢复后再试。", "The runtime is unavailable. Retry once it is ready."],
};

export function DeleteRevision({ image }: { image: VmImage }) {
  const { actor } = useApi();
  const { t } = usePreferences();
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  if (actor.role !== "admin" || image.state === "deleting") return null;
  const title = image.state === "delete_failed" ? t("重试删除", "Retry deletion") : t("删除镜像", "Delete image");
  return <Dialog open={open} onOpenChange={(next) => { if (!pending) setOpen(next); }}>
    <DialogTrigger asChild>
      <Button size="sm" variant="outline" className="text-destructive hover:text-destructive">
        <Trash2 />{title}
      </Button>
    </DialogTrigger>
    {open && <DeletionCheck image={image} pending={pending} setPending={setPending} close={() => setOpen(false)} />}
  </Dialog>;
}

function DeletionCheck({ image, pending, setPending, close }: {
  image: VmImage; pending: boolean; setPending: (value: boolean) => void; close: () => void;
}) {
  const { actor, api } = useApi();
  const { t } = usePreferences();
  const navigate = useNavigate();
  const cache = useQueryClient();
  const locked = useRef(false);
  const [confirmation, confirm] = useState<string>();
  const [error, setError] = useState<unknown>();
  const id = image.template_revision_id;
  const preview = useQuery({
    queryKey: ["vm-images", actor.tenant_id, actor.user_id, "deletion", id],
    queryFn: ({ signal }) => api.read<Preview>(imagePath(id) + "/deletion", signal),
    retry: false, gcTime: 0, refetchOnWindowFocus: false, refetchOnReconnect: false,
  });
  const p = preview.data;
  const fingerprint = p && JSON.stringify(p);
  const confirmed = !!p && confirmation === fingerprint;
  const changed = p && (p.template_revision_id !== id || p.name !== image.name ||
    p.revision_number !== image.revision_number || p.version !== image.version || p.state !== image.state);
  const allowed = p && !preview.isFetching && !preview.isError && !changed && !error &&
    image.actions.includes("delete") && p.allowed && !p.blockers.length;
  function refresh() {
    confirm(undefined);
    setError(undefined);
    void cache.invalidateQueries({ queryKey: ["vm-images", actor.tenant_id] });
  }
  async function remove() {
    if (locked.current || !confirmed || !allowed || !p) return;
    locked.current = true;
    setPending(true);
    try {
      const saved = await api.write<VmImage>("DELETE", imagePath(id), undefined, p.version);
      if (saved.template_revision_id !== id || saved.state !== "deleting") throw new Error();
      close();
      cache.setQueryData(["vm-images", actor.tenant_id, actor.user_id, "revision", id], saved);
      void cache.invalidateQueries({ queryKey: ["vm-images", actor.tenant_id] });
      toast.message(t("删除已提交，等待回收确认。", "Deletion requested. Waiting for cleanup."));
      navigate(imageURL(id), { replace: location.pathname.endsWith("/" + id) });
    } catch (issue) {
      confirm(undefined);
      setError(issue);
    } finally {
      locked.current = false;
      setPending(false);
    }
  }
  return <DialogContent showCloseButton={!pending} className="max-h-[calc(100dvh-2rem)] overflow-y-auto">
    <DialogHeader>
      <DialogTitle>{t("删除镜像修订", "Delete image revision")}</DialogTitle>
      <DialogDescription>{t("仅删除选中的修订。其他版本不受影响，审计记录保留。", "Only this revision will be removed. Other versions and audit history are retained.")}</DialogDescription>
    </DialogHeader>
    <div className="grid min-w-0 gap-3 text-sm">
      <p className="font-medium wrap-anywhere">{image.name} · v{image.revision_number}</p>
      <code className="break-all text-xs text-muted-foreground">{id}</code>
      {preview.isFetching && <p role="status">{t("正在检查引用和占用…", "Checking dependencies and storage…")}</p>}
      {preview.isError && <ErrorPanel error={preview.error} />}
      {changed && <p role="alert">{t("修订已变更，请刷新检查。", "The revision changed. Refresh this check.")}</p>}
      {p && !changed && !preview.isError && <>
        <Facts items={[[t("预计释放额度", "Quota to release"), formatSize(p.reserved_bytes) + " (" + p.reserved_bytes + " B)"],
          [t("删除范围", "Scope"), p.has_artifact ? t("修订、成品文件和暂存输入", "Revision, artifacts and staging files") :
            t("修订和剩余暂存输入", "Revision and remaining staging files")]]} />
        {!allowed && !error && !preview.isFetching && <div role="alert" className="grid gap-1 rounded-md bg-muted p-3">
          <strong>{t("暂时无法删除", "Cannot delete yet")}</strong>
          {(p.blockers.length ? p.blockers : ["processing"]).map((reason) => <p key={reason}>
            {reasons[reason] ? t(...reasons[reason]) : t("此修订受保护，请检查关联资源。", "This revision is protected. Check associated resources.")}
          </p>)}
        </div>}
        {allowed && <label className="flex min-w-0 items-start gap-2 rounded-md border border-destructive/40 p-3">
          <Checkbox checked={confirmed} disabled={pending} onCheckedChange={(value) => confirm(value === true ? fingerprint : undefined)} />
          <span className="wrap-anywhere">{t("确认永久删除", "Permanently delete")} <b>{p.name} · v{p.revision_number}</b>{t("。", ". ")}
            {t("删除无法撤销，回收完成后才释放额度。", "This cannot be undone. Quota is released only after cleanup.")}</span>
        </label>}
      </>}
      {error instanceof ApiError && ["IMAGE_IN_USE", "STALE_VERSION"].includes(error.code)
        ? <p role="alert">{t("引用或版本已变更，请刷新检查后重新确认。", "References or version changed. Check again and reconfirm.")}</p>
        : error !== undefined && <ErrorPanel error={error} />}
    </div>
    <DialogFooter>
      <Button variant="outline" disabled={pending} onClick={close}>{t("取消", "Cancel")}</Button>
      {allowed ? <Button variant="destructive" disabled={!confirmed || pending} onClick={() => void remove()}>
        {pending && <LoaderCircle className="motion-safe:animate-spin" />}{t("确认删除", "Confirm deletion")}
      </Button> : <Button disabled={pending || preview.isFetching} onClick={refresh}>{t("刷新检查", "Check again")}</Button>}
    </DialogFooter>
  </DialogContent>;
}
