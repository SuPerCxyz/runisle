import { useState } from "react";
import { Link, Navigate, useLocation, useParams, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Pager } from "@/components/data-table";
import { DataState, Empty, PageHeading, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { queryPath, resource, type Page, type Project } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

export default function TestProjects() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const { pathname } = useLocation();
  const { runID } = useParams();
  const [params] = useSearchParams();
  const plans = pathname === "/test-plans";
  const suffix = plans ? "/test-plans" : runID ? resource("test-runs", runID) : "/test-runs";
  const selected = params.get("project_id");
  const [draft, setDraft] = useState("");
  const [name, setName] = useState("");
  const [pages, setPages] = useState<string[]>([]);
  const cursor = pages.at(-1);
  const projects = useQuery({
    queryKey: ["test-projects", actor.tenant_id, name, cursor],
    queryFn: ({ signal }) => api.read<Page<Project>>(queryPath("/projects", { name, cursor, limit: 25 }), signal),
    enabled: !selected,
  });
  if (selected) return <Navigate replace to={resource("projects", selected) + suffix} />;
  return <div className="page">
    <PageHeading title={plans ? t("测试计划", "Test plans") : t("测试运行", "Test runs")} />
    <Section title={t("选择测试项目", "Choose a test project")}
      description={runID ? t(`选择运行 ${runID} 所属的项目。`, `Select the project that owns run ${runID}.`) : undefined}>
      <form className="mb-3 flex flex-wrap items-end gap-2" onSubmit={(event) => {
        event.preventDefault(); setName(draft.trim()); setPages([]);
      }}>
        <label className="grid gap-1">{t("项目名称", "Project name")}<Input type="search" value={draft} onChange={(event) => setDraft(event.target.value)} /></label>
        <Button type="submit" variant="outline">{t("查找项目", "Find projects")}</Button>
      </form>
      <DataState query={projects}>{(page) => <>
        {page.items.length ? <ul className="divide-y">{page.items.map((p) =>
          <li key={p.project_id} className="grid gap-1 py-2">
            <Link className="console-link w-fit max-w-full break-all" to={resource("projects", p.project_id) + suffix}>{p.name}</Link>
            <code className="break-all text-xs text-muted-foreground">{p.project_id}</code>
          </li>)}</ul> : <Empty>{t("没有匹配的可见项目。", "No accessible projects match this search.")}</Empty>}
        <Pager page={pages.length + 1} next={page.next_cursor} onBack={() => setPages((p) => p.slice(0, -1))}
          onNext={(next) => setPages((p) => [...p, next])} />
      </>}</DataState>
    </Section>
  </div>;
}
