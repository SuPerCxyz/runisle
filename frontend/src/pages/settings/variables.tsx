import { Plus, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { usePreferences } from "@/lib/context";
import { variableIssue } from "./draft";
import type { DraftVariable } from "./model";

export function VariableFields({ items, change, personal }: {
  items: DraftVariable[]; change: (items: DraftVariable[]) => void; personal?: boolean;
}) {
  const { t } = usePreferences();
  const issue = variableIssue(items);
  const problems = {
    size: t("变量数量或容量超限。", "Variable count or size limit exceeded."),
    name: t("变量名须以大写字母开头，限大写字母、数字和下划线，至多 64 位。禁止系统保留名和凭据名。",
      "Use up to 64 uppercase letters, digits or underscores, starting with a letter. System and credential names are reserved."),
    value: t("请填写非空、非敏感的单行文本。", "Enter a non-sensitive, non-empty single line."),
    duplicate: t("变量名不能重复。", "Duplicate variable name."),
  };
  function update(index: number, patch: Partial<DraftVariable>) {
    change(items.map((v, i) => i === index ? { ...v, ...patch } : v));
  }
  return <fieldset className="grid min-w-0 gap-3 rounded-lg border p-3">
    <legend className="px-1 text-sm font-medium">{t("环境变量", "Environment variables")}</legend>
    <p className="text-sm text-muted-foreground">{t(
      "例如 LANG、PYTHONPATH、GOPROXY。最多 32 项，每个值 2 KiB，合计 16 KiB。不要填写密码、令牌或密钥。",
      "Examples include LANG, PYTHONPATH and GOPROXY. Up to 32 variables, 2 KiB each and 16 KiB total. Do not enter secrets.")}</p>
    {items.map((item, i) => <div key={i} className="grid min-w-0 gap-2 border-t pt-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="text-sm font-medium">{t("变量", "Variable")} {i+1}</span>
        {personal && <Label><Checkbox checked={item.enabled !== false} onCheckedChange={v => update(i, { enabled: v === true })}
          aria-label={t("启用变量 ", "Enable variable ") + (i+1)} />{t("启用", "Enabled")}</Label>}
        <Button type="button" variant="ghost" size="sm" aria-label={t("移除变量 ", "Remove variable ") + (i+1)}
          onClick={() => change(items.filter((_, index) => i !== index))}><Trash2 />{t("移除", "Remove")}</Button>
      </div>
      <Input aria-label={t("变量名 ", "Variable name ") + (i+1)} value={item.name} readOnly={!!item.saved}
        autoComplete="off" spellCheck={false} placeholder="LANG" onChange={e => update(i, { name: e.target.value })} />
      {item.value === undefined && item.saved ? <>
        <code className="break-all text-xs text-muted-foreground">SHA256 · {item.saved.sha256}</code>
        <Button type="button" variant="outline" size="sm" onClick={() => update(i, { value: "" })}>{t("替换变量值", "Replace value")}</Button>
      </> : <>
        <Input aria-label={t("变量值 ", "Variable value ") + (i+1)} value={item.value ?? ""} autoComplete="off"
          spellCheck={false} placeholder="C.UTF-8" onChange={e => update(i, { value: e.target.value })} />
        {item.saved && <Button type="button" variant="outline" size="sm" onClick={() => update(i, { value: undefined })}>{t("保留原值", "Keep original")}</Button>}
      </>}
    </div>)}
    {issue && <p role="alert" className="text-sm text-destructive">{problems[issue]}</p>}
    <Button className="w-fit" variant="outline" size="sm" type="button" disabled={items.length >= 32}
      onClick={() => change([...items, { name: "", value: "" }])}><Plus />{t("添加环境变量", "Add variable")}</Button>
  </fieldset>;
}
