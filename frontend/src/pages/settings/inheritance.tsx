import { useQuery } from "@tanstack/react-query";
import { useApi, usePreferences } from "@/lib/context";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { FileFields } from "./home-files";
import { VariableFields } from "./variables";
import { effectiveIssue, invalidDraft, type Draft } from "./draft";
import type { Personal } from "./model";

export const personalPath = "/me/guest-settings";
export function usePersonal(enabled = true) {
  const { api, actor } = useApi();
  return useQuery({
    queryKey: ["personal-settings", actor.tenant_id, actor.user_id],
    queryFn: ({ signal }) => api.read<Personal>(personalPath, signal),
    enabled, retry: false, gcTime: 0, refetchInterval: 15000,
  });
}

type Props = { value: Draft; profile?: Personal; change?: (v: Draft) => void };
export function Inheritance({ value, profile, change }: Props) {
  const { t } = usePreferences();
  const title = t("自动继承我的沙箱配置", "Inherit my sandbox settings");
  const files = profile?.home_files ?? [], vars = profile?.variables ?? [];
  const entries = [
    ...Array.from(new Set([...files.map(f => f.path), ...value.skipFiles])).map(key => ({ key, file: true })),
    ...Array.from(new Set([...vars.map(v => v.name), ...value.skipVariables])).map(key => ({ key, file: false })),
  ];
  return <div className="grid min-w-0 gap-2 text-sm">
    {change ? <Label className="flex items-center gap-2"><Checkbox checked={value.enabled}
      onCheckedChange={v => change({ ...value, enabled: v === true })} />{title}</Label>
      : <span className="font-medium">{value.enabled ? t("自动继承", "Inheritance enabled") : t("不继承个人配置", "Inheritance off")}</span>}
    {value.enabled && <>
      <p className="text-xs text-muted-foreground">{t(
        "启动时使用所有者最新配置。本机同名项优先，移除覆盖后恢复继承。排除项仅在此沙箱跳过。",
        "Startup uses the owner's latest settings. Local overrides take priority. Remove one to inherit again. Exclusions apply here only.")}</p>
      {profile && <p>{t("个人配置版本", "Personal version")} {profile.version} · {profile.enabled
        ? (entries.length ? t("已启用", "Enabled") : t("暂无个人配置", "No personal settings"))
        : t("个人配置已停用", "Personal settings paused")}</p>}
      {!!entries.length && <div className={change ? "grid min-w-0 gap-2" : "record-list gap-2"} tabIndex={change ? undefined : 0}>{entries.map(({ key, file }) => {
        const field = file ? "skipFiles" : "skipVariables";
        const skipped = value[field].includes(key);
        const override = file ? value.files.some(f => f.path === key) : value.variables.some(v => v.name === key);
        const saved = file ? files.find(f => f.path === key) : vars.find(v => v.name === key);
        const status = override ? t("本机覆盖", "Overridden") : skipped ? t("已排除", "Excluded")
          : !profile?.enabled || saved?.enabled === false ? t("已停用", "Paused") : t("继承", "Inherited");
        return <div key={field+key} className="flex flex-wrap items-center gap-2 rounded-md border p-2">
          <code className="min-w-0 flex-1 break-all text-xs">{file ? "$HOME/" : ""}{key}</code>
          <span className="text-xs text-muted-foreground">{status}</span>
          {change && !override && <Button type="button" variant="outline" size="sm"
            aria-label={(skipped ? t("恢复继承 ", "Restore ") : t("排除 ", "Exclude ")) + key}
            onClick={() => change({ ...value, [field]: skipped ? value[field].filter(x => x !== key) : [...value[field], key] })}>
            {skipped ? t("恢复继承", "Restore") : t("排除", "Exclude")}</Button>}
        </div>;
      })}</div>}
      {change && !invalidDraft(value) && effectiveIssue(value, profile) && <p role="alert" className="text-destructive">
        {t("合并后存在路径冲突或超过上限，请排除部分继承项。", "Combined settings conflict or exceed limits. Exclude inherited entries.")}</p>}
    </>}
  </div>;
}
export function ConfigFields({ value, change, profile, personal }: Props & { change: (v: Draft) => void; personal?: boolean }) {
  const { t } = usePreferences();
  return <>
    {personal ? <Label><Checkbox checked={value.enabled} onCheckedChange={v => change({ ...value, enabled: v === true })} />
      {t("启用个人配置", "Enable personal settings")}</Label>
      : <Inheritance value={value} change={change} profile={profile} />}
    <FileFields personal={personal} files={value.files} change={files => change({ ...value, files,
      skipFiles: value.skipFiles.filter(key => !files.some(f => f.path === key)) })} />
    <VariableFields personal={personal} items={value.variables} change={variables => change({ ...value, variables,
      skipVariables: value.skipVariables.filter(key => !variables.some(v => v.name === key)) })} />
  </>;
}
