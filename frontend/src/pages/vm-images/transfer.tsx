import { useEffect, useRef, useState, type FormEvent } from "react";
import { useNavigate } from "react-router-dom";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { CirclePause, FileUp, LoaderCircle } from "lucide-react";
import { KernelFields, useKernel } from "./kernel";
import { ApiError, fileDigest, newIdempotencyKey } from "@/lib/api";
import { useApi, usePreferences } from "@/lib/context";
import { checkKernel, type ImportOptions, imageParts, imagePath, imageURL, MiB, transferImage, uploadedBytes, type VmImage } from "@/lib/vm-images";
import { Capacity, useDiskMinimum } from "./disk";
import { Button } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { ImageField, ImageProblem, useMetadata } from "./fields";

type Source = { revision?: VmImage; resume?: VmImage };

export function AutoCleanupList() {
  const { t } = usePreferences();
  return <div className="grid min-w-0 gap-2 rounded-lg border bg-muted/40 p-3 text-xs leading-relaxed wrap-anywhere sm:text-sm">
    <strong className="text-foreground">{t("自动清理白名单（仅平台保存的副本）", "Auto-cleanup allowlist (platform copy only)")}</strong>
    <ul className="list-disc space-y-1 ps-5">
      <li>{t("清空运行目录内容：/dev、/run、/tmp、/workspace、/proc；保留或重建目录（/dev 可为空或只含空 pts，/tmp 保持 01777）", "Empty runtime directories: /dev, /run, /tmp, /workspace and /proc; keep or recreate them (/dev may be empty or contain only an empty pts; /tmp remains 01777)")}</li>
      <li>{t("删除 /root/.ssh、/root/.viminfo、/root/.bash_history", "Remove /root/.ssh, /root/.viminfo and /root/.bash_history")}</li>
      <li>{t("删除 /etc/ssh/ssh_host_*（保留 SSH 配置）", "Remove /etc/ssh/ssh_host_* (SSH configuration is preserved)")}</li>
      <li>{t("清空 /etc/machine-id，并规范化 /var/lib/dbus/machine-id", "Empty /etc/machine-id and normalize /var/lib/dbus/machine-id")}</li>
      <li>{t("删除 /var/lib/systemd/random-seed", "Remove /var/lib/systemd/random-seed")}</li>
      <li>{t("删除 /var/lib/cloud/instances", "Remove /var/lib/cloud/instances")}</li>
    </ul>
    <p className="text-muted-foreground">{t("只修改平台保存的副本，不修改本机原文件；不扫描或清理项目文件、业务数据或凭据。不勾选或未确认时保持严格校验，白名单之外的不合格项仍会失败。此清理不保证移除任意文件中的全部敏感内容。", "Only the platform-saved copy is modified; your local original file is untouched. Project files, business data and credentials are not scanned or cleaned. Without confirmation, strict checks remain in place and issues outside the allowlist still fail. Cleanup does not guarantee removal of all sensitive content from arbitrary files.")}</p>
  </div>;
}

export function ImageTransfer(source: Source) {
  const { t } = usePreferences();
  const [open, setOpen] = useState(false);
  const [blocking, setBlocking] = useState(false);
  if (source.resume?.kind === "custom" || source.revision?.kind === "custom") return null;
  const title = source.resume ? t("继续上传", "Resume upload") : source.revision ? t("创建新版本", "Create revision") :
    t("导入虚拟机镜像", "Import VM image");
  return <Dialog open={open} onOpenChange={(next) => { if (!blocking) setOpen(next); }}>
    <DialogTrigger asChild><Button variant={source.revision ? "outline" : "default"}>
      <FileUp />{title}
    </Button></DialogTrigger>
    <DialogContent showCloseButton={!blocking} className="max-h-[calc(100dvh-2rem)] overflow-y-auto sm:max-w-2xl p-4 sm:p-6">
      <DialogHeader>
        <DialogTitle>{title}</DialogTitle>
        <DialogDescription className="grid min-w-0 gap-2 rounded-lg border bg-muted/40 p-3 text-start text-xs leading-relaxed wrap-anywhere sm:text-sm">
          <strong className="text-foreground">Firecracker · {t("根盘兼容性与清理要求", "Disk compatibility and cleanup")}</strong>
          <span><b>{t("格式", "Format")}</b> · {t("可信 Linux x86_64 无分区 raw ext4，启用 extents，块大小 1、2 或 4 KiB。需 /bin/sh 和 /usr/bin/uname，或提供两者的 /bin/busybox。", "Trusted Linux x86_64, unpartitioned raw ext4 with extents and 1, 2 or 4 KiB blocks. Include /bin/sh and /usr/bin/uname or /bin/busybox providing both.")}</span>
          <span><b>{t("清理", "Cleanup")}</b> · {t("保持 /dev、/run、/proc、/tmp、/workspace 和 /root/.ssh 为空。移除 machine-id、随机种子、SSH 主机密钥、云实例记录、凭据、私钥及项目数据。自动检查无法发现所有敏感内容。", "Keep /dev, /run, /proc, /tmp, /workspace and /root/.ssh empty. Remove machine-id, random seeds, SSH host keys, cloud state, credentials, private keys and project data. Checks cannot detect all sensitive content.")}</span>
          <span><b>{t("容量", "Capacity")}</b> · {t("16 MiB 至 8 GiB，按 512 字节对齐。预留 3 ×（根盘 + 非平台内核）。可用量已扣除待处理任务和节点 1.5 GiB 余量，租户配额 32 GiB。", "16 MiB to 8 GiB, aligned to 512 bytes. Reserve 3 × (disk + non-platform kernel). Availability accounts for pending jobs, 1.5 GiB of headroom and the 32 GiB tenant quota.")}</span>
        </DialogDescription>
      </DialogHeader>
      {open && <TransferForm {...source} blocking={blocking} setBlocking={setBlocking} close={() => setOpen(false)} />}
    </DialogContent>
  </Dialog>;
}

export function TransferProgress({ image, checked }: { image: VmImage; checked?: number }) {
  const { t } = usePreferences();
  const total = imageParts(image).reduce((sum, part) => sum + part.size_bytes, 0);
  if (!total) return null;
  const done = imageParts(image).reduce((sum, part) => sum + uploadedBytes(image, part), 0);
  return <div className="grid gap-2">
    <Progress label={t("上传进度", "Upload progress")} total={total} done={done} />
    {image.source && image.kernel && <>
      <Progress label={t("内核", "Kernel")} total={image.kernel.size_bytes} done={uploadedBytes(image, image.kernel)} />
      <Progress label={t("根盘", "Root disk")} total={image.source.size_bytes} done={uploadedBytes(image, image.source)} />
    </>}
    {checked !== undefined && checked < done && <p>{t("正在核对已上传分块", "Checking uploaded chunks")} · {(checked / MiB).toFixed(1)} MiB</p>}
  </div>;
}

function Progress({ label, total, done }: { label: string; total: number; done: number }) {
  const ratio = Math.floor(done * 100 / total);
  return <div className="grid gap-2 text-sm">
    <div className="flex flex-wrap justify-between gap-2"><span>{label}</span>
      <span className="tabular-nums">{(done / MiB).toFixed(1)} / {(total / MiB).toFixed(1)} MiB · {ratio}%</span></div>
    <div role="progressbar" aria-label={label} aria-valuenow={ratio} aria-valuemin={0} aria-valuemax={100}
      className="h-2 overflow-hidden rounded-full bg-primary/20">
      <div className="h-full bg-primary transition-transform" style={{ transform: 'translateX(-' + (100 - ratio) + '%)' }} />
    </div>
  </div>;
}

function TransferForm({ revision, resume, blocking, setBlocking, close }: Source & {
  blocking: boolean; setBlocking: (value: boolean) => void; close: () => void;
}) {
  const { api, actor } = useApi();
  const { t } = usePreferences();
  const cache = useQueryClient();
  const navigate = useNavigate();
  const [image, setImage] = useState(resume);
  const [disk, setDisk] = useState<File>();
  const [name, setName] = useState(revision?.name ?? "");
  const [autoCleanup, setAutoCleanup] = useState(false);
  const [busy, setBusy] = useState(false);
  const [checked, setChecked] = useState(0);
  const [error, setError] = useState<unknown>();
  const controller = useRef<AbortController | null>(null);
  const previous = useRef<{ hash: string; key: string } | null>(null);
  const { fields, metadata, valid } = useMetadata(revision);
  const options = useQuery({
    queryKey: ["vm-images", actor.tenant_id, actor.user_id, "import-options"], retry: false, gcTime: 0,
    enabled: !image && actor.role === "admin", refetchInterval: 30000,
    queryFn: ({ signal }) => api.read<ImportOptions>("/vm-images/import-options", signal),
  });
  const available = options.isSuccess ? options.data : undefined;
  const kernel = useKernel(available?.kernels ?? [], resume ?? revision, !!resume);
  const complete = image && imageParts(image).every((part) => !part.missing_chunks?.length);
  const bytes = disk?.size ?? 0;
  const minimum = useDiskMinimum(undefined, bytes);
  const filesOK = bytes >= 16 * MiB && bytes <= 8192 * MiB && bytes % 512 === 0;
  const reserved = kernel.bytes === undefined ? undefined : 3 * (bytes + kernel.bytes);
  const blocked = !filesOK ? t("根盘大小或对齐不符合要求", "Invalid disk size or alignment") :
    !minimum.valid ? t("最小系统盘设置不符合要求", "Invalid minimum disk size") :
    !available ? t("尚未取得可用容量", "Capacity unavailable") :
    reserved === undefined ? t("请先选择内核", "Select a kernel first") :
    kernel.uploaded && !kernel.sizeOK ? t("内核大小不符合要求", "Invalid kernel size") :
    reserved > available.tenant_remaining_bytes ? t("租户剩余额度不足", "Insufficient tenant quota") :
    reserved > available.reservation_available_bytes ? t("节点可用空间不足", "Insufficient host space") : undefined;
  const disabled = !complete && (!filesOK || !kernel.valid || (!image && (!name.trim() || !valid || !!blocked)));
  useEffect(() => () => controller.current?.abort(), []);
  function reflect(next: VmImage) {
    setImage(next);
    cache.setQueryData(["vm-images", actor.tenant_id, actor.user_id, "revision", next.template_revision_id], next);
  }
  async function submit(event: FormEvent) {
    event.preventDefault();
    if (busy || disabled || controller.current) return;
    const running = new AbortController();
    controller.current = running;
    setError(undefined);
    setChecked(0);
    setBusy(true);
    setBlocking(true);
    let current = image;
    try {
      if (kernel.uploaded && kernel.file && !complete) {
        await checkKernel(kernel.file);
        running.signal.throwIfAborted();
      }
      if (!current) {
        const input = { name: name.trim(), ...metadata, image_id: revision?.image_id,
          ...(autoCleanup ? { auto_cleanup: true } : {}),
          source: { name: "root.ext4", size_bytes: bytes }, min_rootfs_bytes: minimum.bytes,
          kernel_revision_id: kernel.mode === "reused" ? kernel.revision : undefined,
          kernel: kernel.file && { name: "vmlinux", size_bytes: kernel.file.size } };
        const hash = await fileDigest(new Blob([JSON.stringify(input)]));
        if (previous.current?.hash !== hash) previous.current = { hash, key: newIdempotencyKey() };
        current = await api.writeWithKey<VmImage>("POST", "/vm-images/imports",
          previous.current.key, input, running.signal);
        reflect(current);
      }
      if ((current.kernel_source ?? "platform") !== kernel.mode || !!current.kernel !== kernel.uploaded ||
          (kernel.mode === "reused" && current.kernel_revision_id !== kernel.revision)) {
        throw new ApiError(409, "IMAGE_KERNEL_INVALID", "");
      }
      if (disk && !complete) {
        setBlocking(false);
        current = await transferImage(api, current.template_revision_id, kernel.file ? [disk, kernel.file] : [disk], running.signal, (item, count) => {
          if (!running.signal.aborted) { reflect(item); setChecked(count); }
        });
      }
      running.signal.throwIfAborted();
      setBlocking(true);
      if (current.state === "uploading" && current.actions.includes("complete") && imageParts(current).every((part) => !part.missing_chunks?.length)) {
        current = await api.write<VmImage>("POST", imagePath(current.template_revision_id) + "/complete", {}, current.version);
        reflect(current);
      }
      close();
      navigate(imageURL(current.template_revision_id));
    } catch (issue) {
      if (!running.signal.aborted) setError(issue);
    } finally {
      controller.current = null;
      setBlocking(false);
      setBusy(false);
      void cache.invalidateQueries({ queryKey: ["vm-images", actor.tenant_id] });
    }
  }
  return <form onSubmit={submit} className="grid min-w-0 gap-4">
    <fieldset className="grid min-w-0 gap-4" disabled={busy}>
      {!image && <ImageField label={t("镜像名称", "Image name")}><Input required maxLength={128} value={name} onChange={(e) => setName(e.target.value)} /></ImageField>}
      {!complete && <>
        <ImageField label={t("根盘文件", "Root disk file")}>
          <Input type="file" required onChange={(e) => { setError(undefined); setDisk(e.target.files?.[0]); }} />
        </ImageField>
        {!image && minimum.fields}
        <KernelFields value={kernel} locked={!!image} resetError={() => setError(undefined)} />
        {image && disk && !filesOK && <p role="alert" className="text-sm text-destructive">{t("请重新选择原始根盘。", "Reselect the original root disk.")}</p>}
      </>}
      {!image && <>
        {options.isError && <ImageProblem error={options.error} />}
        {(disk || options.isError) && <Capacity size={bytes} reserved={reserved} options={available}
          blocked={blocked} refresh={() => void options.refetch()} pending={options.isFetching} />}
        {fields}
        <div className="grid min-w-0 gap-3 border-t pt-4">
          <label className="flex min-w-0 items-start gap-2 text-sm">
            <Checkbox className="mt-0.5" checked={autoCleanup} onCheckedChange={(value) => { setError(undefined); setAutoCleanup(value === true); }} />
            <span className="wrap-anywhere">
              <b>{t("确认自动清理平台副本（可选）", "Auto-clean the platform copy (optional)")}</b>
              {" "}{t("仅在勾选后执行下方固定白名单清理；不勾选则保持严格校验。", "The fixed allowlist cleanup below runs only when selected; otherwise strict checks remain unchanged.")}
            </span>
          </label>
          <AutoCleanupList />
        </div>
      </>}
    </fieldset>
    {image && <>
      <TransferProgress image={image} checked={busy ? checked : undefined} />
      {!complete && !busy && <p role="status" className="text-sm text-muted-foreground">{t("已保留收到的分块。可继续上传，或查看修订以取消任务。重新打开时请选择原文件。", "Accepted chunks are kept. Resume or open the revision to cancel the job. Reselect the original files when reopening.")}</p>}
    </>}
    {error !== undefined && <ImageProblem error={error} />}
    <DialogFooter className="flex-wrap">
      {busy && !blocking && <Button type="button" variant="outline" onClick={() => controller.current?.abort()}><CirclePause />{t("暂停上传", "Pause upload")}</Button>}
      {!busy && <Button type="button" variant="outline" onClick={() => { close(); if (image) navigate(imageURL(image.template_revision_id)); }}>
        {image ? t("查看修订", "View revision") : t("取消", "Cancel")}
      </Button>}
      <Button type="submit" disabled={busy || disabled}>
        {busy ? <><LoaderCircle className="motion-safe:animate-spin" />{t("处理中", "Processing")}</> : complete ? t("提交验证", "Submit for verification") :
          image ? t("继续上传", "Resume upload") : t("上传并验证", "Upload and verify")}
      </Button>
    </DialogFooter>
  </form>;
}
