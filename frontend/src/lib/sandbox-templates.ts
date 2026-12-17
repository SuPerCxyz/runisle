import type { IdleAction, RuntimeProvider } from "./api";
import type { VmImage } from "./vm-images";

export type SandboxTemplateOption = {
  template_revision_id: string;
  label: string;
  provider_kind: string;
  runtime_instance_id: string;
  supported_idle_actions: IdleAction[];
  source: "provider" | "vm-image";
};

export function publishedBaseVmImages(images: readonly VmImage[]) {
  return images.filter((image) =>
    image.kind === "base" && image.state === "published" && image.is_current &&
    Boolean(image.template_revision_id?.trim()) && Boolean(image.runtime_instance_id?.trim()));
}

export function sandboxTemplateOptions(
  providers: readonly RuntimeProvider[],
  images: readonly VmImage[],
  vmLabel: (image: VmImage) => string,
): SandboxTemplateOption[] {
  const byId = new Map<string, SandboxTemplateOption>();
  for (const provider of providers) {
    const id = provider.template_revision_id?.trim();
    if (!id || byId.has(id)) continue;
    byId.set(id, {
      template_revision_id: id,
      label: id,
      provider_kind: provider.provider_kind,
      runtime_instance_id: provider.runtime_instance_id ?? "",
      supported_idle_actions: provider.supported_idle_actions ?? [],
      source: "provider",
    });
  }
  for (const image of publishedBaseVmImages(images)) {
    const id = image.template_revision_id.trim();
    if (byId.has(id)) continue;
    byId.set(id, {
      template_revision_id: id,
      label: vmLabel(image),
      provider_kind: "native_firecracker",
      runtime_instance_id: image.runtime_instance_id.trim(),
      supported_idle_actions: [],
      source: "vm-image",
    });
  }
  return [...byId.values()];
}
