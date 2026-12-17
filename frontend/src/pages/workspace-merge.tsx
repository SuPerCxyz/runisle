import { useState, type FormEvent } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { ErrorPanel, Facts, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { resource, type Operation, type Workspace } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type MergePlan = {
  merge_plan_id: string;
  source_workspace_id: string;
  target_workspace_id: string;
  target_generation: number;
  expires_at: string;
  changed_files: string[];
  conflicts: string[];
};

export function WorkspaceMerge({ target, writable }: { target: Workspace; writable: boolean }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const cache = useQueryClient();
  const [source, setSource] = useState("");
  const [result, setResult] = useState<Operation>();
  const path = resource("workspaces", target.workspace_id);
  const preview = useMutation({
    mutationFn: () => api.write<MergePlan>("POST", path + "/merge-plans", {
      source_workspace_id: source.trim(), base_revision: target.base_revision,
    }),
  });
  function planMerge(event: FormEvent) {
    event.preventDefault();
    if (preview.isPending || !source.trim() || source.trim() === target.workspace_id) return;
    setResult(undefined);
    preview.mutate();
  }
  const plan = preview.data;
  const outdated = plan && (plan.target_generation !== target.current_generation || Date.parse(plan.expires_at) <= Date.now());
  return <Section title={t("工作副本合并", "Merge workspaces")}
    description={t("先保存源和目标的检查点，再审阅相对共同基线的文件变更。", "Save both workspaces, then review their file changes against the common base.")}>
    <form onSubmit={planMerge} className="grid gap-2">
      <label className="grid gap-1">{t("源工作副本 ID", "Source workspace ID")}
        <Input value={source} required maxLength={128} disabled={preview.isPending} onChange={(event) => {
          setSource(event.target.value); setResult(undefined); preview.reset();
        }} />
      </label>
      <Button type="submit" className="w-fit" variant="outline"
        disabled={preview.isPending || !source.trim() || source.trim() === target.workspace_id}>
        {preview.isPending ? t("正在比较", "Comparing") : t("预览合并", "Preview merge")}
      </Button>
    </form>
    {preview.error && <ErrorPanel error={preview.error} />}
    {plan && <div className="mt-3 grid gap-3 border-t pt-3">
      <Facts items={[
        [t("合并计划", "Merge plan"), <code className="break-all text-xs">{plan.merge_plan_id}</code>],
        [t("目标代数", "Target generation"), plan.target_generation],
        [t("计划到期", "Plan expires"), <time dateTime={plan.expires_at}>{date(plan.expires_at)}</time>],
      ]} />
      {([[t("文件变更", "File changes"), plan.changed_files], [t("文件冲突", "Conflicting paths"), plan.conflicts]] as const)
        .map(([label, paths]) => <div key={label}>
          <span className="font-medium">{label} ({paths.length})</span>
          {!!paths.length && <ul aria-label={label} className="max-h-48 overflow-auto">{paths.map((file) =>
            <li key={file}><code className="whitespace-pre-wrap break-all text-xs">{file}</code></li>)}</ul>}
        </div>)}
      {result ? <div className="flex flex-wrap items-center gap-3" role="status">
        <State value={result.state} /><Link className="console-link" to={resource("operations", result.operation_id)}>{t("查看合并操作", "View merge operation")}</Link>
      </div> : <>
        {!!plan.conflicts.length && <p role="status">{t("请在独立工作副本中解决冲突，保存后重新预览。", "Resolve the conflicting paths in a workspace, save a checkpoint, and preview again.")}</p>}
        {outdated && <p role="status">{t("计划已过期或目标代数已更新，请重新预览。", "The plan expired or the target changed. Preview a new merge.")}</p>}
        {writable && <div className="w-fit"><ActionDialog trigger={t("应用合并", "Apply merge")} title={t("合并到当前工作副本", "Merge into this workspace")}
          description={t(`将已审阅的文件变更应用到 ${target.name} 的第 ${plan.target_generation} 代。项目所有者或租户管理员可执行此操作。`,
            `Apply the reviewed file changes to generation ${plan.target_generation} of ${target.name}. This action requires the project owner or a tenant administrator.`)}
          disabled={outdated || plan.conflicts.length > 0 || !!target.writer_lease_owner}
          version={target.version} onSubmit={async (_, version) => {
            const operation = await api.write<Operation>("POST", path + "/merges", {
              merge_plan_id: plan.merge_plan_id, expected_target_generation: plan.target_generation,
            }, version);
            setResult(operation);
            cache.setQueryData(["operation", actor.tenant_id, operation.operation_id], operation);
            await Promise.all([
              cache.invalidateQueries({ queryKey: ["workspace", actor.tenant_id, target.workspace_id] }),
              cache.invalidateQueries({ queryKey: ["workspaces", actor.tenant_id] }),
              cache.invalidateQueries({ queryKey: ["events", actor.tenant_id] }),
            ]);
          }} /></div>}
      </>}
    </div>}
  </Section>;
}
