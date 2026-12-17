import type { ImageRevision } from "./environments";
import type { ImageMetadata, MeasuredBrowsers, VmImage } from "./vm-images";

export type VmMetadata = ImageMetadata & Pick<VmImage,
  "template_revision_id" | "revision_number" | "name" | "kind" | "state" | "is_current" |
  "parent_revision_id" | "platform" | "kernel_revision_id" | "kernel_sha256" | "kernel_size_bytes" |
  "guest_kernel" | "size_bytes" | "min_rootfs_bytes" | "rootfs_sha256" | "verified_at" |
  "verification_expires_at" | "cold_boots" | "probe_sha256" | "desktop" | "browsers"
> & {
  series_id: string;
  measured_tools: { name: string; version: string; default_active: boolean }[];
  kernel_source: "platform" | "uploaded" | "reused";
  rootfs_format: "raw_ext4";
  verification_state: "verified" | "expired" | "unverified";
  guest_agent_sha256?: string;
  candidate_eligible: boolean;
};

// Catalog image_id is a provider identifier. Only template_revision_id identifies
// the same revision in both views; the VM series ID is a separate identifier.
export function vmMetadata(revision: VmImage | ImageRevision) {
  const data = revision.vm_metadata;
  if (!data || data.template_revision_id !== revision.template_revision_id ||
      ("actions" in revision && data.series_id !== revision.image_id)) return undefined;
  return data;
}

// Shared metadata omits local executable paths. Match each browser item back to
// the management response so the detail page can still show the local path.
function mergeBrowsers(shared: MeasuredBrowsers, local?: MeasuredBrowsers): MeasuredBrowsers {
  return {
    ...shared,
    items: (shared.items ?? []).map((item) => {
      const path = local?.items?.find((candidate) =>
        candidate.name === item.name && candidate.source === item.source &&
        candidate.version === item.version && candidate.bundle_revision === item.bundle_revision)?.executable_path;
      return path ? { ...item, executable_path: item.executable_path || path } : item;
    }),
  };
}

// Prefer the same selection attributes that MCP reads. Keep all actions, upload
// state, version preconditions and local tool paths from the management response.
export function displayVm(image: VmImage): VmImage {
  const data = vmMetadata(image);
  if (!data) return image;
  const desktop = data.desktop ?? image.desktop;
  const browsers = data.browsers ? mergeBrowsers(data.browsers, image.browsers) : image.browsers;
  return {
    ...image,
    name: data.name, description: data.description, purpose: data.purpose,
    tags: data.tags, preferences: data.preferences, release_notes: data.release_notes,
    declared_distribution: data.declared_distribution, declared_distribution_version: data.declared_distribution_version,
    declared_languages: data.declared_languages, platform: data.platform,
    size_bytes: data.size_bytes, min_rootfs_bytes: data.min_rootfs_bytes,
    kernel_source: data.kernel_source, kernel_sha256: data.kernel_sha256, guest_kernel: data.guest_kernel,
    kernel_size_bytes: data.kernel_size_bytes ?? image.kernel_size_bytes,
    rootfs_sha256: data.rootfs_sha256, probe_sha256: data.probe_sha256, cold_boots: data.cold_boots,
    verified_at: data.verified_at, verification_expires_at: data.verification_expires_at,
    ...(desktop !== undefined ? { desktop } : {}),
    ...(browsers !== undefined ? { browsers } : {}),
    measured_tools: data.measured_tools.map((tool, index) => {
      const local = image.measured_tools?.[index];
      const same = local?.name === tool.name && local.version === tool.version && local.default_active === tool.default_active;
      return { ...tool, executable_path: same ? local.executable_path : "" };
    }),
  };
}
