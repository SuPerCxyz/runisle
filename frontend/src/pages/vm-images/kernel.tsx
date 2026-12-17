import { useState } from "react";
import { Choice, ChoiceItem } from "@/components/choice";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { usePreferences } from "@/lib/context";
import { MiB, usesUploadedKernel, type KernelOption, type VmImage } from "@/lib/vm-images";
import { ImageField } from "./fields";

export function KernelSource({ image }: { image: VmImage }) {
  const { t } = usePreferences();
  if (image.kernel_source === "reused") return t("复用已发布内核", "Reused kernel");
  return usesUploadedKernel(image) ? t("自带内核", "Uploaded kernel") : t("平台内核", "Platform kernel");
}

export function useKernel(options: KernelOption[], initial?: VmImage, locked = false) {
  const [mode, setMode] = useState(initial?.kernel_source ?? (usesUploadedKernel(initial) ? "uploaded" : "platform"));
  const [revision, setRevision] = useState(initial?.kernel_revision_id ?? "");
  const selected = options.find((item) => item.template_revision_id === revision);
  const uploaded = mode === "uploaded";
  const [file, setFile] = useState<File>();
  const [trusted, setTrusted] = useState(false);
  function choose(next?: File) {
    setFile(next);
    setTrusted(false);
  }
  function change(next: string) {
    if (locked || (next !== "uploaded" && next !== "platform" && next !== "reused")) return;
    setMode(next);
    setRevision("");
    choose();
  }
  const sizeOK = !!file && file.size >= MiB && file.size <= 128 * MiB;
  const valid = uploaded ? sizeOK && trusted : mode === "platform" || (locked ? !!revision : !!selected);
  const bytes = mode === "platform" ? 0 : uploaded ? file?.size :
    locked ? initial?.kernel_size_bytes : selected?.kernel_size_bytes;
  return { uploaded, change, choose, file, trusted, setTrusted, sizeOK, valid, mode, options, selected,
    revision, setRevision, bytes };
}

export function KernelFields({ value, locked, resetError }: { value: ReturnType<typeof useKernel>; locked: boolean; resetError: () => void }) {
  const { t } = usePreferences();
  const { uploaded, file, sizeOK, trusted, change, choose, setTrusted } = value;
  return <div className="grid min-w-0 gap-3 rounded-lg border p-3">
    <ImageField label={t("内核来源", "Kernel source")}>
      <Choice value={value.mode} disabled={locked} aria-label={t("内核来源", "Kernel source")}
        onValueChange={(mode) => { resetError(); change(mode); }}>
        <ChoiceItem value="platform">{t("平台内核", "Platform kernel")}</ChoiceItem>
        <ChoiceItem value="reused">{t("复用已发布内核", "Reuse published kernel")}</ChoiceItem>
        <ChoiceItem value="uploaded">{t("自带内核", "Uploaded kernel")}</ChoiceItem>
      </Choice>
    </ImageField>
    {value.mode === "reused" ? <>
      {!locked && <ImageField label={t("来源修订", "Source revision")}>
        <Choice className="*:min-w-0 *:truncate" required value={value.selected?.template_revision_id ?? ""} onValueChange={(id) => { resetError(); value.setRevision(id); }}>
          <ChoiceItem value="">{t("选择已发布的基础镜像", "Select a published base")}</ChoiceItem>
          {value.options.map((item) => <ChoiceItem key={item.template_revision_id} value={item.template_revision_id}>
            <span className="block max-w-[min(70vw,32rem)] whitespace-normal wrap-anywhere">{item.name} · v{item.revision_number} · {item.guest_kernel} · {item.kernel_sha256.slice(0, 12)}</span>
          </ChoiceItem>)}
        </Choice>
      </ImageField>}
      {locked ? <p className="text-sm wrap-anywhere">{t("已锁定来源", "Source locked")} · {value.revision}</p> :
        value.selected ? <div className="grid gap-1 text-xs wrap-anywhere">
          <span>{value.selected.name} · v{value.selected.revision_number} · {value.selected.guest_kernel} · {(value.selected.kernel_size_bytes / MiB).toFixed(2)} MiB · {value.selected.runtime_instance_id}</span>
          <code>SHA-256 · {value.selected.kernel_sha256}</code>
        </div> : (!value.options.length || value.revision) && <p role="status" className="text-sm text-muted-foreground">
          {value.revision ? t("原内核已不可选，请重新选择。", "The original kernel is no longer available. Select another.") :
            t("暂无可复用的已发布基础内核。", "No published base kernels are available for reuse.")}
        </p>}
      <p className="text-xs text-muted-foreground">{t("仅上传根盘。平台独立复制内核并重新验证，不会自动更换内核。", "Upload only the disk. The kernel is copied and verified independently, with no fallback.")}</p>
    </> : uploaded ? <>
      <ImageField label={t("内核文件", "Kernel file")}>
        <Input type="file" required onChange={(e) => { resetError(); choose(e.target.files?.[0]); }} />
      </ImageField>
      <p className="text-xs text-muted-foreground">{t("选择 1–128 MiB 未压缩的 x86_64 ELF64 小端可执行文件 vmlinux。内核须能直接启动此根盘，无需外置 initrd。验证失败不会改用平台内核。",
        "Select a 1–128 MiB uncompressed x86_64 little-endian ELF64 executable (vmlinux). It must boot this disk without an external initrd. Failed verification will not switch to the platform kernel.")}</p>
      {file && !sizeOK && <p role="alert" className="text-sm text-destructive">{t("内核大小须为 1–128 MiB。", "Kernel size must be 1–128 MiB.")}</p>}
      <label className="flex items-start gap-2 text-sm"><Checkbox className="mt-0.5" checked={trusted} disabled={!sizeOK}
        onCheckedChange={(value) => setTrusted(value === true)} />
        {t("我确认此内核来源可信，且有权使用和发布。", "I trust this kernel’s source and have permission to use and publish it.")}</label>
    </> : <p className="text-xs text-muted-foreground">{t("仅上传根盘，使用平台提供的内核。", "Upload only the root disk and use the platform kernel.")}</p>}
  </div>;
}
