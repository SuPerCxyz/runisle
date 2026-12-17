import { displayVm, vmMetadata } from "@/lib/vm-selection";
import { DeleteRevision } from "./delete-revision";
import { formatSize } from "./disk";
import { toast } from "sonner";
import { KernelSource } from "./kernel";

import { useEffect, useState } from "react";
import { Link, useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { RefreshCw } from "lucide-react";
import { ApiError, queryPath, type Page } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { imageActive, imagePath, imageURL, kernelBytes, MiB, type VmImage } from "@/lib/vm-images";
import { correctDeclaredMetadata, matchDistribution, matchLanguage, type MatchResult } from "@/lib/vm-declarations";
import {
  browserDisplayName, browserShortName, desktopEnvironmentLabel, displayServerLabel,
  groupTools, isPlaywrightWebKit, type ToolCategory,
} from "@/lib/vm-observations";
import { ActionDialog } from "@/components/action-dialog";
import { Pager } from "@/components/data-table";
import { DataState, ErrorPanel, Facts, PageHeading, Section, State, type FactItem } from "@/components/page";
import { Badge } from "@/components/ui/badge";
import { Button } from "@/components/ui/button";
import { ImageProblem, useMetadata } from "./fields";
import { AutoCleanupList, ImageTransfer, TransferProgress } from "./transfer";

type VmPage = Page<VmImage> & { available: boolean };
const displayPage = (page: VmPage) => ({ ...page, items: page.items.map(displayVm) });

export function searchText(image: VmImage) {
  const versions = (items?: { name: string; version: string }[]) => items?.map((v) => v.name + " " + v.version).join(" ");
  const desktop = image.desktop;
  const desktopText = desktop ? [
    desktop.available ? "desktop 桌面 available 有桌面" : "desktop unavailable 无桌面",
    ...(desktop.environments ?? []), ...(desktop.display_servers ?? []),
  ] : ["desktop 未检测 unobserved"];
  const browsers = image.browsers;
  const browserText = [
    "browser 浏览器",
    browsers ? (browsers.supported ? "supported 支持" : "unsupported 不支持") : "未检测 unobserved",
    ...(browsers?.items ?? []).flatMap((item) => [
      item.name, item.source, item.version ?? "", item.bundle_revision ?? "", item.executable_path ?? "",
      browserDisplayName(item), browserShortName(item),
    ]),
  ];
  const tools = image.measured_tools?.flatMap((tool) =>
    [tool.name, tool.version, tool.executable_path, tool.default_active ? "default 默认" : ""]) ?? [];
  return [image.name, image.template_revision_id, image.purpose, image.description, image.release_notes,
    image.tags?.join(" "), image.preferences?.join(" "), image.declared_distribution, image.declared_distribution_version,
    versions(image.declared_languages), image.platform?.distribution, image.platform?.distribution_version,
    versions(image.measured_tools), image.guest_kernel, image.size_bytes && formatSize(image.size_bytes),
    desktopText.join(" "), browserText.join(" "), tools.join(" ")].join(" ").toLowerCase();
}

export function VmImageDetail({ id }: { id: string }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const query = useQuery({
    queryKey: ["vm-images", actor.tenant_id, actor.user_id, "revision", id], gcTime: 0, retry: false,
    select: displayVm,
    queryFn: ({ signal }) => api.read<VmImage>(imagePath(id), signal),
    refetchInterval: (q) => {
      const image = q.state.data;
      return image?.state === "deleting" ? 1500 : image && (imageActive(image) || (["verified", "failed"].includes(image.state) && !image.actions.length)) ? 2000 : 15000;
    },
  });
  const navigate = useNavigate();
  const cache = useQueryClient();
  const missing = query.error instanceof ApiError && query.error.status === 404;
  const removed = missing && query.data?.state === "deleting";
  useEffect(() => {
    if (!removed) return;
    for (const key of ["vm-images", "image-catalog", "catalog-image", "runtime-providers"]) {
      void cache.invalidateQueries({ queryKey: [key, actor.tenant_id], refetchType: "none" });
    }
    toast.success(t("镜像修订已删除", "Image revision deleted"));
    navigate("/image-catalog", { replace: true });
  }, [removed, navigate, cache, actor.tenant_id, t]);
  const origin = query.data && (vmMetadata(query.data) ?? query.data);
  return <div className="page">
    <Link to={imageURL()} className="console-link w-fit">{t("镜像目录", "Image catalog")}</Link>
    {missing ? <p role="status">{t("修订已删除或不可见。", "This revision has been deleted or is no longer visible.")}</p> :
      query.isError ? <ErrorPanel error={query.error} retry={() => void query.refetch()} /> : <DataState query={query}>{(image) => <>
      <PageHeading title={image.name} description={image.description} refresh={false} action={<>
        <Button variant="outline" onClick={() => void query.refetch()}><RefreshCw />{t("刷新", "Refresh")}</Button>
        <DeleteRevision image={image} />
        {image.kind === "base" && actor.role === "admin" && image.actions.includes("edit") && image.state === "published" && <ImageTransfer revision={image} />}
        <RevisionActions image={image} />
      </>} />
      <Section title={t("版本与来源", "Version and origin")} action={<div role="status" className="flex flex-wrap items-center gap-2">
        {image.is_current && <Badge variant="outline">{t("当前版本", "Current")}</Badge>}
        {image.auto_cleanup && <Badge variant="outline">{t("已启用自动清理", "Auto-cleanup enabled")}</Badge>}
        <State value={image.state} />
      </div>}>
        <Facts className="lg:grid-cols-4" items={[
          [t("版本", "Version"), "v" + image.revision_number],
          [t("类型", "Kind"), image.kind === "base" ? t("基础镜像", "Base image") : t("自定义镜像", "Custom image")],
          [t("自动清理", "Auto-cleanup"), image.auto_cleanup ? t("已启用", "Enabled") : t("未启用（严格校验）", "Disabled (strict checks)")],
          [t("基础修订", "Base revision"), origin?.parent_revision_id ? <Link className="console-link break-all font-mono text-xs" to={imageURL(origin.parent_revision_id)}>{origin.parent_revision_id}</Link> : "—"],
          [t("镜像 ID", "Image ID"), <code className="break-all font-mono text-xs font-normal">{image.image_id}</code>],
          [t("修订 ID", "Revision ID"), <code className="break-all font-mono text-xs font-normal">{id}</code>],
          [t("内核来源", "Kernel source"), <KernelSource image={image} />],
          ...(kernelBytes(image) ? [[t("内核大小", "Kernel size"), (kernelBytes(image) / MiB).toFixed(2) + " MiB"] as FactItem] : []),
          ...(origin?.kernel_revision_id ? [[t("内核来源修订", "Kernel source revision"), <code key="kernel-source-revision" className="break-all font-mono text-xs font-normal">{origin.kernel_revision_id}</code>] as FactItem] : []),
          [t("实测内核版本", "Observed kernel release"), image.guest_kernel || "—"],
          [t("绑定内核 SHA-256", "Bound kernel SHA-256"), image.kernel_sha256 ? <code className="break-all font-mono text-xs font-normal">{image.kernel_sha256}</code> : "—"],
          [t("运行时", "Runtime engine"), "Firecracker"],
          [t("运行实例", "Runtime"), image.runtime_instance_id],
          [t("创建时间", "Created"), date(image.created_at)], [t("更新时间", "Updated"), date(image.updated_at)],
          [t("输入保留至", "Inputs retained until"), image.expires_at ? date(image.expires_at) : "—"],
        ]} />
        {image.state === "uploading" && <div className="mt-4 grid min-w-0 gap-2">
          <TransferProgress image={image} />
        </div>}
        {image.state === "deleting" ? <p role="status" className="mt-3 text-muted-foreground">
          {t("正在删除此修订，回收完成后才释放额度。", "Deleting this revision. Quota will be released after cleanup.")}</p> :
          imageActive(image) && <p role="status" className="mt-3 text-muted-foreground">{t("后台处理中，离开页面不会取消任务。", "Processing in the background. Leaving this page does not cancel the job.")}</p>}
        {image.state === "verified" && !image.actions.length && actor.role !== "viewer" && <p role="status" className="mt-3 text-muted-foreground">
          {t("等待制镜资源回收确认后开放发布。", "Publishing becomes available after builder cleanup is confirmed.")}</p>}
        {image.state === "failed" ? <FailedRevision image={image} /> :
          image.error_code && <div className="mt-3"><ImageProblem error={image.error_code} /></div>}
      </Section>
      <Section title={t("匹配属性", "Matching attributes")} action={image.actions.includes("edit") && <>
        <EditMetadata image={image} />
        <AutoCorrectDeclared image={image} />
      </>}>
        <DeclaredAttributes image={image} />
        <Facts items={[[t("用途", "Purpose"), image.purpose || "—"], [t("标签", "Tags"), image.tags?.join(" · ") || "—"],
          [t("匹配偏好", "Match preferences"), image.preferences?.join(" · ") || "—"],
          [t("版本说明", "Release notes"), <span className="whitespace-pre-wrap">{image.release_notes || "—"}</span>],
          [t("最小系统盘（导入门槛）", "Minimum disk at import"), image.min_rootfs_bytes ? formatSize(image.min_rootfs_bytes) : "—"]]} />
      </Section>
      <Section title={t("冷启动与实测能力", "Cold boot and observations")}>
        <ObservedFacts image={image} />
        <ObservedBrowsers browsers={image.browsers} />
        <h3 className="mt-4 font-medium">{t("实测已安装工具", "Observed installed tools")}</h3>
        <ObservedTools tools={image.measured_tools} />
      </Section>
      <Versions image={image} />
    </>}</DataState>}
  </div>;
}

function FailedRevision({ image }: { image: VmImage }) {
  const { t } = usePreferences();
  const paired = image.kind === "base" && !!image.source && !!image.kernel &&
    !image.source.missing_chunks?.length && !image.kernel.missing_chunks?.length;
  const rootDigest = image.source?.sha256;
  const kernelDigest = image.kernel?.sha256;
  return <div className="mt-4 grid min-w-0 gap-3 text-sm">
    {paired && <p role="status" className="font-medium">
      {t("内核和根盘均已收齐。此修订尚未通过验证，不能发布或使用。", "Kernel and root disk received. This revision has not passed verification and cannot be published or used.")}
    </p>}
    {paired && rootDigest && kernelDigest && <Facts items={[
      [t("输入内核 SHA-256", "Input kernel SHA-256"), kernelDigest],
      [t("输入根盘 SHA-256", "Input disk SHA-256"), rootDigest],
    ]} />}
    {image.error_code && <ImageProblem error={image.error_code} />}
    {image.kind === "base" && <p className="text-muted-foreground">
      {image.actions.includes("retry")
        ? image.auto_cleanup
          ? t("“重试任务”会复用已上传的输入，并沿用此修订已启用的自动清理。", "Retry reuses the uploaded inputs and keeps this revision’s auto-cleanup enabled.")
          : t("“重试任务”会复用已上传的输入，不执行自动清理；如为残留或身份文件问题，可确认“自动清理并重试”。", "Retry reuses the uploaded inputs without auto-cleanup. For runtime residue or identity files, confirm Auto-clean and retry.")
        : t("仅在输入保留期内且清理完成后可重试。", "Retry is available only after cleanup and while the inputs are retained.")}
      {" "}{t("如需换盘或换核，请返回镜像目录重新导入。", "To replace the disk or kernel, return to the catalog and import again.")}
    </p>}
  </div>;
}

function MatchBadge({ result }: { result: MatchResult }) {
  const { t } = usePreferences();
  const label = result.status === "confirmed" ? t("与实测一致", "Confirmed")
    : result.status === "partial" ? t("与实测部分一致", "Partially confirmed")
    : result.status === "conflict" ? t("与实测冲突", "Conflict")
    : t("未实测", "Unobserved");
  const variant = result.status === "confirmed" ? "secondary" : result.status === "conflict" ? "destructive" : "outline";
  return <Badge variant={variant}>{label}</Badge>;
}

function ObservedHint({ result }: { result: MatchResult }) {
  const { t } = usePreferences();
  if (!result.observed || !["partial", "conflict"].includes(result.status)) return null;
  return <span className="break-words text-xs text-muted-foreground">{t("实测", "Observed")} {result.observed}</span>;
}

function DeclaredAttributes({ image }: { image: VmImage }) {
  const { t } = usePreferences();
  const distro = image.declared_distribution;
  const version = image.declared_distribution_version;
  const languages = image.declared_languages ?? [];
  const distribution = matchDistribution(distro, version, image.platform);
  return <div className="mb-4 grid min-w-0 gap-3 border-b pb-4 text-sm">
    <h3 className="font-medium">{t("声明信息", "Declared attributes")}</h3>
    {distro || languages.length > 0 ? <ul className="grid min-w-0 grid-cols-1 gap-2 sm:grid-cols-2 lg:grid-cols-3">
      {distro && <li className="flex min-w-0 flex-col gap-1.5 rounded-md border bg-muted/30 p-3">
        <span className="text-xs text-muted-foreground">{t("发行版", "Distribution")}</span>
        <span className="font-medium wrap-anywhere">{distro} {version}</span>
        <span className="flex flex-wrap items-center gap-1.5">
          <MatchBadge result={distribution} />
          <ObservedHint result={distribution} />
        </span>
      </li>}
      {languages.map(({ name, version: languageVersion }) => {
        const result = matchLanguage({ name, version: languageVersion }, image.measured_tools);
        return <li key={name + ":" + languageVersion} className="flex min-w-0 flex-col gap-1.5 rounded-md border bg-muted/30 p-3">
          <span className="text-xs text-muted-foreground">{t("开发语言", "Language")}</span>
          <span className="font-medium wrap-anywhere">{name} {languageVersion}</span>
          <span className="flex flex-wrap items-center gap-1.5">
            <MatchBadge result={result} />
            <ObservedHint result={result} />
          </span>
        </li>;
      })}
    </ul> : null}
    <p className="text-xs text-muted-foreground">{t("声明仅供检索。任务硬性条件以冷启动实测为准。", "Declarations are searchable. Task requirements use cold boot observations.")}</p>
  </div>;
}

function AutoCorrectDeclared({ image }: { image: VmImage }) {
  const { t } = usePreferences();
  const { refreshVersion, update } = useImageUpdates(image);
  const correction = correctDeclaredMetadata(image);
  if (!correction.changed) return null;
  const label = (item: { name: string; version: string }) => item.name + " " + item.version;
  const fields = <div className="grid min-w-0 gap-3 border-t pt-4 text-sm">
    <h3 className="font-medium">{t("声明变更预览", "Declaration changes")}</h3>
    <dl className="grid min-w-0 gap-2">
      <div className="grid min-w-0 gap-1 sm:grid-cols-[6rem_minmax(0,1fr)]">
        <dt className="text-muted-foreground">{t("发行版", "Distribution")}</dt>
        <dd className="wrap-anywhere">{correction.distribution.before || "—"} → {correction.distribution.after || "—"}</dd>
      </div>
      <div className="grid min-w-0 gap-1 sm:grid-cols-[6rem_minmax(0,1fr)]">
        <dt className="text-muted-foreground">{t("发行版本", "Distribution version")}</dt>
        <dd className="wrap-anywhere">{correction.distributionVersion.before || "—"} → {correction.distributionVersion.after || "—"}</dd>
      </div>
      <div className="grid min-w-0 gap-1 sm:grid-cols-[6rem_minmax(0,1fr)]">
        <dt className="text-muted-foreground">{t("开发语言", "Languages")}</dt>
        <dd className="wrap-anywhere">
          {correction.languages.changed && correction.languages.changes.length ? <ul className="grid gap-1">
            {correction.languages.changes.map((change, index) => <li key={index}>
              {change.kind === "replace" && `${t("修正", "Replace")} · ${label(change.before)} → ${label(change.after)}`}
              {change.kind === "add" && `${t("新增", "Add")} · ${label(change.after)}`}
              {change.kind === "remove" && `${t("移除", "Remove")} · ${label(change.before)}`}
            </li>)}
          </ul> : <span>{correction.languages.changed ? t("已更新", "Updated") : t("无变化", "Unchanged")}</span>}
        </dd>
      </div>
    </dl>
    <p className="text-xs text-muted-foreground">{t("仅更新声明信息，描述、用途、标签、匹配偏好和版本说明保持不变。",
      "Only declared attributes change. Description, purpose, tags, preferences and release notes stay unchanged.")}</p>
  </div>;
  return <ActionDialog trigger={t("按实测校正", "Correct from observations")}
    title={t("按实测校正并补充", "Apply observed corrections")}
    description={t("根据冷启动实测值校正发行版、发行版本和开发语言声明，确认后保存。",
      "Correct declared distribution, version and languages from cold boot observations. Review and save to apply.")}
    variant="outline" fields={fields} version={image.version} refreshVersion={refreshVersion}
    onSubmit={(_, version) => update("edit", version, correction.metadata)} />;
}

function DesktopFact({ desktop }: { desktop?: VmImage["desktop"] }) {
  const { t } = usePreferences();
  if (!desktop) return <>{t("未检测（需重新验证）", "Not detected (revalidate required)")}</>;
  if (!desktop.available) return <>{t("无桌面", "No desktop")}</>;
  const details = [
    ...(desktop.environments ?? []).map(desktopEnvironmentLabel),
    ...(desktop.display_servers ?? []).map(displayServerLabel),
  ].filter(Boolean);
  return <>{t("有桌面", "Desktop available")}{details.length ? " · " + details.join(" · ") : ""}</>;
}

function BrowserSupportFact({ browsers }: { browsers?: VmImage["browsers"] }) {
  const { t } = usePreferences();
  if (!browsers) return <>{t("未检测（需重新验证）", "Not detected (revalidate required)")}</>;
  if (!browsers.supported) return <>{t("不支持（未检测到浏览器）", "Unsupported (no browsers detected)")}</>;
  const labels = [...new Set((browsers.items ?? []).map(browserDisplayName))];
  return <>{t("已支持", "Supported")}{labels.length ? " · " + labels.join(", ") : ""}</>;
}

function Digest({ value }: { value?: string }) {
  return value ? <code className="break-all font-mono text-xs font-normal">{value}</code> : <>—</>;
}

function ObservedFacts({ image }: { image: VmImage }) {
  const { t, date } = usePreferences();
  const base: FactItem[] = [
    [t("平台", "Platform"), image.platform ? [image.platform.os, image.platform.architecture, image.platform.distribution, image.platform.distribution_version, image.platform.libc].filter(Boolean).join(" · ") : "—", "sm:col-span-2"],
    [t("桌面环境", "Desktop environment"), <DesktopFact desktop={image.desktop} />],
    [t("浏览器支持", "Browser support"), <BrowserSupportFact browsers={image.browsers} />],
    [t("根盘", "Root disk"), image.size_bytes ? (image.size_bytes / MiB).toFixed(1) + " MiB" : "—"],
    [t("冷启动次数", "Cold boots"), image.cold_boots ?? "—"],
    [t("验证时间", "Verified"), image.verified_at ? date(image.verified_at) : "—"],
    [t("验证到期", "Verification expires"), image.verification_expires_at ? date(image.verification_expires_at) : "—"],
  ];
  const digests: FactItem[] = [];
  if (image.state !== "failed" && image.source?.sha256) digests.push([t("原盘 SHA-256", "Source SHA-256"), <Digest value={image.source.sha256} />]);
  digests.push(["RootFS SHA-256", <Digest value={image.rootfs_sha256} />], ["Probe SHA-256", <Digest value={image.probe_sha256} />]);
  const digestItems: FactItem[] = digests.map(([label, value], index) => [
    label, value, digests.length === 3 && index === digests.length - 1 ? "sm:col-span-2 lg:col-span-4" : "sm:col-span-2",
  ]);
  return <Facts className="lg:grid-cols-4" items={[...base, ...digestItems]} />;
}

function ObservedBrowsers({ browsers }: { browsers?: VmImage["browsers"] }) {
  const { t } = usePreferences();
  const items = browsers?.items ?? [];
  return <>
    <h3 className="mt-4 font-medium">{t("实测浏览器", "Observed browsers")}</h3>
    {!browsers ? <p className="text-muted-foreground">{t("未检测（需重新验证）", "Not detected (revalidate required)")}</p>
      : !items.length ? <p className="text-muted-foreground">
        {browsers.supported ? t("暂未列出浏览器", "No browsers listed") : t("不支持（未检测到浏览器）", "Unsupported (no browsers detected)")}
      </p>
      : <ul className="mt-2 grid min-w-0 grid-cols-1 gap-3 sm:grid-cols-2 xl:grid-cols-3">{items.map((item, index) =>
        <li key={`${item.source}:${item.name}:${item.version ?? ""}:${item.bundle_revision ?? ""}:${index}`}
          className="flex min-w-0 flex-col gap-1.5 rounded-md border bg-muted/30 p-3 text-sm">
          <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-2 gap-y-1">
            <span className="font-medium wrap-anywhere">{browserDisplayName(item)}</span>
            <span className="text-xs text-muted-foreground">{item.source === "playwright" ? "Playwright" : t("系统浏览器", "System browser")}</span>
          </div>
          <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 text-xs">
            {item.version ? <span>{t("版本", "Version")} {item.version}</span>
              : <span className="text-muted-foreground">{t("版本未探测", "Version not probed")}</span>}
            {item.bundle_revision && <span>{t("构建号", "Build revision")} {item.bundle_revision}</span>}
          </div>
          {item.executable_path && <code className="block break-all rounded bg-muted/60 px-1.5 py-0.5 font-mono text-xs text-muted-foreground">{item.executable_path}</code>}
          {isPlaywrightWebKit(item) && <span className="text-xs text-muted-foreground">
            {t("Playwright WebKit 不等同于 Safari", "Playwright WebKit is not equivalent to Safari")}
          </span>}
        </li>)}</ul>}
  </>;
}

const toolCategoryLabels: Record<ToolCategory, [string, string]> = {
  runtime: ["语言运行时", "Language runtimes"],
  build: ["编译构建", "Build and debug"],
  system: ["系统工具", "System tools"],
  other: ["其他", "Other"],
};

function ObservedTools({ tools }: { tools: VmImage["measured_tools"] }) {
  const { t } = usePreferences();
  const groups = groupTools(tools ?? []);
  if (!groups.length) return <p className="text-muted-foreground">{t("暂无工具观测", "No tool observations")}</p>;
  return <div className="grid min-w-0 grid-cols-1 gap-4 md:grid-cols-2 lg:grid-cols-3">
    {groups.map(({ category, tools: items }) => <div key={category} className="min-w-0">
      <h4 className="text-xs font-medium text-muted-foreground">{t(...toolCategoryLabels[category])}</h4>
      <ul className="mt-2 grid min-w-0 gap-1.5">{items.map((tool, index) => <li key={`${tool.name}:${tool.version}:${tool.executable_path}:${index}`}
        className="min-w-0 rounded-md border bg-muted/30 px-2.5 py-2">
        <div className="flex min-w-0 flex-wrap items-center justify-between gap-x-2 gap-y-1">
          <span className="min-w-0 wrap-anywhere">{tool.name} {tool.version}</span>
          {tool.default_active && <Badge variant="outline" className="label-chip">{t("默认", "Default")}</Badge>}
        </div>
        {tool.executable_path && <code className="mt-1 block break-all font-mono text-xs text-muted-foreground">{tool.executable_path}</code>}
      </li>)}</ul>
    </div>)}
  </div>;
}

function useImageUpdates(image: VmImage) {
  const { api, actor } = useApi();
  const cache = useQueryClient();
  const path = imagePath(image.template_revision_id);
  return {
    refreshVersion: async () => (await api.read<VmImage>(path)).version,
    update: async (action: string, version?: number, data = {}) => {
      const saved = await api.write<VmImage>(action === "edit" ? "PATCH" : "POST", path + (action === "edit" ? "" : "/" + action), data, version);
      cache.setQueryData(["vm-images", actor.tenant_id, actor.user_id, "revision", image.template_revision_id], saved);
      for (const key of ["vm-images", "image-catalog", "catalog-image", "runtime-providers"]) {
        void cache.invalidateQueries({ queryKey: [key, actor.tenant_id] });
      }
    },
  };
}

function EditMetadata({ image }: { image: VmImage }) {
  const { t } = usePreferences();
  const { refreshVersion, update } = useImageUpdates(image);
  const { valid, fields, metadata, reset } = useMetadata(image);
  return <ActionDialog trigger={t("编辑属性", "Edit attributes")} title={t("保存属性", "Save attributes")}
    variant="outline" version={image.version} refreshVersion={refreshVersion}
    description={t("仅修改当前修订的人工属性，不改变制品和验证结果。", "Only edit these revision attributes. The disk and observations are unchanged.")}
    fields={fields} onPrepare={reset} submitDisabled={!valid} onSubmit={(_, version) => update("edit", version, metadata)} />;
}

function RevisionActions({ image }: { image: VmImage }) {
  const { t } = usePreferences();
  const { refreshVersion, update } = useImageUpdates(image);
  const actions: [string, string, string, boolean?][] = [
    ["complete", t("提交验证", "Submit for verification"), t("校验输入并执行冷启动验证。", "Check the inputs and verify cold boot.")],
    ["publish", t("发布镜像", "Publish image"), t("将此修订设为当前版本，供获授权的新环境选择。", "Make this revision current for new authorized environments.")],
    ["rollback", t("回退至此版本", "Roll back to this version"), t("将此已发布修订恢复为当前版本，不覆盖其他版本的磁盘。", "Restore this published revision as current without overwriting other disks.")],
    ["revalidate", t("重新验证", "Revalidate"), t("重新启动验证，成功后需再次发布。", "Repeat boot verification. Publish again after it succeeds.")],
    ["retry", t("重试任务", "Retry job"), image.auto_cleanup
      ? t("使用已保留的输入再次处理；此修订已启用自动清理。", "Process the retained inputs again; auto-cleanup is enabled for this revision.")
      : t("使用已保留的输入再次处理，不执行自动清理。", "Process the retained inputs again without auto-cleanup.")],
    ["disable", t("禁用镜像", "Disable image"), t("新环境将无法再选择此修订。", "This revision will no longer be available for new environments."), true],
    ["cancel", t("取消任务", "Cancel job"), t("停止处理并清理暂存输入，取消后无法继续上传。", "Stop processing and clean up staged inputs. Cancelled uploads cannot resume."), true],
    ["revoke", t("撤销镜像", "Revoke image"), t("永久撤销此修订，仍保留文件并占用额度。暂时停用请改用禁用镜像。", "Permanently revoke this revision. Files and quota are retained. Disable it for temporary removal."), true],
  ];
  const autoCleanupRetry = image.kind === "base" && image.state === "failed" && image.actions.includes("retry") &&
    ["IMAGE_RUNTIME_DIR_NOT_EMPTY", "IMAGE_IDENTITY_REJECTED", "IMAGE_CLEANUP_FAILED"].includes(image.error_code ?? "");
  return <div className="contents">
    {image.kind === "base" && image.state === "uploading" && image.actions.includes("cancel") && !image.actions.includes("complete") && <ImageTransfer resume={image} />}
    {autoCleanupRetry && <ActionDialog trigger={t("自动清理并重试", "Auto-clean and retry")}
      title={t("自动清理并重试", "Auto-clean and retry")}
      description={t("复用已保留的输入，先在平台副本中按固定白名单清理，再重新排队处理；不会修改本机原文件。",
        "Reuse the retained inputs, clean the platform copy with the fixed allowlist, and queue the job again. Local original files are untouched.")}
      variant="outline" fields={<AutoCleanupList />} version={image.version} refreshVersion={refreshVersion}
      onSubmit={(_, version) => update("retry", version, { auto_cleanup: true })} />}
    {actions.map(([action, title, description, destructive]) => image.actions.includes(action) &&
      (image.kind === "base" || (action !== "complete" && action !== "retry")) &&
      <ActionDialog key={action} trigger={title} title={title} description={description}
        variant={destructive ? "destructive" : ["complete", "publish"].includes(action) ? "default" : "outline"}
        version={image.version} refreshVersion={refreshVersion} onSubmit={(_, version) => update(action, version)} />)}
  </div>;
}

function Versions({ image }: { image: VmImage }) {
  const { api, actor } = useApi();
  const { t, date } = usePreferences();
  const [cursors, setCursors] = useState<string[]>([]);
  const cursor = cursors.at(-1);
  const versions = useQuery({
    queryKey: ["vm-images", actor.tenant_id, actor.user_id, "versions", image.image_id, cursor], retry: false, gcTime: 0,
    select: displayPage,
    queryFn: ({ signal }) => api.read<VmPage>(queryPath("/vm-images", { limit: 50, cursor, image_id: image.image_id }), signal),
    refetchInterval: 15000,
  });
  return <Section title={t("版本历史", "Version history")}>
    <DataState query={versions}>{(page) => <>
      <ul className="record-list divide-y" tabIndex={0}>{page.items.map((item) => <li key={item.template_revision_id} className="justify-start">
        <Link to={imageURL(item.template_revision_id)} className="console-link wrap-anywhere"
          aria-current={image.template_revision_id === item.template_revision_id ? "page" : undefined}>{item.name} · v{item.revision_number}</Link>
        <State value={item.state} />
        {item.is_current && <Badge variant="outline">{t("当前版本", "Current")}</Badge>}
        <span className="text-xs text-muted-foreground">{date(item.created_at)}</span>
      </li>)}</ul>
      <Pager page={cursors.length + 1} next={page.next_cursor} onBack={() => setCursors(cursors.slice(0, -1))} onNext={(next) => setCursors([...cursors, next])} />
    </>}</DataState>
  </Section>;
}
