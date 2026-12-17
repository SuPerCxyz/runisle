import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { Button } from "@/components/ui/button";
import { DataState, ErrorPanel, Facts, Section } from "@/components/page";
import { useApi, usePreferences } from "@/lib/context";
import { queryPath, resource, type Workspace } from "@/lib/api";

type StorageStatus = {
  workspace_version: number;
  storage_ref: string;
  available: boolean;
  capabilities: string[];
  attachment_state: "detached" | "writer_lease" | "reserved" | "materialized" | "unverified";
  attached_sandbox_id: string | null;
  runtime_instance_id: string | null;
  checkpoint_id: string | null;
  checkpoint_generation: number | null;
  recovery_state: "none" | "unchecked" | "verified" | "damaged" | "busy" | "limit" | "unavailable";
  verified_manifest_digest: string | null;
  verified_bytes: number | null;
  checked_at: string | null;
};

export function WorkspaceStorage({ workspace, checkpoint }: { workspace: Workspace; checkpoint: string | null }) {
  const { actor, api } = useApi();
  const { t, date } = usePreferences();
  const path = resource("workspaces", workspace.workspace_id) + "/storage";
  const key = ["workspace-storage", actor.tenant_id, actor.user_id, workspace.workspace_id, workspace.version];
  const metadata = useQuery({
    queryKey: key,
    queryFn: ({ signal }) => api.read<StorageStatus>(path, signal),
    refetchInterval: 5_000, retry: false, gcTime: 0,
  });
  const selected = useQuery({
    queryKey: [...key, "check", checkpoint],
    queryFn: ({ signal }) => api.read<StorageStatus>(queryPath(path, { checkpoint_id: checkpoint ?? undefined }), signal),
    enabled: false, retry: false, gcTime: 0,
  });
  if (metadata.isError) return <ErrorPanel error={metadata.error} retry={() => void metadata.refetch()} />;
  if (selected.isError) return <ErrorPanel error={selected.error} retry={() => void selected.refetch()} />;
  const result = selected.data?.checkpoint_id === checkpoint && selected.data.workspace_version === workspace.version ? selected.data : undefined;
  const state = {
    detached: t("未绑定沙箱", "No sandbox"),
    writer_lease: t("写入租约生效", "Writer lease active"),
    reserved: t("已预留，尚未确认就绪", "Reserved, readiness unconfirmed"),
    materialized: t("沙箱副本已就绪", "Sandbox copy ready"),
    unverified: t("沙箱状态待核实", "Sandbox state unverified"),
  };
  const status = {
    none: t("尚无检查点", "No checkpoint"),
    unchecked: t("尚未校验", "Unchecked"),
    verified: t("检查点内容校验通过", "Checkpoint contents verified"),
    damaged: t("内容缺失或校验失败，请修复对象或选择其他检查点。", "Content missing or corrupt. Repair the objects or choose another checkpoint."),
    busy: t("校验繁忙，请稍后重试。", "Verification is busy. Retry later."),
    limit: t("超出在线校验预算，未确认可恢复。", "Verification budget exceeded. Recovery is unconfirmed."),
    unavailable: t("暂时无法读取本机数据，请检查存储服务和权限。", "Cannot read local content. Check storage and permissions."),
  };
  return <Section title={t("本机存储与恢复", "Local storage and recovery")}
    description={t("已保存的内容可跨沙箱删除和服务重启保留。节点磁盘丢失时需另有备份。", "Saved data survives sandbox deletion and service restarts. Disk loss requires a separate backup.")}
    action={<Button variant="outline" disabled={!checkpoint || selected.isFetching || !metadata.data?.available}
      onClick={() => void selected.refetch()}>{selected.isFetching ? t("校验中…", "Checking…") : t("校验所选检查点", "Verify selected checkpoint")}</Button>}>
    <DataState query={metadata}>{(item) => <>
      <Facts items={[
        [t("存储引用", "Storage reference"), <code className="break-all text-xs">{item.storage_ref}</code>],
        [t("本机对象目录", "Local object directory"), item.available ? t("已连接", "Connected") : t("不可用", "Unavailable")],
        [t("可用操作", "Supported operations"), item.capabilities.includes("restore_copy")
          ? t("保存检查点、恢复独立副本、复制到沙箱", "Checkpoint, restore a private copy, copy to a sandbox") : "—"],
        [t("写入状态", "Writer status"), state[item.attachment_state]],
        [t("关联沙箱", "Linked sandbox"), item.attached_sandbox_id
          ? <Link className="console-link break-all" to={resource("sandboxes", item.attached_sandbox_id)}>{item.attached_sandbox_id}</Link> : "—"],
        [t("运行时实例", "Runtime instance"), item.runtime_instance_id ?? "—"],
      ]} />
      {!selected.isFetching && <div className="mt-3" role="status">
          <p className={result && result.recovery_state !== "verified" ? "text-destructive" : "text-muted-foreground"}>
            {status[result?.recovery_state ?? (checkpoint ? "unchecked" : "none")]}
          </p>
          {result?.checked_at && <time className="text-sm" dateTime={result.checked_at}>{date(result.checked_at)}</time>}
          {result?.verified_manifest_digest && <Facts items={[
            [t("已校验代数", "Verified generation"), result.checkpoint_generation],
            [t("已校验字节", "Verified bytes"), result.verified_bytes?.toLocaleString()],
            [t("清单摘要", "Manifest digest"), <code className="break-all text-xs">{result.verified_manifest_digest}</code>],
          ]} />}
        </div>}
    </>}</DataState>
  </Section>;
}
