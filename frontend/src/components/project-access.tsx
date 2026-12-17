import { Choice, ChoiceItem } from "@/components/choice";
import { useEffect, useMemo, useState } from "react";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { UserPlus } from "lucide-react";
import { newIdempotencyKey, queryPath, resource, type Actor, type Page, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { ActionDialog } from "./action-dialog";
import { Pager } from "./data-table";
import { DataState, ErrorPanel, Section } from "./page";

type GrantRole = "viewer" | "editor";
type Grant = { user_id: string; role: GrantRole; tenant_role: Actor["role"]; disabled: boolean };
type Access = Page<Grant> & {
  project_id: string; version: number; state: Project["state"]; owner_id?: string;
  role: GrantRole | "admin" | "owner"; can_write: boolean; can_manage: boolean;
};

export type ManagedProject = Project & { can_write: boolean };

export function useProjectAccess(id?: string, cursor?: string) {
  const { api, actor } = useApi();
  const login = useMemo(() => newIdempotencyKey(), [api]);
  const cache = useQueryClient();
  const view = useQuery({
    queryKey: ["project-access", actor.tenant_id, id, actor.user_id, login, cursor],
    queryFn: ({ signal }) => api.read<Access>(queryPath(resource("projects", id ?? "") + "/access", { limit: 10, cursor }), signal),
    enabled: !!id, retry: false, gcTime: 0, refetchOnMount: "always", refetchInterval: 5_000,
  });
  useEffect(() => {
    if (view.isError) void cache.invalidateQueries({ queryKey: ["projects", actor.tenant_id] });
  }, [view.isError, cache, actor.tenant_id]);
  return view;
}

export function ProjectMembers({ id }: { id: string }) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const [cursors, page] = useState<string[]>([]);
  const [notice, notify] = useState("");
  const [role, choose] = useState<GrantRole>("viewer");
  const access = useProjectAccess(id, cursors.at(-1));
  const path = resource("projects", id);
  const labels = {
    admin: t("租户管理员", "Tenant administrator"), owner: t("项目所有者", "Project owner"),
    editor: t("可编辑", "Editor"), viewer: t("只读", "Viewer"),
  };
  async function refreshVersion() {
    return (await access.refetch({ throwOnError: true })).data!.version;
  }
  async function change(user: string, version: number | undefined, next?: GrantRole) {
    const route = path + resource("members", user);
    await api.write(next ? "PATCH" : "DELETE", route, next ? { role: next } : undefined, version);
    if (access.data?.items.length === 1 && !next && cursors.length) page(cursors.slice(0, -1));
    if (next && !access.data?.items.some((row) => row.user_id === user)) page([]);
    await Promise.all(["project", "project-access", "projects"].map((key) =>
      cache.invalidateQueries({ queryKey: key === "projects" ? [key, actor.tenant_id] : [key, actor.tenant_id, id] })));
    choose("viewer");
    notify(next ? t(`已将 ${user} 的项目权限设为${labels[next]}`, `Set ${user} to ${labels[next]}`) :
      t(`已移除 ${user} 的项目授权`, `Removed the project grant for ${user}`));
  }
  if (access.isError) return <ErrorPanel error={access.error} retry={() => void access.refetch()} />;
  return <DataState query={access}>{(view) =>
    <Section title={t("项目访问权限", "Project access")}
      description={t(`你的权限为${labels[view.role]}。实际权限同时受租户角色与项目状态限制。`,
        `Your role is ${labels[view.role]}. Tenant role and project state also apply.`)}
      action={view.can_manage && view.can_write && <ActionDialog variant="outline"
        trigger={<><UserPlus aria-hidden="true" />{t("授权成员", "Grant access")}</>} title={t("设置项目权限", "Grant project access")}
        description={t("输入同一租户的成员 ID。已授权时会更新其角色。更改会使原有的连接器身份和项目密钥授权失效。",
          "Enter a member ID from this tenant. Existing grants are updated. Changes invalidate previous Connector identities and project secret grants.")}
        name={{ label: t("成员 ID", "Member ID") }} version={view.version} refreshVersion={refreshVersion}
        fields={<label className="grid min-w-0 gap-2 text-sm">{t("项目角色", "Project role")}
          <Choice value={role} onValueChange={(choice) => choose(choice as GrantRole)}>
            <ChoiceItem value="viewer">{labels.viewer}</ChoiceItem><ChoiceItem value="editor">{labels.editor}</ChoiceItem>
          </Choice></label>}
        onSubmit={(user, version) => change(user, version, role)} />}>
      {view.can_manage && <>
        <p className="text-sm">{t("项目所有者", "Owner")} <code className="break-all text-xs">{view.owner_id}</code></p>
        <p className="text-sm text-muted-foreground">{t("这里只列出单独授权。暂停租户成员会保留这些授权。若不希望恢复成员后重新生效，请移除该授权。管理员的租户权限单独生效。",
          "Only explicit grants are listed. Suspended members keep these grants unless removed. Administrator access applies separately.")}</p>
        {notice && <p role="status" className="break-all text-sm">{notice}</p>}
        {!view.items.length && <p className="text-sm text-muted-foreground">{t("尚无单独授权", "No explicit grants")}</p>}
        <ul tabIndex={0} className="record-list divide-y">{view.items.map((grant) => {
          const next = grant.role === "editor" ? "viewer" : "editor";
          return <li key={grant.user_id} className="justify-between">
            <div className="flex items-center gap-3"><code className="break-all text-xs">{grant.user_id}</code>
              <span className="text-sm">{labels[grant.role]} · {grant.disabled ? t("租户权限已暂停", "Tenant access suspended") :
                grant.tenant_role === "member" ? t("租户成员", "Tenant member") :
                grant.tenant_role === "viewer" ? t("租户仅允许查看", "Tenant limits to read only") : labels.admin}</span>
            </div>
            <div className="flex gap-2">
              {view.can_write && !grant.disabled && grant.tenant_role === "member" && <ActionDialog
                trigger={next === "editor" ? t("允许编辑", "Allow editing") : t("改为只读", "Make read-only")}
                title={t("更改项目权限", "Change project access")} variant="outline"
                description={t(`将 ${grant.user_id} 改为${labels[next]}，原连接器身份和项目密钥授权将失效。`,
                  `Set ${grant.user_id} to ${labels[next]}. Previous Connector identities and project secret grants will be invalidated.`)}
                version={view.version} refreshVersion={refreshVersion} onSubmit={(_, v) => change(grant.user_id, v, next)} />}
              <ActionDialog trigger={t("移除授权", "Remove grant")} title={t("移除项目授权", "Remove project grant")} variant="destructive"
                description={t(`移除 ${grant.user_id} 的项目授权。该操作不影响其他项目或租户管理员权限。`,
                  `Remove the grant for ${grant.user_id}. Other projects and tenant administrator privileges are unaffected.`)}
                version={view.version} refreshVersion={refreshVersion} onSubmit={(_, v) => change(grant.user_id, v)} />
            </div>
          </li>;
        })}</ul>
        <Pager page={cursors.length + 1} next={view.next_cursor} onBack={() => page(cursors.slice(0, -1))} onNext={(after) => page([...cursors, after])} />
      </>}
    </Section>
  }</DataState>;
}
