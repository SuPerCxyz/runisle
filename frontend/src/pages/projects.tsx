import { Choice, ChoiceItem } from "@/components/choice";
import { ProjectMembers, useProjectAccess } from "@/components/project-access";
import { useState } from "react";
import { Link, useNavigate, useParams } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { Archive, Pencil, Plus } from "lucide-react";
import { queryPath, resource, type Operation, type Page, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { useIsMobile } from "@/hooks/use-mobile";
import { ActionDialog } from "@/components/action-dialog";
import { DataTable, Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Label } from "@/components/ui/label";
import { ProjectStorage } from "./workspaces";
import { ProjectFeatureLinks } from "@/components/project-navigation";

export const projectKinds: Record<string, [string, string]> = {
  empty: ["空项目", "Empty project"],
  target_only: ["仅测试目标", "Test targets only"],
  git: ["Git", "Git"],
  directory: ["目录", "Directory"],
  archive: ["归档文件", "Archive"],
  artifact: ["产物", "Artifact"],
  mixed: ["多来源", "Multiple sources"],
};

export function Projects() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const isMobile = useIsMobile();
  const [draftName, setDraftName] = useState("");
  const [name, setName] = useState("");
  const [state, setState] = useState("");
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const navigate = useNavigate();
  const client = useQueryClient();
  const projects = useQuery({
    queryKey: ["projects", actor.tenant_id, name, state, cursor, actor.user_id], refetchInterval: 5_000, retry: false, gcTime: 0,
    queryFn: ({ signal }) => api.read<Page<Project>>(queryPath("/projects", { name, state, cursor, limit: 25 }), signal),
  });
  const columns: ColumnDef<Project>[] = [
    {
      accessorKey: "name", header: t("项目名称", "Project name"),
      cell: ({ row }) => <Link className="console-link font-medium" to={resource("projects", row.original.project_id) + (row.original.state === "deleting" ? "/deletion" : "")}>{row.original.name}</Link>,
    },
    { accessorKey: "project_kind", header: t("类型", "Type"), cell: ({ row }) => t(...(projectKinds[row.original.project_kind] ?? [row.original.project_kind, row.original.project_kind])) },
    { accessorKey: "state", header: t("状态", "Status"), cell: ({ row }) => <State value={row.original.state} /> },
  ];
  if (!isMobile) columns.push(
    { accessorKey: "version", header: t("版本", "Version"), cell: ({ row }) => <span className="font-mono">{row.original.version}</span> },
    { accessorKey: "project_id", header: "ID", cell: ({ row }) => <code className="text-xs">{row.original.project_id}</code> },
  );
  return (
    <div className="page">
      <PageHeading title={t("项目", "Projects")} description={t("管理项目、资源归属与访问权限。", "Manage projects, resource ownership and access.")}
        action={<>
          <Freshness at={projects.dataUpdatedAt} stale={projects.isError && !!projects.data} />
          {actor.role !== "viewer" && <ActionDialog
            trigger={<><Plus aria-hidden="true" />{t("新建项目", "New project")}</>}
            title={t("新建项目", "New project")} description={t("为新项目命名。", "Name the new project.")}
            name={{ label: t("项目名称", "Project name") }}
            onSubmit={async (value) => {
              const project = await api.write<Project>("POST", "/projects", { name: value, project_kind: "empty" });
              client.setQueryData(["project", actor.tenant_id, project.project_id], project);
              void client.invalidateQueries({ queryKey: ["projects", actor.tenant_id] });
              navigate(resource("projects", project.project_id));
            }}
          />}
        </>}
      />
      <section className="min-w-0" aria-label={t("项目列表", "Project list")}>
        <div className="page-tools mb-4 items-end">
          <form className="flex max-w-full items-end gap-2" onSubmit={(event) => {
            event.preventDefault();
            setName(draftName.trim());
            setCursors([]);
          }}>
            <div className="grid min-w-0 gap-2">
              <Label htmlFor="project-search">{t("按名称筛选", "Filter by name")}</Label>
              <Input id="project-search" type="search" maxLength={256} value={draftName} onChange={(event) => setDraftName(event.target.value)} />
            </div>
            <Button type="submit" variant="outline">{t("搜索", "Search")}</Button>
          </form>
          <div className="grid gap-2">
            <Label htmlFor="project-state">{t("项目状态", "Project status")}</Label>
            <Choice id="project-state" value={state} onValueChange={(choice) => { setState(choice); setCursors([]); }}>
              <ChoiceItem value="">{t("所有状态", "All statuses")}</ChoiceItem>
              <ChoiceItem value="active">{t("可用", "Active")}</ChoiceItem>
              <ChoiceItem value="archived">{t("已归档", "Archived")}</ChoiceItem>
            </Choice>
          </div>
        </div>
        <DataState query={projects}>{(result) => <>
          {result.items.length > 0
            ? <DataTable data={result.items} columns={columns} label={t("项目列表", "Project list")} />
            : <Empty>{name || state ? t("没有符合筛选条件的项目。", "No projects match these filters.") : t("此租户没有可见项目。", "No projects are visible in this tenant.")}</Empty>}
          <Pager page={cursors.length + 1} next={result.next_cursor}
            onBack={() => setCursors((values) => values.slice(0, -1))}
            onNext={(next) => setCursors((values) => [...values, next])} />
        </>}</DataState>
      </section>
    </div>
  );
}

export function ProjectDetail() {
  const { id = "" } = useParams();
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const navigate = useNavigate();
  const client = useQueryClient();
  const access = useProjectAccess(id);
  const key = ["project", actor.tenant_id, id];
  const path = resource("projects", id);
  const project = useQuery({
    queryKey: key, gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<Project>(path, signal),
  });
  async function refreshVersion() {
    const result = await project.refetch({ throwOnError: true });
    if (!result.data) throw new Error("Missing project.");
    return result.data.version;
  }

  if (project.isError) return <ErrorPanel error={project.error} retry={() => void project.refetch()} />;
  if (access.isError) return <ErrorPanel error={access.error} retry={() => void access.refetch()} />;
  return (
    <div className="page">
      <Link to="/projects" className="console-link w-fit">{t("全部项目", "All projects")}</Link>
      <DataState query={access}>{(permission) => <DataState query={project}>{(item) => {
        const writable = permission.can_write && item.state === "active";
        return <>
          <PageHeading title={item.name} description={item.project_id} action={writable && <>
            <ActionDialog
              trigger={<><Pencil aria-hidden="true" />{t("重命名", "Rename")}</>}
              title={t("重命名项目", "Rename project")} description={t("新的名称会显示在项目列表和项目切换菜单。", "The new name appears in the project list and switcher.")}
              name={{ label: t("项目名称", "Project name"), initial: item.name }} variant="outline"
              version={item.version} refreshVersion={refreshVersion}
              onSubmit={async (name, version) => {
                const updated = await api.write<Project>("PATCH", path, { name }, version);
                client.setQueryData(key, updated);
                void client.invalidateQueries({ queryKey: ["projects", actor.tenant_id] });
              }}
            />
            <ActionDialog
              trigger={<><Archive aria-hidden="true" />{t("归档", "Archive")}</>}
              title={t("归档项目", "Archive project")} description={t("完成后可在项目列表按归档状态查询。已有工作副本和检查点会保留。", "Find the project with the Archived filter once this completes. Existing workspaces and checkpoints are retained.")}
              variant="outline" version={item.version} refreshVersion={refreshVersion}
              onSubmit={async (_, version) => {
                const operation = await api.write<Operation>("POST", path + "/archive", undefined, version);
                client.setQueryData(["operation", actor.tenant_id, operation.operation_id], operation);
                void client.invalidateQueries({ queryKey: ["events", actor.tenant_id] });
                navigate(resource("operations", operation.operation_id));
              }}
            />
          </>} />
          <ProjectFeatureLinks projectID={id} />
          {actor.role === "admin" && <Link className="console-link w-fit" to={path + "/deletion"}>{t("项目保留与删除", "Project retention and deletion")}</Link>}
          <Section title={t("项目信息", "Project information")} action={<Freshness at={project.dataUpdatedAt} stale={project.isError} />}>
            <Facts items={[
              [t("状态", "Status"), <State value={item.state} />],
              [t("类型", "Type"), t(...(projectKinds[item.project_kind] ?? [item.project_kind, item.project_kind]))],
              [t("版本", "Version"), <code>{item.version}</code>],
            ]} />
          </Section>
          <ProjectMembers key={id} id={id} />
          <ProjectStorage key={id} projectID={id} writable={writable} />
        </>;
      }}</DataState>}</DataState>
    </div>
  );
}
