import { useState, type ReactNode } from "react";
import { Plus, Trash2 } from "lucide-react";
import { Button } from "@/components/ui/button";
import { ApiError } from "@/lib/api";
import { usePreferences } from "@/lib/context";
import { terms, validTerms, type ImageMetadata, type Language, type VmImage } from "@/lib/vm-images";
import { Alert } from "@/components/ui/alert";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";

export function ImageField({ label, children }: { label: string; children: ReactNode }) {
  return <label className="grid min-w-0 gap-2 text-sm font-medium"><span>{label}</span>{children}</label>;
}

export const validIdentifier = (s: string) => /^[A-Za-z0-9][A-Za-z0-9._+-]{0,63}$/.test(s);
export function validDistribution(name: string, version: string) {
  return (!name && !version) || (validIdentifier(name) && (!version || validIdentifier(version)));
}

export function DistributionFields({ name, version, setName, setVersion }: {
  name: string; version: string; setName: (value: string) => void; setVersion: (value: string) => void;
}) {
  const { t } = usePreferences();
  return <>
    <div className="grid min-w-0 gap-3 sm:grid-cols-2">
      <ImageField label={t("发行版名称", "Distribution")}><Input maxLength={64} placeholder="rocky" value={name} onChange={(e) => setName(e.target.value)} /></ImageField>
      <ImageField label={t("发行版本", "Distribution version")}><Input maxLength={64} placeholder="9.5" value={version} onChange={(e) => setVersion(e.target.value)} /></ImageField>
    </div>
    {!validDistribution(name.trim(), version.trim()) && <p role="alert" className="text-sm text-destructive">
      {t("填写版本时需同时填写发行版。请以英文字母或数字开头，仅使用英文字母、数字及 . _ + -。", "A version requires a distribution. Start with a letter or digit and use ASCII letters, digits and . _ + - only.")}
    </p>}
  </>;
}

export function useMetadata(image?: VmImage) {
  const { t } = usePreferences();
  const [description, setDescription] = useState(image?.description ?? "");
  const [purpose, setPurpose] = useState(image?.purpose ?? "");
  const [tags, setTags] = useState(image?.tags?.join(", ") ?? "");
  const [preferences, setPreferences] = useState(image?.preferences?.join(", ") ?? "");
  const [distribution, setDistribution] = useState(image?.declared_distribution ?? "");
  const [release, setRelease] = useState(image?.declared_distribution_version ?? "");
  const [notes, setNotes] = useState(image?.release_notes ?? "");
  const [languages, setLanguages] = useState<Language[]>(image?.declared_languages ?? []);
  const declared = languages.map(({ name, version }) => ({ name: name.trim(), version: version.trim() }));
  const languagesOK = declared.every((item) => validIdentifier(item.name) && validIdentifier(item.version)) &&
    new Set(declared.map((item) => item.name.toLowerCase() + ":" + item.version)).size === declared.length;
  function updateLanguage(index: number, change: Partial<Language>) {
    setLanguages(languages.map((item, i) => i === index ? { ...item, ...change } : item));
  }
  const metadata: ImageMetadata = {
    declared_distribution: distribution.trim(), declared_distribution_version: release.trim(),
    declared_languages: declared, release_notes: notes.trim(),
    description: description.trim(), purpose: purpose.trim(), tags: terms(tags), preferences: terms(preferences),
  };
  const termsOK = validTerms(metadata.tags) && validTerms(metadata.preferences);
  const valid = termsOK && languagesOK && validDistribution(distribution.trim(), release.trim());
  const fields = <>
    <div className="grid min-w-0 gap-3 border-t pt-4">
      <h3 className="font-medium">{t("声明信息", "Declared attributes")}</h3>
      <DistributionFields name={distribution} version={release} setName={setDistribution} setVersion={setRelease} />
      {languages.map((item, index) => <div key={index} className="grid min-w-0 grid-cols-[minmax(0,1fr)_minmax(0,1fr)_auto] items-end gap-2">
        <ImageField label={t("开发语言", "Language")}><Input required maxLength={64} value={item.name} placeholder="python3"
          onChange={(e) => updateLanguage(index, { name: e.target.value })} /></ImageField>
        <ImageField label={t("语言版本", "Version")}><Input required maxLength={64} value={item.version} placeholder="3.12.0"
          onChange={(e) => updateLanguage(index, { version: e.target.value })} /></ImageField>
        <Button type="button" variant="ghost" size="icon" aria-label={t("移除语言", "Remove language") + " " + (index + 1)}
          onClick={() => setLanguages(languages.filter((_, i) => i !== index))}><Trash2 /></Button>
      </div>)}
      <Button type="button" className="w-fit" variant="outline" size="sm" disabled={languages.length >= 32}
        onClick={() => setLanguages([...languages, { name: "", version: "" }])}><Plus />{t("添加开发语言", "Add language")}</Button>
      <p className="text-xs text-muted-foreground">{t("可添加同一语言的多个版本，最多 32 行。请用 python3、go、node 等工具名称。", "Use tool names such as python3, go or node. Multiple versions per language are allowed, up to 32 rows.")}</p>
      {!languagesOK && <p role="alert" className="text-sm text-destructive">{t("请填写不重复的语言与版本组合，以英文字母或数字开头，仅使用英文字母、数字及 . _ + -。", "Enter unique language and version pairs. Start with a letter or digit and use ASCII letters, digits and . _ + - only.")}</p>}
    </div>
    <ImageField label={t("用途", "Purpose")}><Input value={purpose} maxLength={128} onChange={(e) => setPurpose(e.target.value)} /></ImageField>
    <ImageField label={t("描述", "Description")}><Textarea value={description} maxLength={1024} onChange={(e) => setDescription(e.target.value)} /></ImageField>
    <ImageField label={t("标签（逗号分隔）", "Tags (comma-separated)")}><Input value={tags} onChange={(e) => setTags(e.target.value)} /></ImageField>
    <ImageField label={t("匹配偏好（逗号分隔）", "Match preferences (comma-separated)")}><Input value={preferences} onChange={(e) => setPreferences(e.target.value)} /></ImageField>
    <p className="text-xs text-muted-foreground">{t("用途、标签和偏好用于匹配，不能代替启动验证或实测工具。", "Purpose, tags and preferences cannot replace startup verification or measured tools.")}</p>
    <ImageField label={t("版本说明", "Release notes")}><Textarea maxLength={1024} value={notes} onChange={(e) => setNotes(e.target.value)} /></ImageField>
    {!termsOK && <p role="alert" className="text-sm text-destructive">{t("标签和偏好各最多 16 项，每项最多 64 个字符。", "Use up to 16 tags and 16 preferences, each up to 64 characters.")}</p>}
  </>;
  function reset() {
    setDistribution(image?.declared_distribution ?? "");
    setRelease(image?.declared_distribution_version ?? "");
    setLanguages(image?.declared_languages ?? []);
    setNotes(image?.release_notes ?? "");
    setDescription(image?.description ?? "");
    setPurpose(image?.purpose ?? "");
    setTags(image?.tags?.join(", ") ?? "");
    setPreferences(image?.preferences?.join(", ") ?? "");
  }
  return { fields, metadata, valid, reset };
}

const issues: Record<string, [string, string]> = {
  IMAGE_DELETE_FAILED: ["回收未完成，额度仍保留。请检查节点状态后重试删除。", "Cleanup failed. Quota remains reserved. Check the host and retry deletion."],
  IMAGE_IN_USE: ["镜像仍被引用。请查看删除检查结果并先处理依赖。", "This revision is still referenced. Review dependencies before deleting."],
  DIGEST_MISMATCH: ["分块与原文件不符。请选择最初的文件，或取消后重新上传。", "Chunk mismatch. Reselect the original files or cancel and start over."],
  DIGEST_UNAVAILABLE: ["请使用 HTTPS 进行分块校验。", "Use HTTPS for chunk verification."],
  UPLOAD_EXPIRED: ["上传已过期，请重新创建修订。", "This upload expired. Create a new revision."],
  IMAGE_KERNEL_INVALID: ["内核不可用或不兼容。请重新选择可用内核，或上传 1–128 MiB 未压缩的 x86_64 ELF64 小端可执行文件 vmlinux。", "Unavailable or incompatible kernel. Select an available kernel or upload a 1–128 MiB uncompressed x86_64 little-endian ELF64 executable (vmlinux)."],
  IMAGE_RUNTIME_DIR_NOT_EMPTY: ["封装未通过。运行时挂载目录未清空或不符合要求；可在失败修订中确认“自动清理并重试”，或检查待导入根盘的挂载目录。", "Sealing failed. Runtime mount points are not empty or do not meet requirements. Confirm Auto-clean and retry on the failed revision, or check the mount points on the source disk."],
  IMAGE_IDENTITY_REJECTED: ["封装未通过。机器、SSH 或云实例身份清理检查未通过；可在失败修订中确认“自动清理并重试”，或核对根盘是否已清理。", "Sealing failed. The machine, SSH or cloud instance identity check failed. Confirm Auto-clean and retry on the failed revision, or verify that the source disk has been sanitized."],
  IMAGE_CLEANUP_FAILED: ["自动清理平台副本未完成，未继续封装。请核对修订状态后重试，或重新导入镜像。", "Automatic cleanup of the platform copy failed. Check the revision and retry or import again."],
  IMAGE_SEAL_FAILED: ["镜像封装未通过。请核对根盘格式、运行时挂载目录和身份清理要求。", "Sealing failed. Review the disk format, runtime mount points and identity cleanup requirements."],
  IMAGE_CAPACITY: ["制镜资源不足，请核对节点容量和可用磁盘空间。", "Insufficient builder resources. Check host capacity and free disk space."],
  IMAGE_INTEGRITY: ["镜像完整性校验失败，请核对原始文件和摘要。", "Integrity verification failed. Check the source files and their digests."],
  IMAGE_PLATFORM_MISMATCH: ["镜像平台不兼容，请使用 Linux x86_64 根盘。", "Incompatible platform. Use a Linux x86_64 root disk."],
  IMAGE_SMOKE_FAILED: ["冷启动验证未通过。请核对系统盘、shell 和 uname 是否可用。", "Cold boot verification failed. Check the system disk, shell and uname."],
  IMAGE_PROBE_CHANGED: ["探测结果已变化，请核对镜像及实测工具后重新验证。", "Probe results changed. Check the image and observed tools before revalidation."],
  IMAGE_FACTORY_UNAVAILABLE: ["制镜服务暂不可用，请核对节点状态后重试。", "The image builder is unavailable. Check host status and retry."],
  IMAGE_NOT_FOUND: ["未找到所需的镜像制品，请核对来源修订。", "Image artifact unavailable. Check the source revision."],
  IMAGE_BUILD_FAILED: ["镜像处理或冷启动失败。请核对根盘和内核。", "Image processing or cold boot failed. Check the disk and kernel."],
  INVALID_PROOF: ["启动验证证据无效，不能发布。", "Invalid boot evidence. Publishing is blocked."],
  REVALIDATION_FAILED: ["重新验证失败，修订已禁用。", "Revalidation failed. The revision is disabled."],
  CLEANUP_PENDING: ["等待回收确认，相关操作暂不可用。", "Waiting for cleanup confirmation. Actions are temporarily unavailable."],
  IMAGE_UNVERIFIED: ["镜像尚未通过验证，或验证已过期。", "The image has not been verified or verification has expired."],
  INVALID_ARGUMENT: ["请检查镜像格式、文件大小和填写的参数。", "Check the image format, file size and settings."],
  INVALID_STATE: ["当前状态不允许此操作，请刷新后重试。", "This action is no longer available. Refresh and try again."],
  STALE_VERSION: ["修订已更新。请刷新并核对当前状态。", "The revision changed. Refresh to review the latest state."],
  QUOTA_EXCEEDED: ["可用容量或配额不足，请释放空间后重试。", "Insufficient capacity or quota. Free space and try again."],
  UNSUPPORTED: ["当前运行环境不支持此操作。", "This action is not supported by this runtime."],
  FORBIDDEN: ["你没有执行此操作的权限。", "You do not have permission for this action."],
};

// A response body may describe a rejected script or a private local file. Never echo it.
export function ImageProblem({ error }: { error: unknown }) {
  const { t } = usePreferences();
  const raw = error instanceof ApiError ? error.code : typeof error === "string" ? error : "";
  const code = /^[A-Z][A-Z0-9_]{0,63}$/.test(raw) ? raw : "";
  return <Alert variant="destructive" role="alert" className="block wrap-anywhere">
    {issues[code] ? t(...issues[code]) : t("未能完成操作。请核对修订状态和可用容量。", "Operation unsuccessful. Check the revision state and available capacity.")}
    {code && <code className="ms-2 text-xs">{code}</code>}
  </Alert>;
}
