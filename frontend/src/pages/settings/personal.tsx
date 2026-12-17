import { useState } from "react";
import { useQueryClient } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { FileText, Variable } from "lucide-react";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Freshness, PageHeading, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { useApi, usePreferences } from "@/lib/context";
import { draft, encodeDraft, invalidDraft } from "./draft";
import { ConfigFields, personalPath, usePersonal } from "./inheritance";
import type { Personal } from "./model";

export function PersonalPage() {
  const { t } = usePreferences();
  const profile = usePersonal();
  return <div className="page">
    <PageHeading title={t("我的沙箱配置", "My sandbox settings")}
      description={t("当前租户内，同一账号的网页登录和 API 密钥共用。修改后在下次启动时应用，运行中的沙箱保持不变。",
        "Shared across web sign-in and API keys for your account in this tenant. Changes apply at the next start, leaving running sandboxes unchanged.")}
      action={<Button variant="outline" asChild><Link to="/sandboxes">{t("全部沙箱", "All sandboxes")}</Link></Button>} />
    <Section title={t("启动时自动注入", "Apply at startup")} action={<Freshness at={profile.dataUpdatedAt} stale={profile.isError} />}>
      <DataState query={profile}>{data => <PersonalSummary data={data} reload={async () =>
        (await profile.refetch({ throwOnError: true })).data!} />}</DataState>
    </Section>
    <p className="text-sm text-muted-foreground">{t(
      "新建独立 Native 沙箱默认继承。已有沙箱可在详情开启。仅限非敏感文本，保存后不回显内容。配置不会自动启用网络，也不会下载软件包。",
      "New standalone Native sandboxes inherit by default. Enable it on existing sandboxes in their details. Only non-sensitive text is allowed. Values are hidden after saving. Settings never grant network access or download packages.")}</p>
  </div>;
}

function PersonalSummary({ data, reload }: { data: Personal; reload: () => Promise<Personal> }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const [before, setBefore] = useState(data);
  const [value, set] = useState(() => draft(data));
  const [confirmed, confirm] = useState(false);
  function prepare(next: Personal) {
    setBefore(next);
    set(draft(next));
    confirm(false);
  }
  const removed = [
    ...(before.home_files ?? []).filter(f => !value.files.some(d => d.saved?.path === f.path)).map(f => f.path),
    ...(before.variables ?? []).filter(v => !value.variables.some(d => d.saved?.name === v.name)).map(v => v.name),
  ];
  const entries = [
    ...(data.home_files ?? []).map(f => ({ ...f, key: "$HOME/" + f.path, Icon: FileText })),
    ...(data.variables ?? []).map(v => ({ ...v, key: v.name, Icon: Variable })),
  ];
  const input = encodeDraft(value, true);
  const modified = JSON.stringify(input) !== JSON.stringify(encodeDraft(draft(before), true));
  return <div className="grid gap-4">
    <div className="page-tools w-full [&>span]:me-auto">
      <span className="text-sm font-medium">{data.enabled ? t("已启用", "Enabled") : t("已停用", "Paused")} · {t("版本", "Version")} {data.version}</span>
      {actor.role !== "viewer" && <ActionDialog reloadDraft trigger={t("编辑个人配置", "Edit personal settings")}
        title={t("保存个人配置", "Save personal settings")} description={t(
          "只保存非敏感文本。文件和变量对沙箱内的程序可见。停用后保留设置，移除将删除个人条目。",
          "Non-sensitive text only. Programs in the sandbox can read these settings. Pausing preserves entries. Removing deletes them.")}
        version={data.version} onPrepare={() => prepare(data)} onDismiss={() => set(draft())}
        refreshVersion={async () => { const fresh = await reload(); prepare(fresh); return fresh.version; }}
        fields={<>
          <ConfigFields personal value={value} change={v => { set(v); confirm(false); }} />
          {!!removed.length && <Label className="flex gap-2 break-all"><Checkbox checked={confirmed} onCheckedChange={v => confirm(v === true)} />
            {t("确认移除以下配置", "Confirm removal of")} · {removed.join(", ")}</Label>}
        </>}
        submitDisabled={!modified || invalidDraft(value) || (!!removed.length && !confirmed)}
        onSubmit={async (_, version) => {
          const next = await api.write<Personal>("PUT", personalPath, input, version);
          cache.setQueryData(["personal-settings", actor.tenant_id, actor.user_id], next);
          await cache.invalidateQueries({ queryKey: ["sandbox-settings"] });
        }} />}
    </div>
    {!entries.length ? <Empty>{t("尚未添加文件或环境变量。", "No files or variables yet.")}</Empty> :
      <ul tabIndex={0} className="record-list divide-y rounded-md border">{entries.map(({ key, Icon, enabled, size_bytes, sha256 }) =>
        <li key={key} className="text-sm">
          <Icon className="mt-0.5 size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
          <div className="flex flex-1 items-center justify-between gap-4">
            <div className="flex items-center gap-2">
              <code className="break-all font-medium">{key}</code>
              <span>{enabled === false ? t("已停用", "Paused") : t("已启用", "Enabled")}</span>
            </div>
            <span className="break-all font-mono text-xs text-muted-foreground">{size_bytes} B · SHA256 · {sha256}</span>
          </div>
        </li>)}</ul>}
  </div>;
}
