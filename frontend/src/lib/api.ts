import { ARTIFACT_FALLBACK_MAX_BYTES, MAX_SANDBOX_ARTIFACT_BYTES } from "./artifacts";
import { Sha256 } from "./sha256";

export type Actor = {
  tenant_id: string;
  user_id: string;
  role: "admin" | "member" | "viewer";
};

export type Tenant = { tenant_id: string; name: string; project_limit: number };
export type Page<T> = { items: T[]; next_cursor: string | null };
export type Project = {
  project_id: string;
  name: string;
  project_kind: string;
  state: "active" | "archived" | "deleting" | "deleted";
  version: number;
  project_revision_manifest_id: string | null;
  identities: {
    identity_id: string;
    kind: string;
    issuer: string;
    credential_free_fingerprint: string;
    verification: { state: string; verified_at: string | null; proof_ref: string };
  }[];
};

export type Workspace = {
  plan_id?: string;
  git_repositories?: { repository_id: string; mount_path: string; head_oid: string; branch_ref: string }[];
  workspace_id: string;
  name: string;
  project_id: string;
  base_revision: string;
  version: number;
  dirty_state: string;
  save_state: string;
  checkpoint_error?: string;
  checkpoint_failed_at?: string;
  unconfirmed_since?: string;
  unconfirmed_until?: string;
  recovery_reason?: string;
  unconfirmed_generation?: number;
  durability: string;
  durability_scope: string | null;
  current_generation: number;
  checkpoint_generation: number | null;
  last_checkpoint_id: string | null;
  writer_lease_owner: string | null;
  writer_lease_expires_at: string | null;
  fencing_epoch: number;
  updated_at: string;
};

export type ProjectRevision = {
  project_revision_manifest_id: string;
  manifest_digest: string;
  created_at: string;
  items: { project_source_id?: string; project_repository_id?: string; source_type: string; source_revision_id: string; mount_path: string }[];
};

export type Checkpoint = {
  checkpoint_id: string;
  checkpoint_generation: number;
  durability: string;
  durability_scope: string;
  created_at: string;
};

export type ManifestFile = {
  path: string;
  mode: number;
  size: number;
  sha256?: string;
  link_target?: string;
};

export type WorkspaceDiff = {
  base_revision: string;
  generation: number;
  changed_files: ManifestFile[];
  deleted_files: string[];
  truncated: boolean;
};

export type Operation = {
  can_cancel?: boolean;
  can_retry?: boolean;
  operation_id: string;
  state: "pending" | "running" | "cancel_requested" | "succeeded" | "failed" | "cancelled";
  progress_percent?: number;
  resource_id?: string;
  created_at?: string;
  completed_at?: string | null;
  error_code?: string | null;
  error_message?: string | null;
  result_checkpoint?: Checkpoint;
  observed_mount_state?: "mounted" | "materialized" | "detached";
  result_source_import?: {
    project_id: string;
    source_id: string;
    source_revision_id: string;
    project_revision_manifest_id: string;
    test_suite_id: string | null;
    test_suite_revision_id: string | null;
  };
  version: number;
};

export type AppEvent = {
  sequence: number;
  kind: string;
  state: string;
  project_id?: string;
  operation_id?: string;
  resource_id: string;
  created_at: string;
};

export type Events = { items: AppEvent[]; next_cursor: number };

export type IdleAction = "pause" | "hibernate" | "stop" | "delete";

export type RuntimeBudget = {
  inactivity_policy_available?: boolean;
  inactivity_policy_enabled?: boolean;
  active_execution?: boolean;
  can_manage_inactivity?: boolean;
  idle_shutdown_seconds?: number | null;
  idle_delete_seconds?: number | null;
  idle_shutdown_at?: string | null;
  idle_delete_at?: string | null;
  absolute_limit_at?: string | null;
  server_time?: string;
  max_runtime_seconds: number | null;
  idle_timeout_seconds: number | null;
  idle_action: IdleAction | null;
  running_elapsed_seconds: number;
  runtime_limit_at: string | null;
  idle_deadline_at: string | null;
  last_activity_at: string | null;
};

export type RuntimeProvider = {
  supported_idle_actions?: IdleAction[];
  runtime_instance_id: string;
  provider_kind: string;
  runtime_source_revision: string;
  template_revision_id: string;
  configured_runtime_version: string;
  capabilities: Record<string, string>;
};

export type Sandbox = {
  name?: string;
  is_owner?: boolean;
  delete_at?: string | null;
  runtime_budget?: RuntimeBudget;
  plan_id?: string | null;
  sandbox_id: string;
  project_id: string;
  workspace_ids: string[];
  runtime_instance_id: string;
  provider_kind: string;
  provider_state: string | null;
  template_revision_id: string;
  state: string;
  guest_agent_ready: boolean;
  hard_expires_at: string;
  provider_paused_expires_at?: string | null;
  vcpu?: number;
  memory_mb?: number;
  disk_size_mb?: number;
  version: number;
  created_at: string;
};

export type Readiness = {
  volume_id?: string;
  volume_state?: string;
  persistent_volumes?: boolean;
  workspace_attachment_action?: "attach" | "detach";
  display_name?: string;
  fork_snapshot_id?: string;
  supported_power_actions?: ("start" | "stop" | "reboot")[];
  runtime_budget?: RuntimeBudget;
  supported_idle_actions?: IdleAction[];
  supported_debug_adapters?: ("delve" | "debugpy")[];
  guest_agent_ready: boolean;
  pty_supported?: boolean;
  build_verified: boolean;
  workspace_ready: boolean;
  tools_ready: boolean;
  envd_version: string | null;
  observed_at: string | null;
  desired_state: string;
  provider_end_at: string | null;
  provider_termination_accepted_at: string | null;
  incarnation_id: string;
  delete_at?: string | null;
  warning_before_seconds?: number;
  warning_deadline_at?: string | null;
  warned_at?: string | null;
  checkpoint_before_delete?: boolean;
  checkpoint_interval_seconds?: number;
  hard_expiry?: {
    save_state?: string;
    reason_code?: string;
    checkpoint_error?: string;
    unconfirmed_generation?: number;
    unconfirmed_since?: string;
    unconfirmed_until?: string;
    reason?: "hard_expires_at" | "delete_at" | "max_runtime_seconds" | "idle_timeout_seconds" | "idle_delete_seconds";
    idle_action?: IdleAction;
    operation_id: string;
    state: string;
    last_checkpoint_id?: string;
    last_checkpoint_generation?: number;
    last_checkpoint_at?: string;
    uncheckpointed_changes_possible: boolean;
    native_recovery?: { asset_id: string; size_bytes: number };
  };
};

export type Execution = {
  execution_id: string;
  operation_id: string;
  state: string;
  exit_code: number | null;
  stdout: string;
  stderr: string;
  output_truncated: boolean;
};

export class ApiError extends Error {
  constructor(
    readonly status: number,
    readonly code: string,
    message: string,
    readonly requestID = "",
    readonly retryable = false,
  ) {
    super(message);
  }
}

export function resource(collection: string, id: string) {
  return "/" + collection + "/" + encodeURIComponent(id);
}

export function queryPath(path: string, filters: Record<string, string | number | undefined>) {
  const params = new URLSearchParams();
  for (const [name, value] of Object.entries(filters)) {
    if (value !== "" && value !== undefined) params.set(name, String(value));
  }
  const query = params.toString();
  return query ? path + "?" + query : path;
}

export function watchOperation(operation: Operation | undefined) {
  return operation?.state === "pending" || operation?.state === "running" || operation?.state === "cancel_requested";
}

export function newIdempotencyKey() {
  return Array.from(crypto.getRandomValues(new Uint8Array(16)), (byte) => byte.toString(16).padStart(2, "0")).join("");
}

export async function fileDigest(file: Blob) {
  if (!crypto.subtle) throw new ApiError(422, "DIGEST_UNAVAILABLE", "Open the console over HTTPS or localhost to verify the file digest.");
  const digest = new Uint8Array(await crypto.subtle.digest("SHA-256", await file.arrayBuffer()));
  return Array.from(digest, (byte) => byte.toString(16).padStart(2, "0")).join("");
}

async function readBoundedArtifact(response: Response, size: number, limit = 1024 * 1024) {
  const rejected = () => new ApiError(422, "ARTIFACT_UNVERIFIED", "The artifact exceeds its verified size.");
  const contentLength = response.headers.get("content-length");
  if (!Number.isSafeInteger(size) || size < 0 || size > limit || !response.body ||
      (contentLength !== null && (!/^\d+$/.test(contentLength) || Number(contentLength) > limit))) {
    await response.body?.cancel();
    throw rejected();
  }
  const bytes = new Uint8Array(size);
  const reader = response.body.getReader();
  let offset = 0;
  try {
    for (;;) {
      const next = await reader.read();
      if (next.done) break;
      if (next.value.byteLength > size - offset) {
        await reader.cancel();
        throw rejected();
      }
      bytes.set(next.value, offset);
      offset += next.value.byteLength;
    }
  } finally {
    reader.releaseLock();
  }
  if (offset !== size) throw rejected();
  return new Blob([bytes], { type: response.headers.get("content-type") ?? "" });
}

export type SandboxArtifact = {
  artifact_id: string; sandbox_id: string; project_id: string; filename: string;
  size_bytes: number; sha256: string; created_at: string;
  expires_at?: string | null;
};

export type SandboxArtifactUsage = {
  used_bytes: number;
  reserved_bytes: number;
  quota_bytes: number;
};

export type SandboxArtifactDeletion = { artifact_id: string; deleted: true };
export type SandboxArtifactDownloadProgress = { loaded: number; total: number };
export type SandboxArtifactDownloadResult = "saved" | "started" | "cancelled";

export function artifactFilename(value: string) {
  return /^[A-Za-z0-9][A-Za-z0-9._-]{0,119}$/.test(value) && !value.endsWith(".") &&
    !/^(?:con|prn|aux|nul|com[0-9]|lpt[0-9])(?:\.|$)/i.test(value) ? value : "artifact.bin";
}

function saveBlob(file: Blob, filename: string) {
  const objectURL = URL.createObjectURL(file);
  const link = document.createElement("a");
  link.href = objectURL;
  link.download = filename;
  link.click();
  setTimeout(() => URL.revokeObjectURL(objectURL), 1000);
}

export type ConsoleSession = Actor & {
  username: string;
  expires_at: string;
  must_change_password: boolean;
  csrf_token: string;
};

export class ApiClient {
  private writes = new Map<string, string>();
  private readonly lifetime = new AbortController();

  close() {
    this.lifetime.abort();
    this.writes.clear();
  }

  constructor(private auth: string | { csrf_token: string }, private onUnauthorized?: () => void) {}

  static restore(signal: AbortSignal) {
    return new ApiClient({ csrf_token: "" }).read<ConsoleSession>("/auth/session", signal);
  }

  // 密码只进入一次请求，不参与通用写操作的幂等缓存和 React Query。
  static login(username: string, password: string) {
    return new ApiClient({ csrf_token: "" }).request<ConsoleSession>("/auth/login", "POST", new Headers(),
      JSON.stringify({ username, password }));
  }

  changePassword(current: string, next: string) {
    return this.request<{ changed: true }>("/auth/password", "POST", new Headers(),
      JSON.stringify({ current_password: current, new_password: next }));
  }

  setMemberPassword<T>(id: string, version: number, passwordVersion: number, username: string, password: string) {
    return this.request<T>(resource("users", id) + "/password", "PUT", new Headers({ "If-Match": JSON.stringify(String(version)) }),
      JSON.stringify({ username, temporary_password: password, expected_password_version: passwordVersion }));
  }

  // 单向提交，不进入通用幂等缓存；调用方只处理状态，不保留响应正文。
  async changeRepositoryAccess(path: string, method: "POST" | "PATCH" | "DELETE", input?: object, version?: number) {
    if (window.location.protocol !== "https:") throw new ApiError(403, "HTTPS_REQUIRED", "HTTPS required");
    const headers = new Headers({ "Idempotency-Key": newIdempotencyKey() });
    if (version !== undefined) headers.set("If-Match", JSON.stringify(String(version)));
    const response = await this.fetchResponse(path, method, headers, input && JSON.stringify(input));
    await response.body?.cancel().catch(() => {});
  }

  logout() {
    return this.request<{ logged_out: true }>("/auth/logout", "POST", new Headers());
  }

  read<T>(path: string, signal?: AbortSignal) {
    return this.request<T>(path, "GET", new Headers(), undefined, signal);
  }

  async verifiedTestArtifact(path: string, artifact: { size_bytes: number; sha256: string; media_type: string }, signal: AbortSignal) {
    const media = artifact.media_type.split(";")[0];
    const response = await this.fetchResponse(path, "GET", new Headers({ Accept: media }), undefined, signal);
    const file = await readBoundedArtifact(response, artifact.size_bytes);
    if (file.type.split(";")[0] !== media || file.size > 1024 * 1024 || file.size !== artifact.size_bytes ||
        await fileDigest(file) !== artifact.sha256) {
      throw new ApiError(422, "ARTIFACT_UNVERIFIED", "The preview differs from the verified artifact.");
    }
    return file;
  }

  async putImageChunk<T>(id: string, part: string, index: number, bytes: Blob, sha256: string, signal: AbortSignal) {
    const path = queryPath(resource("vm-images", id) + "/chunks/" + index, { part, progress: "compact" });
    const response = await this.fetchResponse(path, "PUT", new Headers({ "X-Chunk-SHA256": sha256 }), bytes, signal);
    return await response.json() as T;
  }

  async uploadChunk(id: string, file: File) {
    await this.fetchResponse(resource("uploads", id) + "/chunks/0", "PUT", new Headers(), file);
  }

  async download(path: string, filename: string, input?: object, expected?: { size_bytes: number; sha256: string }) {
    const response = await this.fetchResponse(path, input ? "POST" : "GET", new Headers(), input ? JSON.stringify(input) : undefined);
    const file = expected && expected.size_bytes <= 1024 * 1024 ? await readBoundedArtifact(response, expected.size_bytes) : await response.blob();
    if (expected && (file.size !== expected.size_bytes || await fileDigest(file) !== expected.sha256)) {
      throw new ApiError(422, "ARTIFACT_UNVERIFIED", "The downloaded file differs from the verified artifact.");
    }
    saveBlob(file, filename);
  }

  sandboxArtifactUsage(signal?: AbortSignal) {
    return this.read<SandboxArtifactUsage>("/sandbox-artifacts/usage", signal);
  }

  deleteSandboxArtifact(id: string) {
    return this.write<SandboxArtifactDeletion>("DELETE", resource("sandbox-artifacts", id));
  }

  async downloadSandboxArtifact(
    artifact: SandboxArtifact,
    signal: AbortSignal,
    onProgress?: (progress: SandboxArtifactDownloadProgress) => void,
  ): Promise<SandboxArtifactDownloadResult> {
    const invalid = () => new ApiError(422, "ARTIFACT_UNVERIFIED", "Artifact integrity check failed.");
    const streamingRequired = () => new ApiError(422, "ARTIFACT_STREAMING_UNSUPPORTED",
      "Large artifacts require File System Access streaming or MCP chunked reads.");
    const { size_bytes: size, sha256: hash, artifact_id: id } = artifact;
    if (!/^[a-zA-Z0-9_-]+$/.test(id) || !Number.isSafeInteger(size) || size < 0 || size > MAX_SANDBOX_ARTIFACT_BYTES ||
      !/^[0-9a-f]{64}$/.test(hash)) throw invalid();
    signal.throwIfAborted();
    this.lifetime.signal.throwIfAborted();
    const filename = artifactFilename(artifact.filename);
    type FileWritable = {
      write: (chunk: Uint8Array) => Promise<void>;
      close: () => Promise<void>;
      abort: () => Promise<void>;
    };
    type SavePicker = (options?: { suggestedName?: string }) => Promise<{ createWritable: () => Promise<FileWritable> }>;
    const showSaveFilePicker = (window as unknown as { showSaveFilePicker?: SavePicker }).showSaveFilePicker;
    let writable: FileWritable | undefined;
    if (typeof showSaveFilePicker === "function") {
      try {
        const handle = await showSaveFilePicker({ suggestedName: filename });
        writable = await handle.createWritable();
      } catch (error) {
        if (signal.aborted || this.lifetime.signal.aborted) throw error;
        const name = typeof error === "object" && error !== null && "name" in error ? String((error as { name?: unknown }).name) : "";
        if (name === "AbortError") return "cancelled";
        writable = undefined;
      }
    }
    if (!writable && size > ARTIFACT_FALLBACK_MAX_BYTES) throw streamingRequired();
    const headers = new Headers({ Accept: "application/octet-stream" });
    let result: Response;
    try {
      result = await this.fetchResponse(resource("sandbox-artifacts", id) + "/download", "GET", headers, undefined, signal);
    } catch (error) {
      if (writable) await writable.abort().catch(() => undefined);
      throw error;
    }
    const digest = btoa(hash.match(/../g)!.map((pair) => String.fromCharCode(parseInt(pair, 16))).join(""));
    if (result.status !== 200 || !/^attachment(?:;|$)/i.test(result.headers.get("Content-Disposition") ?? "") ||
      result.headers.get("Content-Type")?.split(";")[0] !== "application/octet-stream" ||
      result.headers.get("Content-Digest") !== "sha-256=:" + digest + ":") {
      await result.body?.cancel();
      if (writable) await writable.abort().catch(() => undefined);
      throw invalid();
    }
    if (!writable) {
      const blob = await readBoundedArtifact(result, size, ARTIFACT_FALLBACK_MAX_BYTES);
      if (await fileDigest(blob) !== hash) throw invalid();
      signal.throwIfAborted();
      this.lifetime.signal.throwIfAborted();
      saveBlob(blob, filename);
      onProgress?.({ loaded: size, total: size });
      return "started";
    }
    const hasher = new Sha256();
    let loaded = 0;
    const reader = result.body?.getReader();
    try {
      if (!reader) {
        if (size !== 0 || hasher.digestHex() !== hash) throw invalid();
        await writable.close();
        onProgress?.({ loaded: 0, total: 0 });
        return "saved";
      }
      onProgress?.({ loaded: 0, total: size });
      for (;;) {
        signal.throwIfAborted();
        this.lifetime.signal.throwIfAborted();
        const next = await reader.read();
        if (next.done) break;
        const chunk = next.value;
        if (!chunk || chunk.byteLength === 0) continue;
        loaded += chunk.byteLength;
        if (loaded > size) {
          await reader.cancel();
          throw invalid();
        }
        hasher.update(chunk);
        await writable.write(chunk);
        onProgress?.({ loaded, total: size });
      }
      signal.throwIfAborted();
      this.lifetime.signal.throwIfAborted();
      if (loaded !== size || hasher.digestHex() !== hash) throw invalid();
      await writable.close();
      return "saved";
    } catch (error) {
      await reader?.cancel().catch(() => undefined);
      await writable.abort().catch(() => undefined);
      throw error;
    } finally {
      reader?.releaseLock();
    }
  }

  async write<T>(method: "POST" | "PUT" | "PATCH" | "DELETE", path: string, input?: object, version?: number) {
    const body = input === undefined ? undefined : JSON.stringify(input);
    const identity = body && input && (("home_files" in input && input.home_files !== undefined) || ("variables" in input && input.variables !== undefined))
      ? await fileDigest(new Blob([body])) : body;
    const fingerprint = JSON.stringify([method, path, version, identity]);
    const key = this.writes.get(fingerprint) ?? newIdempotencyKey();
    this.writes.set(fingerprint, key);
    const headers = new Headers({ "Idempotency-Key": key });
    if (version !== undefined) headers.set("If-Match", JSON.stringify(String(version)));
    try {
      const result = await this.request<T>(path, method, headers, body);
      this.writes.delete(fingerprint);
      return result;
    } catch (error) {
      if (error instanceof ApiError && error.status >= 400 && error.status < 500 && !error.retryable) {
        this.writes.delete(fingerprint);
      }
      throw error;
    }
  }

  writeWithKey<T>(method: "POST" | "DELETE", path: string, key: string, input: object | undefined, signal: AbortSignal, version?: number) {
    const headers = new Headers({ "Idempotency-Key": key });
    if (version !== undefined) headers.set("If-Match", JSON.stringify(String(version)));
    return this.request<T>(path, method, headers, input === undefined ? undefined : JSON.stringify(input), signal);
  }

  private async request<T>(path: string, method: string, headers: Headers, body?: string, signal?: AbortSignal) {
    const response = await this.fetchResponse(path, method, headers, body, signal);
    return await response.json() as T;
  }

  private async fetchResponse(path: string, method: string, headers: Headers, body?: string | Blob, signal?: AbortSignal) {
    signal = signal ? AbortSignal.any([this.lifetime.signal, signal]) : this.lifetime.signal;
    headers.set("X-RunIsle-Console", "1");
    if (typeof this.auth === "string") {
      headers.set("Authorization", "Bearer " + this.auth);
    } else {
      if (window.location.protocol !== "https:") throw new ApiError(403, "HTTPS_REQUIRED", "HTTPS required");
      if (this.auth.csrf_token) headers.set("X-CSRF-Token", this.auth.csrf_token);
    }
    if (body !== undefined) headers.set("Content-Type", typeof body === "string" ? "application/json" : "application/octet-stream");
    const response = await fetch("/api/v1" + path, { method, headers, body, signal, credentials: typeof this.auth === "string" ? "omit" : "same-origin",
      cache: "no-store", redirect: "error" });
    if (!response.ok) {
      const details = await response.json().catch(() => null) as {
        code?: string;
        message?: string;
        request_id?: string;
        retryable?: boolean;
        resolution?: { reason?: string };
      } | null;
      if (response.status === 401 || details?.code === "PASSWORD_CHANGE_REQUIRED") this.onUnauthorized?.();
      throw new ApiError(
        response.status, details?.code ?? details?.resolution?.reason ?? "HTTP_ERROR", details?.message ?? response.statusText,
        details?.request_id ?? response.headers.get("X-Request-ID") ?? "", details?.retryable ?? false,
      );
    }
    return response;
  }
}
