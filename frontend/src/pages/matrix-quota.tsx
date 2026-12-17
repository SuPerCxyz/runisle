import { useId, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Facts, Freshness, Section } from "@/components/page";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { resource } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import type { Preview } from "@/lib/test-runs";

type MatrixQuota = Preview["budget"] & { version: number };

export function MatrixQuotaSettings() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const prefix = useId();
  const key = ["matrix-quota", actor.tenant_id];
  const path = resource("tenants", actor.tenant_id) + "/matrix-quota";
  const query = useQuery({ queryKey: key, queryFn: ({ signal }) => api.read<MatrixQuota>(path, signal) });
  const fields = [
    { id: "max_cells", max: 24, label: t("组合上限", "Cell limit") },
    { id: "parallelism_limit", max: 4, label: t("并行上限", "Parallelism limit") },
    { id: "max_platform_attempts", max: 2, label: t("每组合平台尝试上限", "Platform attempts per cell") },
    { id: "timeout_seconds", max: 86400, label: t("运行总时长上限（秒）", "Overall run timeout (seconds)") },
  ] as const;
  const [values, setValues] = useState<Partial<Record<keyof Preview["budget"], string>>>({});
  const [saved, setSaved] = useState(false);
  const changes = fields.filter(({ id }) => values[id]);
  const update = (next: MatrixQuota) => {
    cache.setQueryData(key, next);
    return next.version;
  };
  return <Section title={t("测试矩阵预算", "Test matrix budgets")}
    description={t("每次运行独立计算预算。调低上限后，超限的预览和后续尝试将被阻止，已开始的尝试可继续收尾。",
      "Each run has its own budget. Lowering a limit blocks over-budget previews and further attempts. Attempts already in progress can finish.")}
    action={<Freshness at={query.dataUpdatedAt} stale={query.isError} />}>
    <DataState query={query}>{(item) => <>
      <Facts items={fields.map(({ id, label }) => [label, item[id].toLocaleString()])} />
      {saved && <p role="status" className="mt-3">{t("测试矩阵预算已更新。", "Test matrix budgets updated.")}</p>}
      <div className="mt-3 w-fit">
        <ActionDialog trigger={t("调整测试矩阵预算", "Edit matrix budgets")} title={t("保存测试矩阵预算", "Save matrix budgets")}
          description={t("留空保留当前值。平台尝试次数包含首次运行，所有尝试共用总时长。", "Blank fields keep their current values. The first attempt counts, and all attempts share the run timeout.")}
          variant="outline" version={item.version} submitDisabled={changes.length === 0}
          refreshVersion={async () => update(await api.read<MatrixQuota>(path))}
          fields={fields.map(({ id, max, label }) => <div key={id} className="grid gap-2">
            <Label htmlFor={prefix + id}>{label} · 1–{max}</Label>
            <Input id={prefix + id} type="number" min={1} max={max} step={1} placeholder={String(item[id])}
              value={values[id] ?? ""} onChange={(event) => { setValues({ ...values, [id]: event.target.value }); setSaved(false); }} />
          </div>)}
          onSubmit={async (_, version) => {
            const patch = Object.fromEntries(changes.map(({ id }) => [id, Number(values[id])]));
            update(await api.write<MatrixQuota>("PATCH", path, patch, version));
            setValues({});
            setSaved(true);
            void cache.invalidateQueries({ queryKey: ["audit", actor.tenant_id] });
          }} />
      </div>
    </>}</DataState>
  </Section>;
}
