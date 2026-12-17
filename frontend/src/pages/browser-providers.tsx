import { Link } from "react-router-dom";
import { useQuery } from "@tanstack/react-query";
import { ActionDialog } from "@/components/action-dialog";
import { DataState, Empty, Facts, Freshness, PageHeading, Section, State } from "@/components/page";
import { resource } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";

type BrowserProvider = {
  provider_id: string;
  provider_revision_id: string;
  display_name: string;
  state: string;
  endpoint_ref: string;
  network_policy_id: string;
  project_id: string;
  protocols: string[];
  credential_secret_refs: string[];
  probe: {
    state: string;
    reason?: string;
    observed_at: string;
    expires_at: string;
    observed: { browserName: string; browserVersion: string; platformName: string; "runisle:platformVersion"?: string };
  };
};

export function BrowserProviders() {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const query = useQuery({
    queryKey: ["browser-providers", actor.tenant_id],
    enabled: actor.role === "admin",
    queryFn: ({ signal }) => api.read<{ items: BrowserProvider[] }>("/browser-providers", signal),
  });
  return <div className="page">
    <PageHeading title={t("浏览器提供方", "Browser providers")} />
    {actor.role !== "admin" ? <Empty>{t("仅管理员可查看浏览器提供方。", "Only administrators may view browser providers.")}</Empty> :
      <DataState query={query}>{({ items }) => items.length ? items.map((provider) => {
        const probe = provider.probe;
        const observed = probe.observed;
        const expired = probe.state === "verified" && Date.parse(probe.expires_at) <= Date.now();
        return <Section key={provider.provider_id} title={provider.display_name} description={provider.provider_revision_id}
          action={<ActionDialog title={t("探测浏览器能力", "Probe browser capability")} trigger={t("探测能力", "Probe")}
            description={t("在登记的端点创建并关闭一个会话，核对浏览器和操作系统。", "Open and close a session at the registered endpoint to verify its browser and operating system.")}
            onSubmit={async () => {
              await api.write("POST", resource("browser-providers", provider.provider_id) + "/probe");
              await query.refetch({ throwOnError: true });
            }} />}>
          <div className="mb-2 flex flex-wrap justify-between gap-2">
            <State value={expired ? "stale" : probe.state || "unverified"} />
            <Freshness at={query.dataUpdatedAt} stale={query.isError} />
          </div>
          <Facts items={[
            [t("提供方", "Provider"), <code className="break-all">{provider.provider_id}</code>],
            [t("授权项目", "Authorized project"), <Link className="console-link break-all" to={resource("projects", provider.project_id)}>{provider.project_id}</Link>],
            [t("协议", "Protocols"), provider.protocols.join(", ")],
            [t("端点引用", "Endpoint reference"), provider.endpoint_ref],
            [t("网络策略", "Network policy"), provider.network_policy_id],
            [t("凭证引用", "Credential references"), provider.credential_secret_refs.join(", ") || "—"],
            [t("浏览器实测", "Observed browser"), [observed.browserName, observed.browserVersion].filter(Boolean).join(" ") || "—"],
            [t("操作系统实测", "Observed operating system"), [observed.platformName, observed["runisle:platformVersion"]].filter(Boolean).join(" ") || "—"],
            [t("最近探测", "Last probe"), probe.state ? date(probe.observed_at) : "—"],
            [t("诊断", "Diagnostic"), probe.reason || "—"],
          ]} />
        </Section>;
      }) : <Empty>{t("当前租户未登记远程浏览器。", "No remote browser is registered for this tenant.")}</Empty>}</DataState>}
  </div>;
}
