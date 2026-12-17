export const KIB = 1024;
export const MIB = 1024 * 1024;
export const GIB = 1024 * 1024 * 1024;
export const TIB = 1024 * GIB;

export const MAX_SANDBOX_ARTIFACT_BYTES = 10 * GIB;
export const DEFAULT_ARTIFACT_QUOTA_BYTES = 10 * GIB;
export const MAX_ARTIFACT_QUOTA_BYTES = 10 * TIB;
export const ARTIFACT_FALLBACK_MAX_BYTES = 8 * MIB;

function trimNumber(value: number, digits: number) {
  return value.toFixed(digits).replace(/\.?0+$/, "");
}

export function formatArtifactBytes(value: number) {
  if (!Number.isFinite(value) || value < 0) return "—";
  if (value >= TIB) return `${trimNumber(value / TIB, 2)} TiB`;
  if (value >= GIB) return `${trimNumber(value / GIB, 2)} GiB`;
  if (value >= MIB) return `${trimNumber(value / MIB, 2)} MiB`;
  if (value >= KIB) return `${trimNumber(value / KIB, 1)} KiB`;
  return `${Math.trunc(value)} B`;
}

export function parseArtifactQuota(value: string) {
  const raw = value.trim();
  if (!/^\d+$/.test(raw)) return null;
  const parsed = Number(raw);
  if (!Number.isSafeInteger(parsed) || parsed < 0 || parsed > MAX_ARTIFACT_QUOTA_BYTES) return null;
  return parsed;
}
