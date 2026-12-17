import { Facts } from "@/components/page";
import { usePreferences } from "@/lib/context";
import type { Artifact, Platform } from "@/lib/environments";

type ArtifactKey = Exclude<keyof Artifact, "kind">;
type FieldDescription = [key: ArtifactKey, zh: string, en: string];
const fieldsByKind: Record<Artifact["kind"], FieldDescription[]> = {
  oci: [
    ["image_ref", "镜像引用", "Image reference"],
    ["image_digest", "OCI 镜像摘要", "OCI image digest"],
  ],
  e2b_build: [
    ["template_id", "模板 ID", "Template ID"],
    ["build_id", "构建 ID", "Build ID"],
    ["runtime_instance_id", "运行实例 ID", "Runtime instance ID"],
  ],
  firecracker: [
    ["rootfs_digest", "根盘摘要", "Root filesystem digest"],
    ["kernel_digest", "内核摘要", "Kernel digest"],
    ["guest_agent_digest", "Guest Agent 摘要", "Guest agent digest"],
    ["firecracker_version", "Firecracker 版本", "Firecracker version"],
  ],
};

const platformFields = [
  ["distribution", "发行版", "Distribution"],
  ["distribution_version", "发行版版本", "Distribution version"],
  ["libc", "C 运行库", "C library"],
] as const;

export function PlatformDetails({ platform }: { platform: Platform }) {
  const { t } = usePreferences();
  const present = platformFields.filter(([key]) => platform[key]);
  if (present.length === 0) return null;
  return <Facts className="mt-3" items={present.map(([key, zh, en]) => [t(zh, en), platform[key]])} />;
}

export function PinnedArtifact({ artifact }: { artifact: Artifact }) {
  const { t } = usePreferences();
  return <div className="mt-4 border-t pt-3">
    <h3 className="mb-2 font-medium">{t("固定运行制品", "Pinned runtime artifact")}</h3>
    <Facts items={fieldsByKind[artifact.kind].map(([key, zh, en]) =>
      [t(zh, en), artifact[key] ? <code className="break-all text-xs">{artifact[key]}</code> : "—"])} />
  </div>;
}
