export type NetworkMode = "disabled" | "allowlist" | "business";
export type Rule = { protocol: "tcp" | "udp" | "icmp"; target: string; port?: number };
export type Outbound = { mode: NetworkMode; allow: Rule[]; deny: Rule[] };
export type OutboundScope = "shared" | "personal";
export type OutboundConfig = {
  outbound_policy_id: string;
  name: string;
  description: string;
  outbound: Outbound;
  scope: OutboundScope;
  built_in: boolean;
  owner_id?: string;
  version: number;
  reference_count?: number;
  created_at?: string;
  updated_at?: string;
};
export const OUTBOUND_PUBLIC_ID = "outpol_public";
export const OUTBOUND_OFFLINE_ID = "outpol_offline";
export type ProjectPolicy = {
  version: number; enabled: boolean; can_manage: boolean; affected_count: number; pending_count: number;
  outbound: Outbound;
  outbound_policy_id?: string;
};
export type ManagedFile = { enabled?: boolean; path: string; size_bytes: number; sha256: string };
export type DraftFile = { enabled?: boolean; path: string; content?: string; saved?: ManagedFile };
export type Variable = { name: string; size_bytes: number; sha256: string; enabled?: boolean };
export type DraftVariable = { name: string; value?: string; saved?: Variable; enabled?: boolean };
export type Personal = { version: number; enabled: boolean; home_files: ManagedFile[]; variables: Variable[] };
export type LocalSettings = {
  inherit_personal: boolean; variables: Variable[]; exclude_files: string[]; exclude_variables: string[];
};
export type Settings = LocalSettings & {
  blocks_snapshots?: boolean; is_owner: boolean; personal_version: number; applied_personal_version: number;
  supported: boolean; can_manage: boolean; can_edit_files: boolean; can_edit_network: boolean;
  nic_enabled: boolean; version: number; enabled: boolean; home_files: ManagedFile[];
  outbound: Outbound; project_outbound: Outbound;
  outbound_policy_id?: string; project_outbound_policy_id?: string;
  applied_state: "offline" | "pending" | "applied" | "expired" | "failed";
};

export const disconnected: Outbound = { mode: "disabled", allow: [], deny: [] };
export const defaultOutbound: Outbound = { mode: "business", allow: [], deny: [] };
export function rules(policy: Outbound): Outbound {
  if (policy.mode === "disabled") return disconnected;
  return {
    mode: policy.mode, allow: policy.mode === "allowlist" ? policy.allow ?? [] : [],
    deny: policy.deny ?? [],
  };
}

function validTarget(rule: Rule) {
  const { protocol, target, port } = rule;
  if (protocol !== "icmp" && (!Number.isInteger(port) || !port || port < 1 || port > 65535)) return false;
  const [address, mask, extra] = target.split("/");
  if (extra !== undefined) return false;
  const labels = address.split(".");
  if (labels.length === 4 && labels.every(v => /^(0|[1-9]\d{0,2})$/.test(v) && Number(v) <= 255)) {
    const ip = labels.reduce((value, v) => value * 256 + Number(v), 0);
    if (mask === undefined) return ip !== 0 && (Number(labels[0]) < 224 || Number(labels[0]) > 239);
    if (!/^(?:0|[1-9]\d?)$/.test(mask)) return false;
    const prefix = Number(mask);
    return prefix <= 32 && ip % 2 ** (32 - prefix) === 0 && (prefix > 0 || ip === 0);
  }
  return protocol === "tcp" && mask === undefined && target.length <= 253 && labels.length >= 2 &&
    /[a-z]/i.test(labels.at(-1)!) && labels.every(v => /^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$/i.test(v));
}

export function invalidNetwork(policy: Outbound) {
  const { mode, allow, deny } = rules(policy);
  return (mode === "allowlist" && !allow.length) ||
    [allow, deny].some(list => list.length > 32 || list.some(rule => !validTarget(rule)) ||
      new Set(list.map(r => [r.protocol, r.target.toLowerCase(), r.port].join(":"))).size !== list.length);
}

export function fileInput(files: DraftFile[]) {
  return files.map(file => file.content === undefined
    ? { path: file.path, sha256: file.saved?.sha256 }
    : { path: file.path, content: file.content });
}
export function bytes(s: string) { return new TextEncoder().encode(s).length; }
export function fileSize(file: DraftFile) {
  return file.content === undefined ? file.saved?.size_bytes ?? 0 : bytes(file.content);
}
export function fileIssue(files: DraftFile[]) {
  const paths = files.map(f => f.path.toLowerCase());
  if (files.length > 8 || files.some(f => fileSize(f) > 16 * 1024) ||
    files.reduce((n, f) => n + fileSize(f), 0) > 64 * 1024) return "size";
  for (const { path, content } of files) {
    const parts = path.split("/");
    const lower = path.toLowerCase();
    if ((path !== ".gitconfig" && !/\.(?:ini|conf|cfg|toml|yaml|yml|json|properties|txt)$/.test(path)) || bytes(path) > 160 || parts.length > 4 || parts.some(p => !p || p === "." || p === ".." || !/^[a-zA-Z0-9._-]+$/.test(p)) ||
      /(^|\/)\.?(ssh|aws|gnupg|kube|docker|git|env|local|pki|config\/autostart|config\/systemd)(\/|$)|secret|credential|password|token|auth\.|keyring|netrc/i.test(path)) return "path";
    if (paths.filter(p => p === lower).length > 1 || paths.some(p => p.startsWith(lower + "/"))) return "duplicate";
    if (content === undefined) continue;
    if (!content.trim() || /[\0\ufffd]/.test(content) ||
      /^\s*#!|-----BEGIN [^-]*PRIVATE KEY|:\/\/[^/\s]*@|\b(bearer|basic)\s+\S+|!!python|!<tag:yaml.org,2002:python/im.test(content) ||
      /(?:password|passwd|token|secret|api[_-]?key|access[_-]?key|authorization|credentials?|client[_-]?cert|command|exec|script)["']?\s*[:=]/i.test(content)) return "content";
    if (path.endsWith(".json")) {
      try { JSON.parse(content); } catch { return "json"; }
    }
  }
}
