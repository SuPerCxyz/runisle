import { useState, type FormEvent } from "react";
import { Link } from "react-router-dom";
import { useMutation, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { ErrorPanel, Facts, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { ApiError, resource, type Operation, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type SyncPlan = {
  sync_plan_id: string;
  project_id: string;
  base_generation: number;
  changed_files: string[];
  deleted_files: string[];
  conflicts: string[];
  missing_objects: string[];
  required_upload_bytes: number;
  requires_connector: boolean;
};

export function RepositorySync({ project, writable }: { project: Project; writable: boolean }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const [lookup, setLookup] = useState(!writable);
  const [reference, setReference] = useState("");
  const [operation, setOperation] = useState<Operation>();
  const existing = lookup || !writable;
  const planRequest = useMutation({
    mutationFn: async () => {
      const id = reference.trim();
      if (!existing) {
        return api.write<SyncPlan>("POST", resource("projects", project.project_id) + "/repository-sync-plans",
          { source_manifest_id: id, base_generation: project.version });
      }
      const value = await api.read<SyncPlan>(resource("sync-plans", id));
      if (value.project_id !== project.project_id) {
        throw new ApiError(404, "NOT_FOUND", t("当前项目中找不到此计划。", "This plan could not be found in the current project."));
      }
      return value;
    },
  });
  function clearResult() {
    planRequest.reset();
    setOperation(undefined);
  }
  function preview(event: FormEvent) {
    event.preventDefault();
    if (planRequest.isPending || !reference.trim()) return;
    setOperation(undefined);
    planRequest.mutate();
  }
  const plan = planRequest.data;
  const stale = plan && plan.base_generation !== project.version;
  return <Section title={t("Git 同步计划", "Git sync plan")}>
    <form onSubmit={preview}>
      <fieldset disabled={planRequest.isPending} className="grid gap-3">
        {writable && <label className="grid gap-1">{t("计划来源", "Plan source")}
          <select value={existing ? "plan" : "manifest"} onChange={(event) => {
            setLookup(event.target.value === "plan");
            setReference("");
            clearResult();
          }}>
            <option value="manifest">{t("从 Connector 暂存清单生成", "Preview a staged Connector manifest")}</option>
            <option value="plan">{t("打开已有计划", "Open a saved plan")}</option>
          </select>
        </label>}
        <label className="grid gap-1">{existing ? t("同步计划 ID", "Sync plan ID") : t("Connector 暂存清单 ID", "Staged Connector manifest ID")}
          <Input required maxLength={128} value={reference} onChange={(event) => {
            setReference(event.target.value);
            clearResult();
          }} />
        </label>
        <Button className="w-fit" variant="outline" disabled={!reference.trim() || planRequest.isPending}>
          {planRequest.isPending ? t("正在读取", "Loading") : t("审阅计划", "Review plan")}
        </Button>
      </fieldset>
    </form>
    {planRequest.error && <ErrorPanel error={planRequest.error} />}
    {plan && <div className="mt-4 grid gap-3 border-t pt-4">
      <Facts items={[
        [t("同步计划 ID", "Sync plan ID"), <code className="break-all">{plan.sync_plan_id}</code>],
        [t("项目基线版本", "Base project version"), plan.base_generation],
        [t("待上传字节", "Bytes to upload"), plan.required_upload_bytes.toLocaleString()],
      ]} />
      {([
        [t("新增或修改", "Added or changed"), plan.changed_files],
        [t("删除的文件", "Deleted files"), plan.deleted_files],
        [t("挂载冲突", "Mount conflicts"), plan.conflicts],
        [t("缺少的对象", "Missing objects"), plan.missing_objects],
      ] as const).map(([label, values]) => values.length > 0 && <details key={label}>
        <summary className="cursor-pointer">{label} ({values.length})</summary>
        <ul className="mt-1 max-h-48 overflow-auto">{values.map((value) =>
          <li key={value}><code className="break-all whitespace-pre-wrap text-xs">{value}</code></li>)}</ul>
      </details>)}
      {operation ? <div className="flex flex-wrap items-center gap-3" role="status">
        <State value={operation.state} />
        <Link className="console-link" to={resource("operations", operation.operation_id)}>{t("查看同步操作", "View sync operation")}</Link>
      </div> : <>
        {stale && <p role="status">{t("项目版本已更新，请用当前版本重新暂存并审阅计划。", "The project changed. Stage the files against its current version and review a new plan.")}</p>}
        {plan.requires_connector && <p role="status">{t("请用 Connector 补传缺少的对象后重新生成计划。", "Upload the missing objects with the Connector and generate a new plan.")}</p>}
        {writable && <div className="w-fit"><ActionDialog trigger={t("应用计划", "Apply plan")} title={t("发布 Git 来源版本", "Publish Git source revision")}
          description={t(`将审核的变更发布到项目 ${project.name}。现有工作副本独立保留。`, `Publish the reviewed changes to ${project.name}. Existing workspaces stay available separately.`)}
          disabled={stale || plan.requires_connector || plan.conflicts.length > 0}
          onSubmit={async () => {
            const projectKey = ["project", actor.tenant_id, project.project_id];
            let result: Operation;
            try {
              result = await api.write<Operation>("POST", resource("sync-plans", plan.sync_plan_id) + "/apply", undefined, plan.base_generation);
            } catch (error) {
              if (error instanceof ApiError && error.code === "STALE_VERSION") await cache.invalidateQueries({ queryKey: projectKey });
              throw error;
            }
            setOperation(result);
            cache.setQueryData(["operation", actor.tenant_id, result.operation_id], result);
            await Promise.all([
              cache.invalidateQueries({ queryKey: projectKey }),
              cache.invalidateQueries({ queryKey: ["projects", actor.tenant_id] }),
              cache.invalidateQueries({ queryKey: ["events", actor.tenant_id] }),
            ]);
          }} /></div>}
      </>}
    </div>}
  </Section>;
}
