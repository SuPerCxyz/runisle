import type { VmMetadata } from "./vm-selection";
import { queryPath, type ApiClient, type Page } from "@/lib/api";

export type Scope = { kind: "project" } | { kind: "source"; source_id: string } | { kind: "path"; source_id: string; path: string };
export const taskKinds = ["develop", "debug", "build", "unit_test", "integration_test", "e2e", "analysis"] as const;
export const environmentRoles = ["workspace", "app_under_test", "test_runner", "dependency"] as const;
export type TaskKind = typeof taskKinds[number];
export type EnvironmentRole = typeof environmentRoles[number];
export type EnvironmentContext = { scope: Scope; task_kind: TaskKind; role: EnvironmentRole; target_id?: string };
export type Platform = { os: string; architecture: string; distribution?: string; distribution_version?: string; libc?: string };
export type Artifact = {
  kind: "oci" | "firecracker" | "e2b_build";
  image_ref?: string; image_digest?: string; rootfs_digest?: string; kernel_digest?: string; guest_agent_digest?: string;
  firecracker_version?: string; template_id?: string; build_id?: string; runtime_instance_id?: string;
};
export type Tool = { name: string; version: string; executable_path: string; active_by_default?: boolean; probe_artifact_id: string; observed_at?: string };
export type Requirement = { name: string; version_constraint: string; required: boolean; purpose: string };
export type ImageRevision = {
  vm_metadata?: VmMetadata;
  template_revision_id: string; image_id: string; revision_number: number; artifact: Artifact; platform: Platform;
  declared_capabilities: string[]; measured_tools: Tool[]; verification_state: string; verification_artifact_ids: string[];
  manifest_sha256: string; created_at: string; verified_at: string | null;
};
export type CatalogImage = {
  image_id: string; name: string; tags: string[]; catalog_status: "enabled" | "disabled" | "deprecated" | "quarantined";
  current_template_revision_id: string; revisions: ImageRevision[]; version: number;
};
export type ProfileSpec = {
  selection: { mode: "capability_match" } | { mode: "pinned_template"; template_revision_id: string };
  runtime_instance_ids: string[];
  platform?: Platform;
  tool_requirements: Requirement[];
  required_capabilities: string[];
  secret_refs: string[];
  resource_limits: { vcpu: number; memory_mb: number; disk_size_mb?: number };
  working_directory?: string;
  package_install_policy: "allow_declared" | "locked" | "deny";
  fallback_policy: "none" | "compatible_verified" | "build_if_authorized";
};
export type Profile = {
  profile_id: string; profile_revision_id: string; revision_number: number; name: string; description?: string;
  state: "active" | "archived"; spec: ProfileSpec; spec_sha256: string; version: number; created_at: string;
};
export type BindingPolicy = { selection: "pinned_revision" | "follow_latest_compatible"; fallback: "none" | "compatible_verified"; revalidate_on_dependency_change: boolean };
export type Binding = {
  binding_id: string; project_id: string; scope: Scope; task_kind: TaskKind; role: EnvironmentRole; target_id: string | null;
  profile_id: string; profile_revision_id: string; policy: BindingPolicy; state: string; version: number; created_at: string;
};
export type Bindings = Page<Binding> & { bindings_version: number };
export type HistoryEvent = {
  history_id: string; binding_id: string | null; environment_context: EnvironmentContext; desired_plan_id: string; observed_template_revision_id: string | null;
  observed_runtime_instance_id: string | null; observed_tools: Tool[]; observed_artifact: Artifact | null; project_revision_manifest_id: string;
  dependency_fingerprint: string; outcome: string; evidence_artifact_ids: string[]; recorded_at: string;
};
export type EnvironmentPlan = {
  plan_id: string; profile_id: string | null; profile_revision_id: string | null; template_revision_id: string;
  runtime_instance_id: string; artifact: Artifact; selected_tools: Tool[]; dependency_fingerprint: string;
  project_revision_manifest_id: string; environment_context: EnvironmentContext; plan_sha256: string; capability_status: string;
  revalidate_after: string | null; selection_origin: string;
};
export type Resolution = { plan: EnvironmentPlan | null; environment_resolution: { status: string; reasons: string[]; next_action?: string } };

export function currentRevision(image: CatalogImage): ImageRevision | undefined {
  return image.revisions.find((revision) => revision.template_revision_id === image.current_template_revision_id);
}

export async function readPages<T>(api: ApiClient, path: string, filters: Record<string, string>, signal?: AbortSignal) {
  const items: T[] = [];
  let cursor: string | undefined;
  do {
    const page: Page<T> = await api.read(queryPath(path, { ...filters, cursor, limit: 100 }), signal);
    items.push(...page.items);
    cursor = page.next_cursor ?? undefined;
  } while (cursor);
  return items;
}
