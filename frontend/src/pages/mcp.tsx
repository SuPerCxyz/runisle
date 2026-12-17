import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Copy } from "lucide-react";
import { toast } from "sonner";
import { DataState, Facts, PageHeading, Section } from "@/components/page";
import { Button } from "@/components/ui/button";
import { useApi, usePreferences } from "@/lib/context";

const loopback = "http://127.0.0.1:18898/mcp";

export function MCPConsole() {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const remote = window.location.origin + "/mcp";
  const [endpoint, choose] = useState(remote);
  const catalogue = useQuery({
    queryKey: ["mcp-tools", actor.tenant_id, actor.user_id],
    queryFn: ({ signal }) => api.read<{ protocol_versions: string[] }>("/mcp/tools", signal),
  });
  const sample = JSON.stringify({
    type: "http", url: endpoint, headers: { Authorization: t("Bearer <你的 API Key>", "Bearer <your API key>") },
  }, null, 2);
  async function copy() {
    try {
      await navigator.clipboard.writeText(sample);
      toast.success(t("已复制模板，请在客户端替换占位符", "Template copied. Replace the placeholder in your client."));
    } catch {
      toast.error(t("剪贴板不可用，请手动选择并复制下方模板。", "Clipboard unavailable. Select and copy the template manually."));
    }
  }
  return <div className="page">
    <PageHeading title={t("MCP 连接", "MCP connection")} description={t(
      "在受信的原生客户端使用独立 API 密钥。此页只生成模板，不读取或保存你的密钥。",
      "Use a separate API key in a trusted native client. This page generates a template without collecting or storing your key.")} />
    <Section title={t("连接配置", "Connection settings")} description={t(
      "适用于支持 type、url 和 headers 的单服务 JSON 客户端。", "For clients that accept a single JSON service with type, url and headers.")}>
      <div className="grid min-w-0 gap-4">
        <div className="page-tools">
          <Button size="sm" aria-pressed={endpoint === remote} variant={endpoint === remote ? "default" : "outline"}
            onClick={() => choose(remote)}>{t("页面访问地址", "Page address")}</Button>
          <Button size="sm" aria-pressed={endpoint === loopback} variant={endpoint === loopback ? "default" : "outline"}
            onClick={() => choose(loopback)}>{t("本机回环", "Local loopback")}</Button>
        </div>
        <p className="text-sm text-muted-foreground">{endpoint === loopback ? t(
          "本机回环仅限运行回环转发的工作站。页面访问地址是默认入口；其他客户端请使用页面访问地址并核对 CA 证书。",
          "Local loopback is for the workstation running the local tunnel. The page address is the default endpoint; other clients should use the page address and verify the CA certificate.")
          : t("默认使用当前页面访问地址 + /mcp。先向管理员核对公开 CA 证书指纹，在客户端信任该 CA 并确认地址与证书匹配。不要跳过 TLS 验证。",
            "Uses the current page address + /mcp by default. Verify the CA fingerprint with the administrator. Trust that CA in your client and use the matching address. Keep TLS verification enabled.")}</p>
        <div className="min-w-0 rounded-lg border bg-muted/40">
          <div className="flex flex-wrap items-center justify-between gap-2 border-b px-3 py-2">
            <span className="text-xs font-medium">Streamable HTTP · JSON</span>
            <Button variant="outline" size="sm" onClick={copy}><Copy />{t("复制 JSON 模板", "Copy JSON template")}</Button>
          </div>
          <pre className="whitespace-pre-wrap break-all p-4 text-sm"><code>{sample}</code></pre>
        </div>
        <p className="text-sm">{t(
          "在客户端替换尖括号及其中的内容。Bearer 后保留一个空格。输入框中的圆点通常仅用于遮挡显示，请勿将圆点当成密钥。",
          "Replace the placeholder including brackets in your client. Keep one space after Bearer. Dots usually mask a key on screen and are not the key itself.")}</p>
        <p className="text-sm text-muted-foreground">{t(
          "请管理员通过「成员与角色 → 管理密钥」为你的账号签发密钥。勿提交含真实密钥的 JSON。浏览器登录态不能用于 MCP。",
          "Ask an administrator to issue a key for your account under Members and roles → Manage keys. Never commit JSON containing a real key. Browser sessions cannot authenticate MCP.")}</p>
      </div>
    </Section>
    <Section title={t("协议与其他入口", "Protocol and other transports")}>
      <Facts items={[
        [t("页面访问地址 + /mcp", "Page address + /mcp"), <code>{remote}</code>],
        [t("本机协议端口", "Local port"), <code>18898</code>],
        [t("本机回环 + /mcp", "Local loopback + /mcp"), <code>{loopback}</code>],
        ["Streamable HTTP", <code>/mcp</code>],
        ["stdio", <code>runisle mcp-stdio</code>],
      ]} />
      <DataState query={catalogue}>{value =>
        <Facts items={[[t("协议版本", "Protocol versions"), value.protocol_versions.join(" · ")]]} />
      }</DataState>
    </Section>
  </div>;
}
