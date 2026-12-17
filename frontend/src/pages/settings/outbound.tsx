import { Plus, Trash2 } from "lucide-react";
import { usePreferences } from "@/lib/context";
import { Choice, ChoiceItem } from "@/components/choice";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { invalidNetwork, rules, type NetworkMode, type Outbound, type Rule } from "./model";

export function useOutboundModes() {
  const { t } = usePreferences();
  return {
    disabled: t("断网", "Offline"), allowlist: t("仅白名单", "Allowlist only"),
    business: t("允许公网出站（排除黑名单）", "Public outbound with denylist"),
  };
}

export function PolicySummary({ value, enabled = true }: { value: Outbound; enabled?: boolean }) {
  const { t } = usePreferences();
  const labels = useOutboundModes();
  return <div className="record-list gap-1 text-sm" tabIndex={0}>
    <span className="font-medium">{!enabled && value.mode !== "disabled" && t("已停用 · ", "Paused · ")}{labels[value.mode]}</span>
    {(["allow", "deny"] as const).map(key => value[key]?.map((r, i) => <span key={key + i} className="break-all font-mono text-xs">
      {key === "allow" ? t("允许", "Allow") : t("拒绝", "Deny")} · {r.protocol.toUpperCase()} · {r.target}{r.port ? " · " + r.port : ""}
    </span>))}
  </div>;
}

function RuleList({ kind, list, change }: { kind: "allow" | "deny"; list: Rule[]; change: (v: Rule[]) => void }) {
  const { t } = usePreferences();
  const title = kind === "allow" ? t("白名单", "Allowlist") : t("黑名单", "Denylist");
  function edit(index: number, patch: Partial<Rule>) {
    change(list.map((r, i) => i === index ? { ...r, ...patch } : r));
  }
  return <div className="grid min-w-0 gap-2 border-t pt-3">
    <div className="flex flex-wrap items-center justify-between gap-1">
      <span className="text-sm font-medium">{title} · {list.length}/32</span>
      <Button type="button" size="sm" variant="outline" disabled={list.length >= 32} onClick={() => change([...list, { protocol: "tcp", target: "" }])}>
        <Plus />{t("添加", "Add ") + title}
      </Button>
    </div>
    {list.map((rule, index) => {
      const label = title + " " + (index + 1) + " ";
      return <div key={index} className="grid min-w-0 grid-cols-[6.5rem_minmax(0,1fr)_2.25rem] gap-2">
        <Input aria-label={label + t("目标", "Target")} className="col-span-3" placeholder={t("IPv4、CIDR（如 0.0.0.0/0）或 TCP 域名", "IPv4, CIDR (e.g. 0.0.0.0/0) or TCP domain")}
          autoComplete="off" value={rule.target} onChange={e => edit(index, { target: e.target.value.trim() })} />
        <Choice value={rule.protocol} aria-label={label + t("协议", "Protocol")} onValueChange={v => edit(index,
          { protocol: v as Rule["protocol"], port: v === "icmp" ? undefined : rule.port })}>
          {["tcp", "udp", "icmp"].map(p => <ChoiceItem key={p} value={p}>{p.toUpperCase()}</ChoiceItem>)}
        </Choice>
        {rule.protocol === "icmp" ? <span className="self-center text-xs text-muted-foreground">{t("无端口", "No port")}</span> :
          <Input aria-label={label + t("端口", "Port")} type="number" placeholder={t("端口", "Port")} inputMode="numeric" min={1} max={65535} step={1}
            value={rule.port ?? ""} onChange={e => edit(index, { port: e.target.value ? Number(e.target.value) : undefined })} />}
        <Button type="button" variant="ghost" size="icon" aria-label={t("移除", "Remove ") + label.trim()} onClick={() => change(list.filter((_, i) => i !== index))}><Trash2 /></Button>
      </div>;
    })}
  </div>;
}

export function NetworkFields({ value, change, project }: {
  value: Outbound; change: (v: Outbound) => void; project?: boolean;
}) {
  const { t } = usePreferences();
  const labels = useOutboundModes();
  return <fieldset className="grid min-w-0 gap-3 rounded-lg border p-3">
    <legend className="px-1 text-sm font-medium">{t("出站访问", "Outbound access")}</legend>
    <Choice value={value.mode} aria-label={t("出站模式", "Outbound mode")} onValueChange={v => change(rules({ ...value, mode: v as NetworkMode }))}>
      {(Object.keys(labels) as NetworkMode[]).filter(mode => !project || mode !== "disabled").map(mode => <ChoiceItem key={mode} value={mode}>{labels[mode]}</ChoiceItem>)}
    </Choice>
    <p className="text-xs text-muted-foreground">{project
      ? t("默认允许公网 IPv4 出站，可收紧为白名单或断网；管理网、宿主、元数据、保留地址及未获准私网继续隔离，IPv6 不支持。项目授权限定出站范围，拒绝优先，不开放入站。",
        "Public IPv4 outbound is allowed by default and can be narrowed to an allowlist or offline. Management, host, metadata, reserved addresses and unapproved private networks remain isolated. IPv6 is not supported. The project limits outbound access. Deny rules take precedence. No inbound access.")
      : t("默认允许公网 IPv4 出站，可收紧为白名单或断网；管理网、宿主、元数据、保留地址及未获准私网继续隔离，IPv6 不支持。只能缩小项目授权，白名单取交集，黑名单取并集，拒绝优先。仅允许出站。",
        "Public IPv4 outbound is allowed by default and can be narrowed to an allowlist or offline. Management, host, metadata, reserved addresses and unapproved private networks remain isolated. IPv6 is not supported. You can only narrow project access. All allowlists must match. Any deny rule takes precedence. Outbound only.")}</p>
    {value.mode !== "disabled" && <>
      {value.mode === "business" && <p className="rounded-md bg-muted p-3 text-sm">{t(
        "公网出站模式允许安全范围内的公网 IPv4 和站点批准的私网 CIDR。管理面、宿主、其他租户、元数据、保留地址与未获准私网始终隔离，IPv6 不支持。",
        "Public outbound permits eligible public IPv4 destinations and site-approved private CIDRs. Management, host, other tenants, metadata, reserved addresses and unapproved private networks remain isolated. IPv6 is not supported.")}</p>}
      {value.mode === "allowlist" && <RuleList kind="allow" list={value.allow ?? []} change={allow => change({ ...value, allow })} />}
      <RuleList kind="deny" list={value.deny ?? []} change={deny => change({ ...value, deny })} />
      {invalidNetwork(value) && <p role="alert" className="text-sm text-destructive">{t("请检查重复项、IPv4 网段（支持 0.0.0.0/0）或 TCP 精确域名，TCP/UDP 需填端口（1–65535）。白名单模式至少添加一条允许规则。",
        "Check duplicates, IPv4 networks (0.0.0.0/0 supported), exact TCP domains and TCP/UDP ports (1–65535). Allowlist mode requires an allowed target.")}</p>}
      <p className="text-xs text-muted-foreground">{t(
        "0.0.0.0/0 可匹配全部 IPv4 目标，仍按规则协议与端口生效；如需覆盖所有协议和端口，请选择公网出站模式。",
        "0.0.0.0/0 matches all IPv4 destinations and still applies per protocol and port. Use public outbound mode when all protocols and ports are needed.")}</p>
      <p className="text-xs text-muted-foreground">{t(
        "域名规则只匹配经 HTTP / CONNECT 显式代理的精确域名和 TCP 端口。IP 或 CIDR 直连独立判断。仅限指定域名时，请只将域名加入白名单。",
        "Exact domain and TCP port rules apply only via the explicit HTTP / CONNECT proxy. Direct IP and CIDR access is evaluated separately. For domain-only access, allowlist only domains.")} <code className="break-all">http://192.0.2.1:18081</code></p>
    </>}
  </fieldset>;
}
