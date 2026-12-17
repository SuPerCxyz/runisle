import { useState } from "react";
import { useQuery } from "@tanstack/react-query";
import { Link } from "react-router-dom";
import { HardDrive, Layers3, RefreshCw } from "lucide-react";
import { Choice, ChoiceItem } from "@/components/choice";
import { Pager } from "@/components/data-table";
import { Empty, ErrorPanel, Freshness, PageHeading, State } from "@/components/page";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { queryPath, resource, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { currentRevision, readPages, type CatalogImage, type Platform } from "@/lib/environments";
import { displayVm } from "@/lib/vm-selection";
import { imageActive, imageURL, type ImportOptions, type VmImage } from "@/lib/vm-images";
import {
  browserFilterNames, desktopState, type DesktopState,
} from "@/lib/vm-observations";
import { searchText } from "./catalog";
import { DeleteRevision } from "./delete-revision";
import { formatSize } from "./disk";
import { Facet } from "./facet";
import { RecommendImage } from "./recommend";
import { ImageTransfer } from "./transfer";

type Entry = {
  id: string; name: string; tags: string[]; state: string; catalogStatus?: string; verification?: string;
  tools: string[]; platform: string; text: string; vm?: VmImage; legacy?: CatalogImage;
  desktop: DesktopState; browsers: string[];
};

type CatalogMeta = {
  available: boolean; admin: boolean; remainingBytes?: number;
  updatedAt: number; stale: boolean; refreshing: boolean; refresh: () => void;
};

const pageSize = 25;
const unique = (values: string[]) => [...new Set(values.filter(Boolean))].sort();
const platformLabel = (p?: Platform) => p ? p.os + " / " + p.architecture : "";
const toolLabel = (tool: { name: string; version: string }) => tool.name + " " + tool.version;

function catalogEntries(images: VmImage[], catalog: CatalogImage[]) {
  const records = new Map(catalog.map((item) => [item.current_template_revision_id, item]));
  const rows: Entry[] = images.map((vm) => {
    const record = records.get(vm.template_revision_id);
    return {
      id: vm.template_revision_id, name: vm.name, tags: vm.tags ?? [], state: vm.state, vm,
      catalogStatus: record?.catalog_status, verification: record ? currentRevision(record)?.verification_state : undefined,
      tools: vm.measured_tools?.map(toolLabel) ?? [],
      platform: platformLabel(vm.platform), text: searchText(vm),
      desktop: desktopState(vm.desktop),
      browsers: [...new Set((vm.browsers?.items ?? []).map((item) => item.name))],
    };
  });
  // Management records include drafts and superseded revisions. Never fall back
  // to generic catalog actions for a published VM returned by both endpoints.
  for (const item of catalog) {
    const id = item.current_template_revision_id;
    if (id.startsWith("vmimg_")) continue;
    const revision = currentRevision(item);
    rows.push({
      id, name: item.name, tags: item.tags ?? [], state: item.catalog_status, catalogStatus: item.catalog_status,
      verification: revision?.verification_state, legacy: item,
      tools: revision?.measured_tools?.map(toolLabel) ?? [], platform: platformLabel(revision?.platform),
      text: [item.image_id, revision?.artifact.kind, revision?.platform.distribution, revision?.platform.distribution_version].join(" "),
      desktop: "unobserved", browsers: [],
    });
  }
  return rows;
}

export function ImageCatalog() {
  const { actor, api } = useApi();
  const { t } = usePreferences();
  const legacy = useQuery({
    queryKey: ["image-catalog", actor.tenant_id, "all", actor.user_id], gcTime: 0, retry: false,
    queryFn: ({ signal }) => readPages<CatalogImage>(api, "/image-catalog", {}, signal),
  });
  const revisions = useQuery({
    queryKey: ["vm-images", actor.tenant_id, actor.user_id, "list"], gcTime: 0, retry: false,
    queryFn: async ({ signal }) => {
      const items: VmImage[] = [];
      let available = false;
      let cursor: string | undefined;
      do {
        const page: Page<VmImage> & { available: boolean } = await api.read(queryPath("/vm-images", { limit: 100, cursor }), signal);
        items.push(...page.items.map(displayVm));
        available = page.available;
        cursor = page.next_cursor ?? undefined;
      } while (cursor);
      return { items, available };
    },
    refetchInterval: (q) => q.state.data?.items.some(imageActive) ? 3000 : 30000,
  });
  const available = revisions.isSuccess && revisions.data.available;
  const admin = actor.role === "admin";
  const capacity = useQuery({
    queryKey: ["vm-images", actor.tenant_id, actor.user_id, "import-options"], retry: false, gcTime: 0,
    enabled: admin && available, refetchInterval: revisions.data?.items.some(imageActive) ? 3000 : 30000,
    queryFn: ({ signal }) => api.read<ImportOptions>("/vm-images/import-options", signal),
  });
  const refresh = () => {
    void legacy.refetch();
    void revisions.refetch();
    if (admin && available) void capacity.refetch();
  };
  const loading = revisions.isPending || legacy.isPending;
  const meta: CatalogMeta = {
    available, admin,
    remainingBytes: capacity.isSuccess ? capacity.data.tenant_remaining_bytes : undefined,
    updatedAt: Math.min(revisions.dataUpdatedAt, legacy.dataUpdatedAt),
    stale: legacy.isError || revisions.isError,
    refreshing: revisions.isFetching || legacy.isFetching,
    refresh,
  };
  return <div className="page">
    <PageHeading title={t("镜像目录", "Image catalog")}
      description={t("管理镜像修订，按实测能力为项目选择运行环境。", "Manage revisions and match projects to verified runtime capabilities.")}
      refresh={false}
      action={available ? <>
        <RecommendImage />
        {admin && <ImageTransfer />}
      </> : undefined} />
    <section className="min-w-0" aria-label={t("可见镜像", "Visible images")}>
      {revisions.isSuccess && !available && <p role="status">{t("当前未配置虚拟机制镜服务。", "The VM image service is not configured.")}</p>}
      {revisions.isError && <ErrorPanel error={revisions.error} retry={refresh} />}
      {legacy.isError && <ErrorPanel error={legacy.error} retry={refresh} />}
      {loading ? <p role="status">{t("正在加载镜像…", "Loading images…")}</p> :
        !(revisions.isError && legacy.isError) && <ImageRows entries={catalogEntries(revisions.isSuccess ? revisions.data.items : [], legacy.isSuccess ? legacy.data : [])} meta={meta} />}
    </section>
  </div>;
}

function ImageRows({ entries, meta }: { entries: Entry[]; meta: CatalogMeta }) {
  const { t } = usePreferences();
  const [search, setSearch] = useState("");
  const [status, setStatus] = useState("");
  const [tags, setTags] = useState<string[]>([]);
  const [tools, setTools] = useState<string[]>([]);
  const [platforms, setPlatforms] = useState<string[]>([]);
  const [desktopStates, setDesktopStates] = useState<string[]>([]);
  const [browsers, setBrowsers] = useState<string[]>([]);
  const [index, setIndex] = useState(0);
  const words = search.trim().toLowerCase().split(/\s+/);
  const states = unique(["enabled", "disabled", "quarantined", "deprecated", ...entries.map((entry) => entry.state)]);
  const found = entries.filter((entry) => {
    if (status && entry.state !== status && entry.catalogStatus !== status) return false;
    if (platforms.length && !platforms.includes(entry.platform)) return false;
    if (!tags.every((v) => entry.tags.includes(v)) || !tools.every((v) => entry.tools.includes(v))) return false;
    if (desktopStates.length && !desktopStates.includes(entry.desktop)) return false;
    if (browsers.length && !browsers.every((v) => entry.browsers.includes(v))) return false;
    const text = [entry.text, entry.name, entry.id, entry.platform, ...entry.tags, ...entry.tools, ...entry.browsers].join(" ").toLowerCase();
    return words.every((word) => text.includes(word));
  });
  const page = Math.min(index, Math.max(0, Math.ceil(found.length / pageSize) - 1));
  const start = page * pageSize;
  return <>
    <div className="flex min-w-0 flex-wrap items-center gap-2">
      <Input type="search" className="max-w-sm" aria-label={t("搜索镜像", "Search images")}
        placeholder={t("搜索名称、发行版、语言版本、用途或标签", "Search names, distributions, languages or tags")}
        value={search} onChange={(e) => { setSearch(e.target.value); setIndex(0); }} />
      <Choice value={status} className="sm:w-44" aria-label={t("目录状态", "Catalog status")}
        onValueChange={(choice) => { setStatus(choice); setIndex(0); }}>
        <ChoiceItem value="">{t("全部目录状态", "All statuses")}</ChoiceItem>
        {states.map((value) => <ChoiceItem key={value} value={value}><State value={value} /></ChoiceItem>)}
      </Choice>
      <Facet title={t("标签", "Tags")} values={unique(entries.flatMap((e) => e.tags))} chosen={tags} change={(v) => { setTags(v); setIndex(0); }} />
      <Facet title={t("平台", "Platforms")} values={unique(entries.map((e) => e.platform))} chosen={platforms} change={(v) => { setPlatforms(v); setIndex(0); }} />
      <Facet title={t("桌面", "Desktop")} values={["available", "unavailable", "unobserved"]}
        labels={{ available: t("有桌面", "Desktop available"), unavailable: t("无桌面", "No desktop"), unobserved: t("未检测", "Unobserved") }}
        chosen={desktopStates} change={(v) => { setDesktopStates(v); setIndex(0); }} />
      <Facet title={t("浏览器", "Browsers")}
        values={[...new Set([...browserFilterNames, ...entries.flatMap((e) => e.browsers)])]}
        chosen={browsers} change={(v) => { setBrowsers(v); setIndex(0); }} />
      <Facet title={t("实测工具版本", "Observed tool versions")} values={unique(entries.flatMap((e) => e.tools))} chosen={tools} change={(v) => { setTools(v); setIndex(0); }} />
      {(search || status || tags.length + tools.length + platforms.length + desktopStates.length + browsers.length > 0) && <Button variant="outline" size="sm"
        onClick={() => { setSearch(""); setStatus(""); setTags([]); setPlatforms([]); setTools([]); setDesktopStates([]); setBrowsers([]); setIndex(0); }}>{t("清除筛选", "Clear filters")}</Button>}
    </div>
    {found.length ? <ul tabIndex={0} className="mt-3 grid min-w-0 grid-cols-1 divide-y rounded-md border">{found.slice(start, start + pageSize).map((item) =>
      <ImageRow key={item.id} item={item} />)}</ul> : <div className="mt-3"><Empty>{t("没有符合条件的镜像。", "No images match the filters.")}</Empty></div>}
    <Pager page={page + 1} next={start + pageSize < found.length ? String(page + 1) : null}
      onBack={() => setIndex(page - 1)} onNext={() => setIndex(page + 1)} />
    <div className="mt-3 flex min-w-0 flex-wrap items-center justify-end gap-x-3 gap-y-2 text-xs text-muted-foreground">
      {meta.available && <Badge variant="outline">Firecracker</Badge>}
      <span role="status">{t(found.length + " 个镜像", found.length + " images")}</span>
      {meta.available && meta.admin && <span role="status">
        {t("租户剩余额度", "Tenant quota remaining")} · {meta.remainingBytes !== undefined ? formatSize(meta.remainingBytes) : "—"}
      </span>}
      <Freshness at={meta.updatedAt} stale={meta.stale} />
      <Button size="icon" variant="ghost" aria-label={t("刷新镜像目录", "Refresh catalog")} title={t("刷新镜像目录", "Refresh catalog")} onClick={meta.refresh}>
        <RefreshCw aria-hidden className={meta.refreshing ? "motion-safe:animate-spin" : ""} />
      </Button>
    </div>
  </>;
}

function ImageRow({ item }: { item: Entry }) {
  const { t } = usePreferences();
  const { vm } = item;
  const Icon = vm ? HardDrive : Layers3;
  const kind = vm ? (vm.kind === "base" ? t("基础镜像", "Base image") : t("自定义镜像", "Custom image")) : t("预置或历史登记", "Built-in or registered");
  const distribution = vm?.platform
    ? [vm.platform.distribution, vm.platform.distribution_version].filter(Boolean).join(" ") || item.platform
    : item.platform;
  const summary = vm
    ? [kind, distribution].filter(Boolean).join(" · ")
    : [distribution, kind].filter(Boolean).join(" · ");
  const displayName = item.name + (vm ? " · v" + vm.revision_number : "");
  return <li className="flex min-w-0 flex-wrap items-center justify-between gap-3 px-3 py-2.5">
    <Link to={vm ? imageURL(item.id) : resource("image-catalog", item.id)} aria-label={displayName}
      className="flex min-w-0 flex-1 basis-64 items-center gap-3 rounded-md outline-none focus-visible:ring-2 focus-visible:ring-ring">
      <Icon aria-hidden className="hidden size-5 shrink-0 text-muted-foreground sm:block" />
      <span className="min-w-0 flex-1">
        <span className="console-link block w-fit max-w-full text-sm font-medium wrap-anywhere">{displayName}</span>
        <span className="mt-0.5 block truncate text-xs text-muted-foreground">{summary}</span>
      </span>
    </Link>
    <div className="flex min-w-0 max-w-full flex-wrap items-center justify-end gap-2">
      {vm?.is_current && <Badge variant="outline">{t("当前版本", "Current")}</Badge>}
      <State value={item.state} />
      {item.catalogStatus && item.catalogStatus !== item.state && <State value={item.catalogStatus} />}
      {item.verification && <State value={item.verification} />}
      {vm && <DeleteRevision image={vm} />}
    </div>
  </li>;
}
