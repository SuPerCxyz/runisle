import type { VmMetadata } from "./vm-selection";
import { ApiError, fileDigest, resource, type ApiClient } from "./api";
import type { Platform } from "./environments";

export type ImagePart = {
  name: string; size_bytes: number; sha256?: string;
  missing_chunks: number[]; chunk_sha256?: Record<string, string>;
};
export type Language = { name: string; version: string };
export type MeasuredTool = { name: string; version: string; executable_path: string; default_active: boolean };
export type MeasuredDesktop = {
  available: boolean;
  environments: string[];       // gnome/kde/xfce/lxde/mate/cinnamon/budgie/sway/i3/openbox
  display_servers: string[];    // x11/wayland
};
export type BrowserName = "chrome" | "chromium" | "chromium-headless-shell" | "firefox" | "webkit" | "edge";
export type MeasuredBrowserItem = {
  name: BrowserName;
  source: "system" | "playwright";
  version?: string;
  bundle_revision?: string;     // Playwright directory build number, digits only
  executable_path?: string;     // Only top-level VMImage browsers.items have this
};
export type MeasuredBrowsers = { supported: boolean; items: MeasuredBrowserItem[] };
export type ImageMetadata = {
  description: string; purpose: string; tags: string[]; preferences: string[];
  declared_distribution?: string; declared_distribution_version?: string;
  declared_languages?: Language[]; release_notes?: string;
};
export type KernelOption = {
  template_revision_id: string; name: string; revision_number: number; runtime_instance_id: string;
  kernel_size_bytes: number; kernel_sha256: string; guest_kernel: string;
};
export type ImportOptions = {
  reservation_available_bytes: number; tenant_remaining_bytes: number; kernels: KernelOption[];
};
export type VmImage = ImageMetadata & {
  vm_metadata?: VmMetadata;
  image_id: string; template_revision_id: string; revision_number: number; kind: "base" | "custom";
  name: string; version: number; parent_revision_id?: string; owner_id: string; is_current: boolean;
  state: "uploading" | "queued" | "building" | "verifying" | "verified" | "published" | "disabled" | "revoked" | "failed" | "cancelled" | "deleting" | "delete_failed";
  actions: string[]; source?: ImagePart; min_rootfs_bytes?: number; chunk_size: number;
  kernel?: ImagePart; kernel_source?: "platform" | "uploaded" | "reused"; kernel_revision_id?: string; kernel_sha256?: string;
  kernel_size_bytes?: number; guest_kernel?: string;
  runtime_instance_id: string; operation_id?: string; error_code?: string; auto_cleanup?: boolean;
  created_at: string; updated_at: string; expires_at?: string; verified_at?: string; verification_expires_at?: string;
  rootfs_sha256?: string; probe_sha256?: string; cold_boots?: number; size_bytes?: number; platform?: Platform;
  desktop?: MeasuredDesktop; browsers?: MeasuredBrowsers;
  measured_tools: MeasuredTool[];
};

export type ImageMatch = {
  status: "resolved" | "needs_selection" | "incompatible" | "blocked" | "needs_revalidation";
  plan_id?: string; template_revision_id?: string; reasons: string[];
  candidates: { template_revision_id: string; name: string; score: number; reasons: string[]; size_bytes?: number; distribution?: string; distribution_version?: string }[];
};

export const imagePath = (id: string) => resource("vm-images", id);
export const imageURL = (id?: string) => (id ? resource("image-catalog", id) : "/image-catalog") + "?view=vm";
export const imageParts = (image: VmImage) => image.source
  ? (image.kernel ? [image.source, image.kernel] : [image.source])
  : [];
export const usesUploadedKernel = (image?: VmImage) => image?.kernel_source === "uploaded" || !!image?.kernel;
export const kernelBytes = (image?: VmImage) => image?.kernel_size_bytes ?? image?.kernel?.size_bytes ?? 0;
export const imageActive = (image: VmImage) => ["queued", "building", "verifying", "deleting"].includes(image.state);
export const MiB = 1024 * 1024;
export const terms = (line: string) => [...new Set(line.split(/[,，]/).map((word) => word.trim()).filter(Boolean))];
export const validTerms = (items: string[]) => items.length <= 16 && items.every((item) => Array.from(item).length <= 64);

export function uploadedBytes(image: VmImage, item: ImagePart) {
  return item.size_bytes - (item.missing_chunks ?? []).reduce((n, i) =>
    n + Math.min(image.chunk_size, item.size_bytes - i * image.chunk_size), 0);
}

// Fast client feedback only. The isolated host checks the complete ELF and boots it.
export async function checkKernel(file: File) {
  const h = new DataView(await file.slice(0, 64).arrayBuffer());
  if (h.byteLength !== 64 || h.getUint32(0) !== 0x7f454c46 || h.getUint8(4) !== 2 ||
      h.getUint8(5) !== 1 || h.getUint16(16, true) !== 2 || h.getUint16(18, true) !== 62) {
    throw new ApiError(422, "IMAGE_KERNEL_INVALID", "");
  }
}

// Never retain a whole drive or a local path. Check all previously accepted blocks
// before writing any missing block, including when the user reselects files.
export async function transferImage(api: ApiClient, id: string, files: File[], signal: AbortSignal,
  progress: (item: VmImage, checked: number) => void) {
  let item = await api.read<VmImage>(imagePath(id), signal);
  const parts = imageParts(item);
  if (item.kind !== "base" || !item.source || item.state !== "uploading" || item.chunk_size !== 4 * MiB || !item.actions.includes("cancel")) {
    throw new ApiError(409, "INVALID_STATE", "");
  }
  const mismatch = () => new ApiError(422, "DIGEST_MISMATCH", "");
  if (files.length !== parts.length || (item.source && usesUploadedKernel(item) && !item.kernel)) throw mismatch();
  let checked = 0;
  const pending: { file: File; part: string; index: number }[] = [];
  for (const [position, part] of parts.entries()) {
    const key = position === 0 ? "root" : "kernel";
    const file = files[position];
    if (!file || file.size !== part.size_bytes) throw mismatch();
    const missing = new Set(part.missing_chunks);
    for (let index = 0; index < Math.ceil(file.size / item.chunk_size); index++) {
      signal.throwIfAborted();
      if (missing.has(index)) {
        pending.push({ file, part: key, index });
      } else {
        const block = file.slice(index * item.chunk_size, (index + 1) * item.chunk_size);
        if (await fileDigest(block) !== part.chunk_sha256?.[index]) throw mismatch();
        checked += block.size;
        progress(item, checked);
      }
    }
  }
  // Send the kernel first so a large root disk never obscures early kernel errors.
  for (const { file, part, index } of pending.sort((a, b) => Number(b.part === "kernel") - Number(a.part === "kernel"))) {
    signal.throwIfAborted();
    const block = file.slice(index * item.chunk_size, (index + 1) * item.chunk_size);
    item = await api.putImageChunk<VmImage>(id, part, index, block, await fileDigest(block), signal);
    checked += block.size;
    progress(item, checked);
  }
  return item;
}
