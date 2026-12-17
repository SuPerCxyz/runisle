import { ApiError } from "@/lib/api";

export const repositoryPath = "/me/repository-access";
export type AuthType = "ssh_password" | "ssh_private_key";
export type Destination = {
  name: string; project_id: string; host: string; port: number; username: string;
  repository_path: string; host_key_sha256: string;
};
export type Grant = Destination & {
  access_id: string; auth_type: AuthType; enabled: boolean; version: number;
  created_at: string; updated_at: string;
};
export type Directory = { available: boolean; items: Grant[] };

export function invalidTarget(value: Destination) {
  const { host, port, username, repository_path: path, host_key_sha256: fingerprint } = value;
  if (!value.name.trim() || /\p{Cc}/u.test(value.name) || [...value.name].length > 64 || !value.project_id) return "incomplete";
  const parts = host.split(".");
  const address = /^[\d.]+$/.test(host)
    ? parts.length === 4 && parts.every(n => /^(0|[1-9][0-9]{0,2})$/.test(n) && Number(n) < 256)
    : host.length <= 253 && parts.every(n => /^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$/i.test(n));
  if (!address || !Number.isInteger(port) || port < 1 || port > 65535) return "host";
  if (!/^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$/.test(username)) return "username";
  if (path.length > 256 || path.replace(/^\//, "").split("/").some(part =>
    !/^[A-Za-z0-9_.][A-Za-z0-9_.-]*$/.test(part) || part === "." || part === "..")) return "path";
  if (!/^SHA256:[A-Za-z0-9+/]{43}$/.test(fingerprint)) return "fingerprint";
  const digest = fingerprint.slice(7);
  if (btoa(atob(digest)) !== digest + "=") return "fingerprint";
}

// Never display request bodies, backend text, stack traces or user-provided fragments.
export function failure(problem: unknown) {
  if (!(problem instanceof ApiError)) return "unknown";
  if (problem.code === "RESOURCE_LIMIT") return "limit";
  if (problem.code === "REPOSITORY_UNAVAILABLE") return "unavailable";
  if (problem.code === "STALE_VERSION") return "stale";
  if (problem.status === 403 || problem.status === 404) return "forbidden";
  if (problem.status === 409) return "conflict";
  if (problem.status === 400 || problem.status === 422) return "invalid";
  return "unknown";
}
