import { useId, useState } from "react";
import { useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { Pencil, Plus, Trash2 } from "lucide-react";
import { ActionDialog } from "@/components/action-dialog";
import { Choice, ChoiceItem } from "@/components/choice";
import { DataState, ErrorPanel, Section } from "@/components/page";
import { Badge } from "@/components/ui/badge";
import { Label } from "@/components/ui/label";
import { Textarea } from "@/components/ui/textarea";
import { resource, type Actor } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { readPages } from "@/lib/environments";
import {
  defaultOutbound, disconnected, invalidNetwork, OUTBOUND_OFFLINE_ID, OUTBOUND_PUBLIC_ID, rules,
  type Outbound, type OutboundConfig,
} from "./model";
import { NetworkFields, PolicySummary, useOutboundModes } from "./outbound";

type Translate = (zh: string, en: string) => string;

export function useOutboundPolicies(enabled = true) {
  const { api, actor } = useApi();
  return useQuery({
    queryKey: ["outbound-policies", actor.tenant_id, actor.user_id],
    queryFn: ({ signal }) => readPages<OutboundConfig>(api, "/outbound-policies", {}, signal),
    enabled, gcTime: 0, retry: false, refetchInterval: 15_000,
  });
}

export function fallbackOutboundPolicies(): OutboundConfig[] {
  return [
    {
      outbound_policy_id: OUTBOUND_PUBLIC_ID, name: "Public outbound", description: "",
      outbound: { ...defaultOutbound, allow: [], deny: [] }, scope: "shared", built_in: true, version: 0,
    },
    {
      outbound_policy_id: OUTBOUND_OFFLINE_ID, name: "Offline", description: "",
      outbound: { ...disconnected, allow: [], deny: [] }, scope: "shared", built_in: true, version: 0,
    },
  ];
}

export function mergeOutboundPolicies(items?: readonly OutboundConfig[]): OutboundConfig[] {
  const byId = new Map<string, OutboundConfig>();
  for (const item of items ?? []) byId.set(item.outbound_policy_id, item);
  for (const fallback of fallbackOutboundPolicies()) {
    if (!byId.has(fallback.outbound_policy_id)) byId.set(fallback.outbound_policy_id, fallback);
  }
  const rank = (item: OutboundConfig) => item.outbound_policy_id === OUTBOUND_PUBLIC_ID ? 0
    : item.outbound_policy_id === OUTBOUND_OFFLINE_ID ? 1 : item.scope === "shared" ? 2 : 3;
  return [...byId.values()].sort((a, b) => rank(a) - rank(b));
}

export function selectableOutboundPolicies(policies: readonly OutboundConfig[], actor: Actor) {
  return policies.filter((item) => item.scope === "shared" || item.built_in ||
    (item.scope === "personal" && (!item.owner_id || item.owner_id === actor.user_id)));
}

export function canEditOutboundPolicy(item: OutboundConfig, actor: Actor) {
  if (actor.role === "viewer") return false;
  if (item.scope === "shared" || item.built_in) return actor.role === "admin";
  return item.scope === "personal" && (!item.owner_id || item.owner_id === actor.user_id);
}

export function canDeleteOutboundPolicy(item: OutboundConfig, actor: Actor) {
  return !item.built_in && canEditOutboundPolicy(item, actor);
}

export function outboundPolicyDisplayName(item: Pick<OutboundConfig, "outbound_policy_id" | "name">, t: Translate) {
  if (item.outbound_policy_id === OUTBOUND_PUBLIC_ID) return t("公网全放行", "Public outbound");
  if (item.outbound_policy_id === OUTBOUND_OFFLINE_ID) return t("断网", "Offline");
  return item.name?.trim() || item.outbound_policy_id;
}

export function outboundPolicyScopeLabel(item: Pick<OutboundConfig, "built_in" | "scope">, t: Translate) {
  if (item.built_in) return t("内置", "Built-in");
  return item.scope === "shared" ? t("共享", "Shared") : t("个人", "Personal");
}

export function outboundPolicyOptionLabel(item: OutboundConfig, t: Translate, modes: Record<string, string>) {
  const name = outboundPolicyDisplayName(item, t);
  const mode = modes[item.outbound.mode] ?? item.outbound.mode;
  return name === mode ? name : `${name} · ${mode}`;
}

export function invalidateOutboundPolicyCaches(cache: QueryClient) {
  return Promise.all([
    "outbound-policies", "project-outbound", "sandbox-settings", "network-profile", "sandbox", "network-sandboxes", "audit",
  ].map((name) => cache.invalidateQueries({ queryKey: [name] })));
}

export function OutboundPolicySelect({ id, label, policies, value, onChange, disabled }: {
  id?: string; label?: string; policies: OutboundConfig[]; value: string;
  onChange: (id: string) => void; disabled?: boolean;
}) {
  const { t } = usePreferences();
  const modes = useOutboundModes();
  const generated = useId();
  const fieldId = id ?? generated;
  const title = label ?? t("出站配置", "Outbound profile");
  const selected = policies.find((item) => item.outbound_policy_id === value);
  return <div className="grid min-w-0 gap-2">
    <Label htmlFor={fieldId}>{title}</Label>
    <Choice id={fieldId} aria-label={title} value={value} onValueChange={onChange} disabled={disabled}>
      {policies.map((item) => <ChoiceItem key={item.outbound_policy_id} value={item.outbound_policy_id}>
        {outboundPolicyOptionLabel(item, t, modes)}
      </ChoiceItem>)}
    </Choice>
    {selected && <div className="grid min-w-0 gap-2 rounded-md border bg-muted/30 p-3 text-sm">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <span className="font-medium wrap-anywhere">{outboundPolicyDisplayName(selected, t)}</span>
        <Badge variant="outline">{outboundPolicyScopeLabel(selected, t)}</Badge>
      </div>
      {selected.description && <p className="text-xs text-muted-foreground wrap-anywhere">{selected.description}</p>}
      <PolicySummary value={selected.outbound} />
    </div>}
  </div>;
}

export function OutboundPolicies() {
  const { t } = usePreferences();
  const { actor } = useApi();
  const query = useOutboundPolicies();
  const canCreate = actor.role !== "viewer";
  return <Section title={t("出站配置", "Outbound profiles")}
    description={t("可复用的出站策略。共享配置由管理员维护，成员可维护自己的个人配置。",
      "Reusable outbound policies. Administrators maintain shared profiles; members can maintain their own personal profiles.")}
    action={canCreate ? <OutboundPolicyEditor /> : undefined}>
    {query.isError ? <ErrorPanel error={query.error} retry={() => void query.refetch()} /> :
      <DataState query={query}>{items => <ul className="grid min-w-0 grid-cols-1 gap-3 md:grid-cols-2 2xl:grid-cols-3">
        {mergeOutboundPolicies(items).map((item) => <OutboundPolicyCard key={item.outbound_policy_id} item={item} />)}
      </ul>}</DataState>}
  </Section>;
}

function OutboundPolicyCard({ item }: { item: OutboundConfig }) {
  const { t } = usePreferences();
  const { actor } = useApi();
  const editable = canEditOutboundPolicy(item, actor);
  const deletable = canDeleteOutboundPolicy(item, actor);
  return <li className="flex min-w-0 flex-col gap-2 rounded-md border bg-card p-3">
    <div className="flex min-w-0 flex-wrap items-start justify-between gap-2">
      <div className="flex min-w-0 flex-wrap items-center gap-2">
        <span className="font-medium wrap-anywhere">{outboundPolicyDisplayName(item, t)}</span>
        <Badge variant="outline">{outboundPolicyScopeLabel(item, t)}</Badge>
      </div>
      <span className="text-xs text-muted-foreground tabular-nums">v{item.version}</span>
    </div>
    {item.description && <p className="text-xs text-muted-foreground wrap-anywhere">{item.description}</p>}
    <PolicySummary value={item.outbound} />
    <div className="flex min-w-0 flex-wrap items-center justify-between gap-2 text-xs text-muted-foreground">
      <span className="min-w-0 break-all font-mono text-[11px]">
        {item.outbound_policy_id}{item.reference_count !== undefined ? ` · ${t("引用", "References")} ${item.reference_count}` : ""}
      </span>
      {(editable || deletable) && <div className="flex flex-wrap gap-2">
        {editable && <OutboundPolicyEditor item={item} />}
        {deletable && <DeleteOutboundPolicy item={item} />}
      </div>}
    </div>
  </li>;
}

function OutboundPolicyEditor({ item }: { item?: OutboundConfig }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const descriptionId = useId();
  const [description, setDescription] = useState(item?.description ?? "");
  const [outbound, setOutbound] = useState<Outbound>(() => rules(item?.outbound ?? defaultOutbound));
  const editing = Boolean(item);
  const title = editing ? t("保存出站配置", "Save outbound profile") : t("新增出站配置", "Add outbound profile");
  const name = item ? outboundPolicyDisplayName(item, t) : "";
  return <ActionDialog
    trigger={editing
      ? <><Pencil aria-hidden="true" className="size-4" />{t("编辑", "Edit")}<span className="sr-only"> {name}</span></>
      : <><Plus aria-hidden="true" className="size-4" />{title}</>}
    title={title}
    description={editing
      ? t("修改出站配置。已引用此配置的项目和沙箱将在下次应用或启动时使用新规则。",
        "Update this outbound profile. Projects and sandboxes referencing it use the new rules at the next apply or start.")
      : t("创建可复用的出站配置。管理员创建共享配置，成员创建个人配置。",
        "Create a reusable outbound profile. Administrators create shared profiles; members create personal profiles.")}
    variant={editing ? "outline" : "default"}
    name={{ label: t("配置名称", "Profile name"), initial: item?.name ?? "" }}
    version={item?.version}
    refreshVersion={item ? async () => (await api.read<OutboundConfig>(resource("outbound-policies", item.outbound_policy_id))).version : undefined}
    onPrepare={() => {
      setDescription(item?.description ?? "");
      setOutbound(rules(item?.outbound ?? defaultOutbound));
    }}
    submitDisabled={invalidNetwork(outbound)}
    fields={<>
      <div className="grid min-w-0 gap-2">
        <Label htmlFor={descriptionId}>{t("说明（可选）", "Description (optional)")}</Label>
        <Textarea id={descriptionId} value={description} maxLength={512} onChange={event => setDescription(event.target.value)} />
      </div>
      <NetworkFields value={outbound} change={setOutbound} />
    </>}
    onSubmit={async (value, version) => {
      const body = { name: value, description: description.trim(), outbound: rules(outbound) };
      if (item) await api.write<OutboundConfig>("PUT", resource("outbound-policies", item.outbound_policy_id), body, version);
      else await api.write<OutboundConfig>("POST", "/outbound-policies", body);
      await invalidateOutboundPolicyCaches(cache);
    }} />;
}

function DeleteOutboundPolicy({ item }: { item: OutboundConfig }) {
  const { api } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const name = outboundPolicyDisplayName(item, t);
  return <ActionDialog
    trigger={<><Trash2 aria-hidden="true" className="size-4" />{t("删除", "Delete")}<span className="sr-only"> {name}</span></>}
    title={t("删除出站配置", "Delete outbound profile")}
    description={t(`删除「${name}」后无法恢复。仍被项目或沙箱引用的配置不能删除。`,
      `Deleting “${name}” cannot be undone. Profiles still referenced by projects or sandboxes cannot be deleted.`)}
    variant="destructive"
    version={item.version}
    refreshVersion={async () => (await api.read<OutboundConfig>(resource("outbound-policies", item.outbound_policy_id))).version}
    onSubmit={async (_, version) => {
      await api.write<unknown>("DELETE", resource("outbound-policies", item.outbound_policy_id), undefined, version);
      await invalidateOutboundPolicyCaches(cache);
    }} />;
}
