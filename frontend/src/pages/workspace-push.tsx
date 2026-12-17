import { useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { CloudUpload } from "lucide-react";
import { ActionDialog } from "@/components/action-dialog";
import { ErrorPanel, Facts } from "@/components/page";
import { newIdempotencyKey, resource, type Operation, type Workspace } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type Repository = NonNullable<Workspace["git_repositories"]>[number];
type Connection = {
  repository_id: string; purpose: string; remote_name: string; repository_url: string;
  credential_connection_id: string; version: number; expires_at: string;
};
type Plan = {
  project_id: string; repository_id: string; workspace_id: string; workspace_version: number; checkpoint_id: string;
  remote_name: string; source_revision: string; destination_ref: string; target_url: string;
  provider_instance_id: string; provider_repo_id?: string; secret_ref: string; secret_version: number;
  credential_connection_id: string; pack_bytes: number; expected_old_tip: string; new_tip: string; request_digest: string;
};
type Receipt = { state: string; plan: Plan; operation_id: string };
type Status = { approval_stale?: boolean; grant?: { grant_id: string; expires_at: string; request_digest: string }; approved_plan?: Plan; latest?: Receipt };

function PlanDetails({ plan }: { plan: Plan }) {
  const { t } = usePreferences();
  const code = (value: string) => <code className="break-all text-xs">{value}</code>;
  return <div className="grid min-w-0 gap-2">
    <Facts items={[
      [t("远端", "Remote"), code(plan.remote_name + " · " + plan.target_url)],
      [t("实例与仓库", "Instance and repository"), code(plan.provider_instance_id + " · " + (plan.provider_repo_id || plan.repository_id))],
      [t("目标分支", "Destination"), code(plan.destination_ref)],
      [t("远端原提交", "Expected tip"), /^0+$/.test(plan.expected_old_tip) ? t("新建分支", "New branch") : code(plan.expected_old_tip)],
      [t("将推送的提交", "Commit to push"), code(plan.new_tip)],
      [t("检查点", "Checkpoint"), code(plan.checkpoint_id)],
      [t("凭据引用", "Secret reference"), code(plan.secret_ref + " · v" + plan.secret_version)],
      [t("发送数据", "Upload size"), plan.pack_bytes + " B"],
      [t("审批摘要", "Review digest"), code(plan.request_digest)],
    ]} />
    <p className="text-sm">{t("仅发送此提交和可达历史。暂存区及工作树中尚未提交的修改不会发送。", "Send only this commit and its reachable history. Staged and uncommitted worktree changes stay here.")}</p>
  </div>;
}

export function WorkspacePush({ repository, workspace, disabled }: { repository: Repository; workspace: Workspace; disabled: boolean }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const session = useMemo(() => newIdempotencyKey(), [api]);
  const project = resource("projects", workspace.project_id);
  const repo = resource("repositories", repository.repository_id);
  const root = resource("workspaces", workspace.workspace_id) + repo + "/push-status";
  const [candidate, setCandidate] = useState<{ plan: Plan; session: string }>();
  const [chosen, setChosen] = useState("");
  const [destination, setDestination] = useState("refs/heads/runisle/" + workspace.workspace_id);
  const connections = useQuery({
    queryKey: ["push-connections", actor.tenant_id, project, session], retry: false, gcTime: 0,
    queryFn: ({ signal }) => api.read<Connection[]>(project + "/repository-connections", signal),
    refetchInterval: 15000,
  });
  const status = useQuery({
    queryKey: ["push-status", actor.tenant_id, root, session], retry: false, gcTime: 0,
    queryFn: ({ signal }) => api.read<Status>(root, signal),
    refetchInterval: ({ state }) => ["queued", "dispatched"].includes(state.data?.latest?.state ?? "") ? 800 : state.data?.grant ? 3000 : false,
  });
  if (connections.isError) return <ErrorPanel error={connections.error} retry={() => void connections.refetch()} />;
  if (status.isError) return <ErrorPanel error={status.error} retry={() => void status.refetch()} />;
  if (!connections.data || !status.data) return null;
  const targets = connections.data.filter(c => c.repository_id === repository.repository_id && c.purpose === "repository_push");
  const selected = targets.find(c => c.credential_connection_id === chosen) ?? (targets.length === 1 && !chosen ? targets[0] : undefined);
  const { grant, approved_plan: approved, latest } = status.data;
  const plan = approved ?? (candidate?.session === session ? candidate.plan : undefined);
  const valid = plan && !status.data.approval_stale && targets.some(c => c.credential_connection_id === plan.credential_connection_id && c.version === plan.secret_version &&
    c.repository_url === plan.target_url && Date.parse(c.expires_at) > Date.now()) && workspace.version === plan.workspace_version &&
    plan.new_tip === repository.head_oid && workspace.last_checkpoint_id === plan.checkpoint_id;
  const pending = latest && ["queued", "dispatched", "unknown"].includes(latest.state);
  const locked = !!pending || disabled || status.isFetching || connections.isFetching;
  const title = t("预览推送", "Preview push");
  const sync = async () => {
    setCandidate(undefined);
    await status.refetch();
    void cache.invalidateQueries({ queryKey: ["events", actor.tenant_id] });
  };
  const outcomes: Record<string, string> = {
    queued: t("已排队", "Queued"), dispatched: t("正在核验或发送", "Checking or sending"),
    unknown: t("回执不明，请核验远端。此分支禁止重发。", "Outcome unknown. Verify the branch. Sending again is blocked."),
    confirmed: t("已核实远端提交", "Remote commit confirmed"), cancelled: t("已取消", "Cancelled"),
    failed: t("未发送，请查看操作详情", "Not sent. Check the operation for details."), rejected: t("远端拒绝更新", "Update rejected by remote"),
  };
  return <div className="grid min-w-0 gap-3">
    {latest && <div role="status" className="flex flex-wrap items-center gap-2 text-sm">
      <Link className="console-link" to={resource("operations", latest.operation_id)}>{t("查看推送操作", "View push operation")}</Link>
      <code className="break-all text-xs">{latest.plan.destination_ref}</code>
      <span>{outcomes[latest.state]}</span>
      {latest.state === "unknown" && <ActionDialog trigger={t("核验远端", "Verify remote")} title={t("核验远端", "Verify remote")}
        description={t("只读取原目标分支。若提交相符，将记录核验结果并保留原操作的失败记录。", "Read the original branch only. A matching tip confirms the push and preserves the original failed operation.")}
        fields={<PlanDetails plan={latest.plan} />}
        variant="outline" onSubmit={async () => { await api.write("POST", repo + resource("pushes", latest.operation_id) + "/reconcile"); await sync(); }} />}
    </div>}
    {!targets.length && <p className="text-sm text-muted-foreground">{t("当前没有可用的推送连接。请检查本仓库的凭据授权。", "No push connection available. Check the credential authorization for this repository.")}</p>}
    <div className="flex flex-wrap gap-2">
      {!grant && !!targets.length && <ActionDialog title={title} trigger={<><CloudUpload aria-hidden="true" />{title}</>} disabled={locked}
        version={workspace.version} submitDisabled={!selected || !destination.startsWith("refs/heads/")} variant="outline"
        description={t("读取远端状态，核对分支并计算发送大小。此步骤不会更新远端。", "Inspect the remote tip and calculate upload size without changing the remote.")}
        fields={<>
          <label className="grid min-w-0 gap-2 text-sm">{t("推送连接", "Push connection")}
            <select className="max-w-full" required value={selected?.credential_connection_id ?? ""} onChange={event => setChosen(event.target.value)}>
              <option value="">{t("选择远端", "Choose a remote")}</option>
              {targets.map(c => <option key={c.credential_connection_id} value={c.credential_connection_id}>{c.remote_name} · v{c.version}</option>)}
            </select>
          </label>
          {selected && <code className="break-all text-xs">{selected.repository_url}</code>}
          <label className="grid min-w-0 gap-2 text-sm">{t("目标分支全名", "Full destination ref")}
            <input className="min-w-0" required maxLength={1024} value={destination} onChange={event => setDestination(event.target.value)} />
          </label>
        </>}
        onSubmit={async (_, version) => {
          if (!selected) return;
          setCandidate(undefined);
          const result = await api.write<Plan>("POST", repo + "/push-plans", {
            project_id: workspace.project_id, workspace_id: workspace.workspace_id, source_revision: repository.head_oid,
            remote_name: selected.remote_name, destination_ref: destination,
          }, version);
          setCandidate({ plan: result, session });
        }} />}
    </div>
    {plan && <div className="grid min-w-0 gap-3 rounded-md border p-3">
      <PlanDetails plan={plan} />
      {!valid && <p role="alert">{t("连接或工作版本已变更。请重新预览。", "The connection or workspace changed. Review a new plan.")}</p>}
      {grant && <p className="text-sm">{t("本次批准截止", "Approval expires")} <time>{new Date(grant.expires_at).toISOString()}</time></p>}
      <div className="flex flex-wrap gap-2">
        {!grant && <ActionDialog title={t("批准推送", "Approve push")} trigger={t("批准推送", "Approve push")}
          version={plan.workspace_version} disabled={locked || !valid}
          description={t("为当前账户和密钥批准此请求一次，最长 5 分钟。本项目此前未使用的推送批准会失效。", "Approve this exact request once for the current user and key, for up to five minutes. Earlier unused push approvals for this project expire.")}
          fields={<PlanDetails plan={plan} />}
          onSubmit={async (_, version) => { await api.write("POST", repo + "/push-grants", plan, version); await sync(); }} />}
        {grant && <>
          <ActionDialog title={t("撤销推送批准", "Revoke approval")} trigger={t("撤销推送批准", "Revoke approval")} version={plan.workspace_version} variant="outline"
            description={t("撤销尚未使用的批准，远端不会改变。", "Revoke the unused approval without changing the remote.")}
            onSubmit={async (_, version) => { await api.write("DELETE", project + repo + resource("push-grants", grant.grant_id), undefined, version); await sync(); }} />
          <ActionDialog title={t("执行推送", "Send push")} trigger={t("执行推送", "Send push")} version={plan.workspace_version}
            disabled={locked || !valid || grant.request_digest !== plan.request_digest || Date.parse(grant.expires_at) <= Date.now()}
            description={t("将更新指定远端分支。若原提交已变更，服务会拒绝推送。", "Update the selected remote branch only if its original tip is unchanged.")}
            fields={<PlanDetails plan={plan} />}
            onSubmit={async (_, version) => {
              const op = await api.write<Operation>("POST", repo + "/pushes", {
                project_id: plan.project_id, workspace_id: plan.workspace_id, source_revision: plan.source_revision,
                destination_ref: plan.destination_ref, remote_name: plan.remote_name,
              }, version);
              cache.setQueryData(["operation", actor.tenant_id, op.operation_id], op);
              await sync();
            }} />
        </>}
      </div>
    </div>}
  </div>;
}
