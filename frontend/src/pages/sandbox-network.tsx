import { useState } from "react";
import { Link, useSearchParams } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { Pager } from "@/components/data-table";
import { DataState, Empty, ErrorPanel, Facts, Freshness, PageHeading, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { queryPath, resource, type Page, type Sandbox } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

import { OutboundPolicies } from "./settings/outbound-policies";
import { ProjectNetwork } from "./settings/project";

type Policy = { network_policy_id: string; mode: string; applied_generation: number; observed_at: string };

export default function SandboxNetwork() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const [params] = useSearchParams();
  const path = "/network-policies";
  const id = params.get("sandbox_id") ?? "";
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const boxes = useQuery({
    queryKey: ["network-sandboxes", actor.tenant_id, actor.user_id, cursor],
    queryFn: ({ signal }) => api.read<Page<Sandbox>>(queryPath("/sandboxes", { state: "RUNNING", cursor, limit: 25 }), signal),
    enabled: !id, refetchInterval: 5000,
  });
  const selected = useQuery({
    queryKey: ["network-sandbox", actor.tenant_id, actor.user_id, id],
    queryFn: ({ signal }) => api.read<Sandbox>(resource("sandboxes", id), signal),
    enabled: Boolean(id), refetchInterval: 3000,
  });
  return <div className="page">
    <PageHeading title={t("网络策略", "Network policies")}
      description={t("在运行中的沙箱上验证网络隔离。请通过平台使用终端、文件和调试工具。",
        "Check network isolation on a running sandbox. Use the platform for terminals, files and debugging.")} />
    {!id && <>
      <OutboundPolicies />
      <ProjectNetwork />
    </>}
    {id ? <>
      <Link className="console-link w-fit" to={path}>{t("选择其他沙箱", "Choose another sandbox")}</Link>
      {selected.isError ? <ErrorPanel error={selected.error} /> : <DataState query={selected}>{(item) => <Settings key={id} item={item} stale={selected.isError} />}</DataState>}
    </> : <section className="min-w-0" aria-label={t("运行中的沙箱", "Running sandboxes")}>
      <h2 className="mb-3 text-base font-semibold">{t("运行中的沙箱", "Running sandboxes")}</h2>
      {boxes.isError ? <ErrorPanel error={boxes.error} /> : <DataState query={boxes}>{({ items, next_cursor }) => <>
        {items.length === 0 ? <Empty>{t("没有运行中的沙箱。", "No running sandboxes.")}</Empty> :
          <ul tabIndex={0} className="record-list divide-y rounded-md border">{items.map((item) => <li key={item.sandbox_id} className="justify-between">
            <div className="flex items-baseline gap-4"><code className="text-xs">{item.sandbox_id}</code><p className="text-xs text-muted-foreground">{item.provider_kind}</p></div>
            <Link className="console-link" to={queryPath(path, { sandbox_id: item.sandbox_id })}>{t("查看网络策略", "View network policy")}</Link>
          </li>)}</ul>}
        <Pager page={cursors.length + 1} next={next_cursor} onBack={() => setCursors((prev) => prev.slice(0, -1))}
          onNext={(value) => setCursors((prev) => [...prev, value])} />
      </>}</DataState>}
    </section>}
  </div>;
}

function Settings({ item, stale }: { item: Sandbox; stale: boolean }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const id = item.sandbox_id;
  const path = resource("sandboxes", id);
  const live = item.state === "RUNNING" && item.guest_agent_ready && !stale;
  const policy = useQuery({
    queryKey: ["network-profile", actor.tenant_id, actor.user_id, id],
    queryFn: ({ signal }) => api.read<Policy>(path + "/network", signal),
    enabled: live, refetchInterval: 10000, retry: false, gcTime: 0,
  });
  return <Section title={t("网络隔离", "Network isolation")} action={<><Link to={path} className="console-link break-all">{id}</Link>
    {live && <Button type="button" variant="outline" onClick={() => void policy.refetch()} disabled={policy.isFetching}>
      {policy.isFetching ? t("正在验证", "Verifying") : t("重新验证", "Verify again")}
    </Button>}</>}>
    {!live ? <Empty>{t("沙箱未就绪，请检查运行状态。", "The sandbox is not ready. Check its runtime state.")}</Empty> : <>
      {policy.isError ? <ErrorPanel error={policy.error} /> : <DataState query={policy}>{(data) =>
        <Facts items={[
          [t("当前策略", "Current policy"), data.network_policy_id],
          [t("外部入站", "External ingress"), t("平台已禁用", "Disabled by the platform")],
          [t("出站访问", "Outbound access"), data.mode === "disabled" ? t("禁止访问外部网络", "External network access denied") : data.mode === "restricted" ? t("受项目及沙箱规则约束", "Restricted by project and sandbox rules") : data.mode === "allowlist" ? t("仅白名单", "Allowlist only") : data.mode === "business" ? t("允许公网出站", "Public outbound") : data.mode],
          [t("外部 DNS", "External DNS"), data.mode === "disabled" ? t("受隔离策略阻止", "Blocked by isolation") : t("未验证", "Unverified")],
          [t("策略代次", "Generation"), data.applied_generation],
          [t("验证时间", "Verified"), date(data.observed_at)],
        ]} />
      }</DataState>}
      <div className="page-tools mt-4">
        <Freshness at={policy.dataUpdatedAt} stale={policy.isError} />
      </div>
    </>}
  </Section>;
}
