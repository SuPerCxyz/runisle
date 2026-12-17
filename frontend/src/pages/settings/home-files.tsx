import { FilePlus2, Trash2 } from "lucide-react";
import { usePreferences } from "@/lib/context";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { fileIssue, fileSize, type DraftFile } from "./model";

export function FileFields({ files, change, personal }: { personal?: boolean; files: DraftFile[]; change: (values: DraftFile[]) => void }) {
  const { t } = usePreferences();
  const issue = fileIssue(files);
  const problems = {
    json: t("请填写合法的 JSON。", "Enter valid JSON."),
    size: t("超出文件数量或容量限制。", "File count or size limit exceeded."),
    path: t("请填写 HOME 相对路径，最多 4 层、160 字节。支持 .gitconfig、ini、conf、cfg、toml、yaml、yml、json、properties、txt。", "Enter a path relative to HOME, up to 4 levels and 160 bytes. Use .gitconfig, ini, conf, cfg, toml, yaml, yml, json, properties or txt."),
    duplicate: t("文件名重复，或与另一个文件目录冲突。", "A duplicate path or directory conflict was found."),
    content: t("请填写非空纯文本，不能包含凭据或执行脚本。", "Enter non-empty plain text without credentials or scripts."),
  };
  function update(index: number, patch: Partial<DraftFile>) {
    change(files.map((f, i) => i === index ? { ...f, ...patch } : f));
  }
  return <fieldset className="grid min-w-0 gap-3 rounded-lg border p-3">
    <legend className="px-1 text-sm font-medium">{t("HOME 配置文件", "HOME configuration files")}</legend>
    <p className="text-sm text-muted-foreground">{t(
      "路径相对沙箱用户的 HOME。仅限非敏感 UTF-8 文本，不要粘贴凭据、私钥或脚本。最多 8 项，单项 16 KiB，合计 64 KiB。",
      "Paths are relative to the sandbox user's HOME. Only non-sensitive UTF-8 text. No credentials, private keys or scripts. Up to 8 files, 16 KiB each and 64 KiB total.")}</p>
    {files.map((f, index) => {
      const label = String(index + 1);
      return <div key={index} className="grid min-w-0 gap-2 border-t pt-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <span className="text-sm font-medium">{t("文件", "File")} {label} · {fileSize(f)} B</span>
          {personal && <Label><Checkbox checked={f.enabled !== false} onCheckedChange={v => update(index, { enabled: v === true })}
            aria-label={t("启用文件 ", "Enable file ") + label} />{t("启用", "Enabled")}</Label>}
          <Button type="button" variant="ghost" size="sm" aria-label={t("移除文件 ", "Remove file ") + label}
            onClick={() => change(files.filter((_, i) => i !== index))}><Trash2 />{t("移除", "Remove")}</Button>
        </div>
        <Input aria-label={t("配置路径 ", "File path ") + label} placeholder=".pip/pip.conf" autoComplete="off"
          value={f.path} readOnly={!!f.saved} onChange={e => update(index, { path: e.target.value.replace(/^(?:\$HOME|~)\//, "") })} />
        {f.content === undefined && f.saved ? <>
          <code className="break-all text-xs text-muted-foreground">SHA256 · {f.saved.sha256}</code>
          <Button type="button" variant="outline" size="sm" onClick={() => update(index, { content: "" })}>{t("替换内容", "Replace contents")}</Button>
        </> : <>
          <Textarea aria-label={t("配置内容 ", "File contents ") + label} value={f.content ?? ""}
            autoComplete="off" spellCheck={false} className="min-h-32 font-mono text-xs" onChange={e => update(index, { content: e.target.value })}
            placeholder={t("粘贴配置原文，保留缩进和换行", "Paste plain text with indentation and line breaks")} />
          {f.saved && <Button type="button" size="sm" variant="outline" onClick={() => update(index, { content: undefined })}>{t("保留原文件", "Keep original")}</Button>}
        </>}
        {f.path === ".gitconfig" && <p className="text-xs text-muted-foreground">{t(
          "仅支持 user.name、user.email、init.defaultBranch、core.autocrlf、pull.rebase。不可设置命令或凭据。",
          "Only user.name, user.email, init.defaultBranch, core.autocrlf and pull.rebase. No commands or credentials.")}</p>}
        {[".pip/pip.conf", ".config/pip/pip.conf"].includes(f.path) && <p className="text-xs text-muted-foreground">{t(
          "粘贴原始 pip.conf，平台不会替换源地址、下载软件包或自动开通网络。PIP_* 环境变量或虚拟环境设置可能覆盖此文件。",
          "Paste pip.conf as written. No index rewriting, package downloads or automatic network access. PIP_* or virtual environment settings can override it.")}</p>}
      </div>;
    })}
    {issue && <p role="alert" className="text-sm text-destructive">{problems[issue]}</p>}
    <div className="flex flex-wrap gap-2">
      <Button type="button" variant="outline" size="sm" disabled={files.length >= 8}
        onClick={() => change([...files, { path: "", content: "" }])}>
        <FilePlus2 />{t("添加配置文件", "Add configuration file")}
      </Button>
      <Button type="button" variant="outline" size="sm" disabled={files.length >= 8 || files.some(f => f.path === ".pip/pip.conf")}
        onClick={() => change([...files, { path: ".pip/pip.conf", content: "" }])}>
        <FilePlus2 />{t("添加 pip.conf", "Add pip.conf")}
      </Button>
      <Button type="button" variant="outline" size="sm" disabled={files.length >= 8 || files.some(f => f.path === ".gitconfig")}
        onClick={() => change([...files, { path: ".gitconfig", content: "" }])}>
        <FilePlus2 />{t("添加 .gitconfig", "Add .gitconfig")}
      </Button>
    </div>
  </fieldset>;
}
