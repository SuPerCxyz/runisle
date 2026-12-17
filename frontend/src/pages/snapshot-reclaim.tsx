import { useRef, useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { LoaderCircle } from "lucide-react";
import { toast } from "sonner";
import {
  AlertDialog, AlertDialogCancel, AlertDialogContent, AlertDialogDescription,
  AlertDialogFooter, AlertDialogHeader, AlertDialogTitle, AlertDialogTrigger,
} from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { ApiError, newIdempotencyKey, resource } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

export type SandboxSnapshot = {
  snapshot_id: string; name?: string; kind: string; state: string; size_bytes: number;
  reclaim_state?: "retained" | "reclaiming" | "failed" | "reclaimed";
  can_reclaim?: boolean; reclaim_blocked_reason?: string; reclaim_error?: string;
};

type Source = { sandbox_id: string; name?: string; project_id: string };

export function SnapshotStorage({ item }: { item: SandboxSnapshot }) {
  const { t } = usePreferences();
  switch (item.reclaim_state) {
    case "reclaimed": return <Badge variant="outline">{t("文件已回收", "Files reclaimed")}</Badge>;
    case "reclaiming": return <Badge variant="secondary">{t("回收中", "Reclaiming")}</Badge>;
    case "failed": {
      const reason = reasons[item.reclaim_error ?? ""];
      return <Badge variant="destructive">{t("回收失败", "Reclaim failed")}{reason && " · " + t(...reason)}</Badge>;
    }
    case "retained": return <Badge variant="secondary">{t("文件保留", "Retained")}</Badge>;
    default: return <Badge variant="outline">{t("未知", "Unknown")}</Badge>;
  }
}

const reasons: Record<string, [string, string]> = {
  NOT_CONSUMED: ["尚未消费", "Not yet consumed"],
  NO_PERMISSION: ["需要本人及项目写权限", "Requires ownership and project write access"],
  IN_USE: ["仍被引用或有未完成操作", "In use or operation pending"],
  UNVERIFIED: ["文件状态未核实", "File state unverified"],
  HOST_UNAVAILABLE: ["节点暂不可用", "Host unavailable"],
  RECLAIMING: ["正在回收", "Reclaim in progress"],
  RECLAIMED: ["已回收", "Already reclaimed"],
};

const errors: Record<string, [string, string]> = {
  SNAPSHOT_IN_USE: reasons.IN_USE,
  SNAPSHOT_NOT_CONSUMED: reasons.NOT_CONSUMED,
  SNAPSHOT_RECLAIMING: reasons.RECLAIMING,
  SNAPSHOT_RECLAIM_FAILED: ["回收失败。请核对状态后重新确认。", "Reclaim failed. Check the status before retrying."],
  FORBIDDEN: reasons.NO_PERMISSION,
  NOT_FOUND: ["快照不存在或不可访问", "Snapshot not found or unavailable"],
};

export function SnapshotReclaim({ item, source, stale }: {
  item: SandboxSnapshot; source: Source; stale: boolean;
}) {
  const { t, language } = usePreferences();
  const { api, actor } = useApi();
  const cache = useQueryClient();
  const [open, setOpen] = useState(false);
  const [pending, setPending] = useState(false);
  const inFlight = useRef(false);
  const intent = useRef<string | undefined>(undefined);
  const allowed = !stale && item.can_reclaim === true && !item.reclaim_blocked_reason &&
    item.state === "consumed" && (item.reclaim_state === "retained" || item.reclaim_state === "failed");
  const blocked = stale ? t("请刷新后确认", "Refresh before proceeding")
    : t(...(reasons[item.reclaim_blocked_reason ?? ""] ?? ["暂不可回收", "Unavailable"]));
  const label = item.reclaim_state === "failed" ? t("重试回收", "Retry reclaim") : t("回收文件", "Reclaim files");

  async function confirm() {
    if (!allowed || inFlight.current) return;
    inFlight.current = true;
    setPending(true);
    const path = resource("sandboxes", source.sandbox_id) + resource("snapshots", item.snapshot_id);
    // Reuse a key after an ambiguous transport error, never for a confirmed failed attempt.
    intent.current ??= newIdempotencyKey();
    try {
      const receipt = await api.writeWithKey<SandboxSnapshot>("DELETE", path, intent.current, undefined, AbortSignal.timeout(195_000));
      if (receipt.snapshot_id !== item.snapshot_id) throw new Error("Unexpected snapshot receipt");
      intent.current = undefined;
      if (receipt.reclaim_state === "reclaimed") toast.success(t("快照文件已回收，历史记录已保留", "Snapshot files reclaimed. History retained."));
      else if (receipt.reclaim_state === "failed") toast.error(t(...errors.SNAPSHOT_RECLAIM_FAILED));
      else toast.info(t("等待服务端确认回收结果", "Waiting for the server to confirm reclamation"));
    } catch (error) {
      const reason = error instanceof ApiError ? errors[error.code] : undefined;
      if (reason) intent.current = undefined;
      toast.error(reason ? t(...reason) : t("未确认回收结果，请刷新状态后再操作。", "Result unconfirmed. Refresh the status before trying again."));
    } finally {
      await cache.invalidateQueries({ queryKey: ["sandbox-snapshots", actor.tenant_id] });
      setPending(false);
      setOpen(false);
      inFlight.current = false;
    }
  }

  if (!open && !allowed) {
    if (item.reclaim_state === "reclaimed" || item.reclaim_state === "reclaiming") return null;
    return <span className="text-xs text-muted-foreground">{blocked}</span>;
  }
  return <AlertDialog open={open} onOpenChange={next => { if (!inFlight.current) setOpen(next); }}>
    <AlertDialogTrigger asChild>
      <Button size="sm" variant="outline" className="text-destructive">{label}</Button>
    </AlertDialogTrigger>
    <AlertDialogContent className="max-h-[calc(100dvh-2rem)] overflow-y-auto">
      <AlertDialogHeader>
        <AlertDialogTitle>{t("确认回收快照文件？", "Reclaim snapshot files?")}</AlertDialogTitle>
        <AlertDialogDescription>{t(
          "永久删除此快照的文件，无法撤销。保留快照历史和来源沙箱。逻辑大小不等于实际释放空间。",
          "Permanently remove only this snapshot’s files. History and the source sandbox are retained. Logical size does not measure space freed.")}</AlertDialogDescription>
      </AlertDialogHeader>
      <dl className="grid min-w-0 gap-2 text-sm">
        {[[t("快照", "Snapshot"), item.name, item.snapshot_id],
          [t("来源沙箱", "Source sandbox"), source.name, source.sandbox_id],
          [t("项目", "Project"), "", source.project_id]].map(([title, name, id]) =>
          <div key={id} className="min-w-0"><dt className="text-muted-foreground">{title}</dt>
            <dd className="break-all">{name && <span className="block font-medium">{name}</span>}<code>{id}</code></dd></div>)}
        <div><dt className="text-muted-foreground">{t("原逻辑大小", "Original logical size")}</dt>
          <dd>{item.size_bytes.toLocaleString(language)} {t("字节", "bytes")}</dd></div>
      </dl>
      {!pending && !allowed && <p role="status" className="text-sm">{blocked}</p>}
      <AlertDialogFooter>
        <AlertDialogCancel disabled={pending}>{t("取消", "Cancel")}</AlertDialogCancel>
        <Button variant="destructive" onClick={confirm} disabled={!allowed || pending}>
          {pending && <LoaderCircle className="motion-safe:animate-spin" />}{t("确认回收", "Confirm reclaim")}
        </Button>
      </AlertDialogFooter>
    </AlertDialogContent>
  </AlertDialog>;
}
