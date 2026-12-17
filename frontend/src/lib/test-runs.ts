import type { EnvironmentRole, Scope } from "@/lib/environments";

export type TargetSpec = {
  kind: "external_url" | "sandbox_service"; allowed_origins: string[]; network_policy_id: string; credential_secret_refs: string[];
  base_url?: string; ownership_proof_ref?: string; health_path?: string; service_component_key?: string;
};
export type TestTarget = { target_id: string; project_id: string; name: string; spec: TargetSpec; spec_sha256: string; state: string; verification_state: string; version: number };
export type Browser = {
  engine: "chromium" | "firefox" | "webkit"; brand: string; version: string; channel?: string;
  os: { family: string; architecture?: string; version_constraint?: string };
};
export type BrowserExecution = {
  location: "local" | "remote"; framework: "playwright" | "webdriver" | "selenium"; protocol: "playwright" | "webdriver";
  provider_id?: string; provider_revision_id?: string; credential_secret_refs?: string[]; browser: Browser;
  context?: { viewport?: { width: number; height: number }; locale?: string; timezone_id?: string; headless?: boolean };
};
export type SuiteRef = { kind: "project_source"; source_id: string; project_revision_manifest_id: string; path: string } |
  { kind: "test_suite"; test_suite_id: string; test_suite_revision_id: string } | { kind: "artifact"; artifact_id: string; artifact_sha256: string };
export type Command = { executable: string; args: string[]; working_dir: string; timeout_seconds: number };
export type ServiceBinding = { env_name: string; component_key: string; port: number; scheme: "http"; value_kind: "origin" | "uri"; path?: string };
export type TestComponent = {
  component_key: string; role: EnvironmentRole; scope: Scope; environment_request: { mode: "auto" } | { mode: "profile"; profile_id: string; profile_revision_id: string } | { mode: "locked_plan"; plan_id: string };
  depends_on: string[]; expose_ports?: number[]; start_command?: Command; test_command?: Command; browser_execution?: BrowserExecution;
  service_bindings?: ServiceBinding[];
};
export type AxisValue = { value_id: string; kind: string; component_key?: string; browser?: Browser; browser_execution?: BrowserExecution };
export type Selection = { axis_id: string; value_id: string };
export type MatrixRule = { selections: Selection[]; reason: string };
export type PlanSpec = {
  suite: SuiteRef; target_id: string; expected_target_version: number; environments: TestComponent[];
  browser_execution?: BrowserExecution; matrix: { axes: { axis_id: string; values: AxisValue[] }[]; exclude: MatrixRule[]; include?: MatrixRule[];
    optional_combinations: MatrixRule[]; max_cells: number; generation?: "cartesian" | "include_only" };
  parallelism_limit: number; timeout_seconds: number; fail_fast: boolean;
  retry_policy?: { max_platform_attempts: number; max_framework_retries: number; retry_on: string[]; preserve_failed_attempts: true };
  test_data_isolation?: { mode: string }; artifact_policy: { collect_on: "always" | "failure"; kinds: string[]; retention_seconds: number; redact_secrets: true };
};
export type TestPlan = { test_plan_id: string; test_plan_revision_id: string; project_id: string; name: string; state: string; spec: PlanSpec;
  revision_number: number; version: number; spec_sha256: string; created_at: string };
export type Cell = {
  cell_id: string; cell_plan_id: string; selections: Selection[]; required: boolean; target_id: string; target_version: number;
  target_spec_sha256: string; suite: SuiteRef; primary_runner_plan_id: string | null; target_route: { kind: string; base_url: string } | null;
  capability_status: string; reasons: string[]; environment_plans: { component_key: string; role: string; plan_id: string | null;
    capability_status: string; reasons: string[]; evidence_artifact_ids: string[]; template_revision_id: string | null; profile_revision_id: string | null;
    runtime_instance_id: string | null; resource_limits: Record<string, number> | null;
    browser_execution: { resolved_browser: { engine: string; brand: string; version: string; os: Browser["os"] } } | null }[];
};
export type Preview = {
  preview_id: string; preview_sha256: string; test_plan_id: string; test_plan_revision_id: string; test_plan_version: number;
  project_revision_manifest_id: string; cells: Cell[]; raw_combination_count: number; final_cell_count: number; excluded_combinations: MatrixRule[];
  required_supported: number; required_unverified: number; required_unsupported: number; expires_at: string;
  budget: { max_cells: number; parallelism_limit: number; max_platform_attempts: number; timeout_seconds: number };
};
export type LockedPreview = {
  preview: Preview; derived_from_run_id: string | null; original_required_total: number; selected_required_total: number;
};
export type Attempt = {
  attempt_id: string; attempt_number: number; state: string; exit_code: number | null; error_code: string | null; started_at: string | null;
  finished_at: string | null; observed_browsers: { location: string; browser_os: { family: string; version: string; architecture?: string }; brand: string; version: string }[];
  component_workspaces: { workspace_id: string; sandbox_id: string | null; component_key: string; plan_id: string }[];
  coverage: { complete: boolean; test_inventory_sha256: string; framework_version: string; shard: { index: number; count: number } } | null;
  cleanup: { state: string; reason: string | null; evidence_artifact_ids: string[] }; artifact_ids: string[];
  checkpoint_ids: string[]; framework_retry_count: number;
};
export type Job = { job_id: string; cell_id: string; required: boolean; capability_status: string; state: string; error_code: string | null;
  attempts: Attempt[]; artifact_ids: string[]; flaky: boolean };
export type TestRun = { test_run_id: string; project_id: string; test_plan_id: string; test_plan_revision_id: string; preview_id: string;
  project_revision_manifest_id: string; desired_preview_sha256: string; state: string; outcome: string; jobs: Job[]; created_at: string; finished_at: string | null;
  coverage_complete?: boolean; version: number; summary: { required_total: number; required_passed: number; required_failed: number; required_unsupported: number; required_unverified: number;
    required_pending: number; required_cancelled: number; required_skipped: number; optional_failed: number; all_passed: boolean } };
export type TestArtifact = { artifact_id: string; cell_id: string; attempt_id: string; kind: string; sha256: string; size_bytes: number;
  media_type: string; resource_uri: string; expires_at: string | null; redaction_state: string };

export const localBrowsers = [
  { engine: "chromium", brand: "chromium", version: "151.0.7922.34", os: { family: "linux", architecture: "amd64" } },
  { engine: "firefox", brand: "playwright_firefox", version: "153.0", os: { family: "linux", architecture: "amd64" } },
  { engine: "webkit", brand: "playwright_webkit", version: "26.5", os: { family: "linux", architecture: "amd64" } },
] as const satisfies Browser[];

export function watchTestRun(run?: TestRun) {
  return run && ["queued", "planning", "running", "cancelling"].includes(run.state);
}
