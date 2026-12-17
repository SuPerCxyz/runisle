import { useEffect, useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link, useParams } from "react-router-dom";
import { RefreshCw } from "lucide-react";
import { newIdempotencyKey, resource, watchOperation, type Operation, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, ErrorPanel, Facts, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";

type Preview = {
  project_id: string;
  name: string;
  version: number;
  state: Project["state"];
  retention_days: number;
  request_digest?: string;
  blockers: { kind: string; count: number; remedy: string }[];
  inventory: { revisions: number; workspaces: number; checkpoints: number; objects: number; exclusive_bytes: number; shared_bytes: number };
  grant?: { grant_id: string; expires_at: string };
  operation_id?: string;
  outcome?: "scheduled" | "blocked" | "purged" | "cancelled";
  purge_after?: string;
  can_cancel: boolean;
  pending_objects: number;
};

const remedies: Record<string, string> = {
  operations: "等待操作完成，或先取消待处理的操作。",
  sessions: "请会话所有者解绑项目或关闭业务会话。",
  pushes: "等待推送完成。对回执不明的推送，先复核远端分支。",
  leases: "释放工作副本的写租约，或等待租约到期。",
  private_workspaces: "其他用户有私有工作副本。需要由所有者授权，归属冲突时请保留归档。",
  sandboxes: "保存工作，销毁相关沙箱并确认已停止。",
  recovery: "核实保留磁盘和快照的恢复状态，未解除引用前请保留归档。",
  agents: "完成或取消智能体任务。",
  test_runs: "等待测试结束，或取消运行。",
  test_sessions: "先核实远程浏览器会话已关闭。",
  test_routes: "先核实测试服务路由已清理。",
  artifacts: "等待测试诊断产物的保留期结束。",
  exports: "等待导出下载凭据到期。",
  file_exports: "等待沙箱文件下载凭据到期。",
  uploads: "归档前完成上传，或等待在途上传到期。",
  imports: "等待暂存的 Git 导入到期。",
  volumes: "先停机卸载持久卷。核实备份和恢复策略后，由管理员单独处理卷及副本。",
  browser_provider: "先解除浏览器提供方配置对本项目的引用。",
  policy_changed: "权限或引用发生变化，回收已中止。恢复为归档后重新核对。",
};

function utc(value: string) {
  return new Date(value).toISOString().replace("T", " ").replace("Z", " UTC");
}

export default function ProjectRetention() {
  const { id = "" } = useParams();
  const { actor, api } = useApi();
  const { t } = usePreferences();
  const client = useQueryClient();
  const path = resource("projects", id);
  const [pending, setPending] = useState("");
  const [days, setDays] = useState("");
  // Never use the API credential itself as a query key.
  const reviewSession = useMemo(() => newIdempotencyKey(), [api]);
  const preview = useQuery({
    queryKey: ["project-deletion", actor.tenant_id, id, actor.user_id, reviewSession],
    retry: false, gcTime: 0, refetchOnMount: "always",
    queryFn: ({ signal }) => api.read<Preview>(path + "/deletion", signal),
    refetchInterval: ({ state }) => state.data?.state === "deleting" || state.data?.grant || state.data?.pending_objects ? 5000 : false,
  });
  const operation = useQuery({
    queryKey: ["operation", actor.tenant_id, pending],
    queryFn: ({ signal }) => api.read<Operation>(resource("operations", pending), signal),
    enabled: Boolean(pending),
    refetchInterval: ({ state }) => watchOperation(state.data) ? 750 : false,
  });
  async function refresh() {
    await client.invalidateQueries({ queryKey: ["project-deletion", actor.tenant_id, id] });
    for (const prefix of ["projects", "project", "workspaces", "events"]) {
      void client.invalidateQueries({ queryKey: [prefix, actor.tenant_id] });
    }
  }
  useEffect(() => {
    if (pending && operation.data && !watchOperation(operation.data)) {
      void refresh();
    }
  }, [pending, operation.data?.state]);
  if (preview.isError) return <ErrorPanel error={preview.error} retry={() => void preview.refetch()} />;
  return <div className="page">
    <Link className="console-link w-fit" to="/projects">{t("全部项目", "All projects")}</Link>
    <DataState query={preview}>{(item) => {
      const { inventory, retention_days: retention, version, grant } = item;
      const archived = item.state === "archived";
      const reviewable = archived || item.state === "active";
      const waiting = Boolean(pending && (!operation.data || watchOperation(operation.data)));
      const validDays = /^[1-9][0-9]*$/.test(days) && Number(days) <= 3650 && Number(days) !== retention;
      const rule = t(
        `操作生效后立即关闭普通访问。默认保留 7 天，本次保留 ${retention} 天，每天为 24 小时。可在 UTC 截止前取消。到期只清理本项目独占的内容，保留历史清单、审计和独立备份。凭据自然到期不终止已生效的保留策略，显式撤销或权限变更会阻止回收。`,
        `Access closes on acceptance by the worker. Retention defaults to 7 days. This request retains data for ${retention} full 24-hour days. Cancel before the UTC deadline. Cleanup removes exclusive content and keeps history, audit and independent backups. Natural key expiry leaves the active policy in place. Explicit revocation or membership changes stop cleanup.`,
      );
      return <>
        <PageHeading title={t("项目保留与删除", "Project retention and deletion")} description={item.name}
          refresh={false}
          action={<Button variant="outline" onClick={() => void refresh()} disabled={preview.isFetching}>
            <RefreshCw aria-hidden="true" />{t("刷新预览", "Refresh preview")}
          </Button>} />
        <Section title={t("项目状态", "Project status")}>
          <Facts items={[
            [t("项目", "Project"), reviewable ? <Link className="console-link break-all" to={path}>{id}</Link> : <code className="break-all">{id}</code>],
            [t("版本", "Version"), <code>{version}</code>],
            [t("状态", "Status"), <State value={item.state} />],
            [t("保留期", "Retention"), t(`${retention} 天`, `${retention} days`)],
          ]} />
          <p className="mt-3 text-sm text-muted-foreground">{rule}</p>
          {item.outcome === "scheduled" && item.purge_after && <p className="mt-3 font-medium">{t("可取消截止时间", "Cancellation deadline")} <time dateTime={item.purge_after}>{utc(item.purge_after)}</time></p>}
          {item.state === "deleted" && <p>{t(`项目已删除，待回收对象 ${item.pending_objects} 个。`, `Project deleted. Pending objects total ${item.pending_objects}.`)}</p>}
          {(pending || item.operation_id) && <Link className="console-link mt-3 block" to={resource("operations", pending || item.operation_id || "")}>
            {t("查看删除操作", "View deletion operation")} {operation.data && <State value={operation.data.state} />}
          </Link>}
          {item.state === "active" && <p className="mt-3">{t("如需删除，先在项目详情页归档。", "Archive the project from its details before deletion.")}</p>}
          {(archived || item.can_cancel) && <div className="mt-4">
            <ActionDialog variant="outline" disabled={waiting} version={version}
              title={archived ? t("恢复项目", "Restore project") : t("取消删除", "Cancel deletion")}
              trigger={archived ? t("恢复项目", "Restore project") : t("取消删除", "Cancel deletion")}
              description={archived ? t("恢复为可使用的项目，已发出的删除授权失效。", "Reactivate the project and revoke unused deletion grants.") :
                t("中止删除并恢复为已归档项目。", "Stop deletion and return to the archived state.")}
              onSubmit={async (_, expected) => {
                await api.write("POST", path + "/restore", undefined, expected);
                setPending("");
                await refresh();
              }} />
          </div>}
        </Section>
        {item.blockers.length > 0 && <Section title={t("阻止删除的引用", "Deletion blockers")}>
          <ul tabIndex={0} className="record-list">{item.blockers.map((ref) => <li key={ref.kind}>
            <strong>{ref.count} × </strong>{t(remedies[ref.kind] ?? ref.remedy, ref.remedy)}
          </li>)}</ul>
        </Section>}
        {reviewable && <Section title={t("影响范围", "Affected resources")}>
          <Facts items={[
            [t("版本清单", "Revision manifests"), inventory.revisions],
            [t("工作副本", "Workspaces"), inventory.workspaces],
            [t("检查点", "Checkpoints"), inventory.checkpoints],
            [t("内容对象", "Content objects"), inventory.objects],
            [t("独占字节", "Exclusive bytes"), inventory.exclusive_bytes.toLocaleString()],
            [t("共享字节", "Shared bytes"), inventory.shared_bytes.toLocaleString()],
          ]} />
          <p className="mt-3 text-sm text-muted-foreground">{t("到期清理后，历史清单无法恢复已回收的数据。请先核对独立备份。", "Manifests cannot restore reclaimed bytes. Verify an independent backup before approval.")}</p>
        </Section>}
        {archived && <Section title={t("删除授权", "Deletion approval")}>
          <div className="page-tools items-end gap-3">
            <div className="grid gap-2">
              <Label htmlFor="retention-days">{t("保留天数（1–3650）", "Retention days (1–3650)")}</Label>
              <Input id="retention-days" type="number" min={1} max={3650} value={days} onChange={(event) => setDays(event.target.value)} placeholder={String(retention)} />
            </div>
            <ActionDialog variant="outline" version={version} disabled={!validDays || waiting}
              title={t("保存保留期", "Save retention")} trigger={t("保存保留期", "Save retention")}
              description={t(`保留期将改为 ${days} 天，已有删除授权将失效。`, `Set retention to ${days} days and revoke outstanding grants.`)}
              onSubmit={async (_, expected) => {
                await api.write("PUT", path + "/retention", { retention_days: Number(days) }, expected);
                setDays("");
                await refresh();
              }} />
          </div>
          {item.request_digest && <p className="mt-4 text-sm">{t("操作摘要", "Request digest")} <code className="break-all">{item.request_digest}</code></p>}
          {grant && <p className="mt-3">{t("授权截止", "Grant expires")} <time dateTime={grant.expires_at}>{utc(grant.expires_at)}</time></p>}
          <div className="page-tools mt-4" key={item.request_digest}>
            {grant ? <>
              <ActionDialog variant="outline" version={version} disabled={waiting} title={t("撤销授权", "Revoke approval")} trigger={t("撤销授权", "Revoke approval")}
                description={t("此授权将无法再用于删除。", "This approval will no longer authorize deletion.")}
                onSubmit={async (_, expected) => {
                  await api.write("DELETE", path + resource("deletion-grants", grant.grant_id), undefined, expected);
                  await refresh();
                }} />
              <ActionDialog variant="destructive" version={version} disabled={waiting || item.blockers.length > 0}
                title={t("安排删除", "Schedule deletion")} trigger={t("安排删除", "Schedule deletion")}
                description={`${item.name} · v${version}. ${rule}`}
                onSubmit={async (_, expected) => {
                  const op = await api.write<Operation>("DELETE", path, undefined, expected);
                  client.setQueryData(["operation", actor.tenant_id, op.operation_id], op);
                  setPending(op.operation_id);
                  await refresh();
                }} />
            </> : <ActionDialog variant="destructive" disabled={waiting || item.blockers.length > 0} version={version}
              trigger={t("批准删除", "Approve deletion")} title={t("批准删除", "Approve deletion")}
              description={`${item.name} · v${version}. ${rule}`}
              fields={<div className="text-sm">
                <p>{t("本次仅授权当前管理员和凭据，最长有效 5 分钟。期间可通过 REST 或 MCP 提交一次删除。", "This administrator and key may submit the deletion once via REST or MCP within five minutes.")}</p>
                <code className="break-all">{item.request_digest}</code>
              </div>}
              onSubmit={async (_, expected) => {
                await api.write("POST", path + "/deletion-grants", { request_digest: item.request_digest }, expected);
                await refresh();
              }} />}
          </div>
        </Section>}
      </>;
    }}</DataState>
  </div>;
}
