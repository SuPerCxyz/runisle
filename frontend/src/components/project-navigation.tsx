import type { ReactNode } from "react";
import { Link, NavLink } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { resource, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { DataState, ErrorPanel } from "./page";
import { useProjectAccess, type ManagedProject } from "./project-access";

export function ProjectCollection({ projectID, children }: { projectID: string; children: (project: ManagedProject) => ReactNode }) {
  const { api, actor } = useApi();
  const path = resource("projects", projectID);
  const access = useProjectAccess(projectID);
  const query = useQuery({ queryKey: ["project", actor.tenant_id, projectID], gcTime: 0, retry: false, queryFn: ({ signal }) => api.read<Project>(path, signal) });
  if (access.isError) return <ErrorPanel error={access.error} retry={() => void access.refetch()} />;
  if (query.isError) return <ErrorPanel error={query.error} retry={() => void query.refetch()} />;
  return <div className="page"><DataState query={access}>{(permission) => <DataState query={query}>{(project) => <>
    <Link to={path} className="console-link w-fit max-w-full break-words">{project.name}</Link>
    <ProjectFeatureLinks projectID={projectID} />
    {children({ ...project, can_write: permission.can_write && project.state === "active" })}
  </>}</DataState>}</DataState></div>;
}

export function ProjectFeatureLinks({ projectID }: { projectID: string }) {
  const { t } = usePreferences();
  const root = resource("projects", projectID);
  const entries = [
    ["", t("项目详情", "Project details")],
    ["environments", t("环境配置", "Environments")],
    ["environment-history", t("环境历史", "Environment history")],
  ];
  return <nav className="flex w-fit max-w-full flex-wrap items-center gap-1 rounded-lg bg-muted p-1" aria-label={t("项目功能", "Project features")}>
    {entries.map(([value, label]) => <NavLink key={value} end className="inline-flex min-h-7 items-center rounded-md px-2 py-1 text-sm font-medium transition-colors hover:text-foreground aria-[current=page]:bg-background aria-[current=page]:shadow-sm" to={value ? root + "/" + value : root}>{label}</NavLink>)}
  </nav>;
}
