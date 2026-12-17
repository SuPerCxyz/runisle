import type { Platform } from "./environments";
import type { ImageMetadata, Language } from "./vm-images";

export type MatchStatus = "confirmed" | "partial" | "conflict" | "unobserved";
export type MatchResult = { status: MatchStatus; observed?: string };
export type MeasuredToolEvidence = {
  name: string;
  version?: string;
  executable_path?: string;
  default_active?: boolean;
};

const aliases: Record<string, string> = {
  python: "python3",
  nodejs: "node",
  golang: "go",
  rust: "rustc",
};

// Aliases are only used for comparison and correction; display keeps original data.
export function normalizeToolName(name: string): string {
  const key = name.trim().toLowerCase();
  return aliases[key] ?? key;
}

export function compareVersions(declared: string, measured: string): Exclude<MatchStatus, "unobserved"> | undefined {
  const left = declared.trim();
  const right = measured.trim();
  if (!left || !right) return undefined;
  if (left === right) return "confirmed";
  // 9 -> 9.8, 3.9 -> 3.9.25, 1.8.0 -> 1.8.0_392: only a separator boundary counts.
  if (right.startsWith(left) && /^[._+-]/.test(right.slice(left.length))) return "partial";
  return "conflict";
}

export function matchDistribution(distribution?: string, version?: string, platform?: Platform): MatchResult {
  const declaredName = distribution?.trim() ?? "";
  const declaredVersion = version?.trim() ?? "";
  const observedName = platform?.distribution?.trim() ?? "";
  const observedVersion = platform?.distribution_version?.trim() ?? "";
  if (!declaredName || !observedName) return { status: "unobserved" };
  const observed = observedVersion ? `${observedName} ${observedVersion}` : observedName;
  if (declaredName.toLowerCase() !== observedName.toLowerCase()) return { status: "conflict", observed };
  if (!declaredVersion) return { status: "confirmed", observed };
  if (!observedVersion) return { status: "conflict", observed };
  return { status: compareVersions(declaredVersion, observedVersion) ?? "conflict", observed };
}

export function matchLanguage(language: Pick<Language, "name" | "version">, measuredTools?: MeasuredToolEvidence[]): MatchResult {
  const target = normalizeToolName(language.name);
  const observed = (measuredTools ?? []).filter((tool) =>
    normalizeToolName(tool.name) === target && !!tool.version?.trim());
  if (!observed.length) return { status: "unobserved" };
  const declaredVersion = language.version?.trim() ?? "";
  const label = (tool: MeasuredToolEvidence) => `${tool.name} ${tool.version!.trim()}`;
  if (!declaredVersion) {
    return { status: "conflict", observed: [...new Set(observed.map(label))].join(", ") };
  }
  const exact = observed.find((tool) => compareVersions(declaredVersion, tool.version!.trim()) === "confirmed");
  if (exact) return { status: "confirmed", observed: label(exact) };
  const partial = observed.find((tool) => compareVersions(declaredVersion, tool.version!.trim()) === "partial");
  if (partial) return { status: "partial", observed: label(partial) };
  return { status: "conflict", observed: [...new Set(observed.map(label))].join(", ") };
}

export const languageTools = ["python3", "go", "node", "php", "ruby", "java", "rustc", "dotnet", "perl"] as const;
const languageToolSet = new Set<string>(languageTools);

export function isLanguageTool(name: string): boolean {
  return languageToolSet.has(normalizeToolName(name));
}

export function detectedLanguages(measuredTools?: MeasuredToolEvidence[]): Language[] {
  const result: Language[] = [];
  const seen = new Set<string>();
  for (const tool of measuredTools ?? []) {
    const name = normalizeToolName(tool.name);
    if (!languageToolSet.has(name)) continue;
    const version = tool.version?.trim() ?? "";
    if (!version) continue;
    const key = name + "\u0000" + version;
    if (seen.has(key)) continue;
    seen.add(key);
    result.push({ name, version });
  }
  return result;
}

function sameLanguages(left: Language[], right: Language[]): boolean {
  const keys = (items: Language[]) => items.map((item) => item.name + "\u0000" + item.version).sort();
  const a = keys(left);
  const b = keys(right);
  return a.length === b.length && a.every((value, index) => value === b[index]);
}

export type LanguageChange =
  | { kind: "replace"; before: Language; after: Language }
  | { kind: "add"; after: Language }
  | { kind: "remove"; before: Language };

export function diffLanguages(removed: Language[], added: Language[]): LanguageChange[] {
  const remainingRemoved = [...removed];
  const remainingAdded: Language[] = [];
  for (const item of added) {
    const index = remainingRemoved.findIndex((old) => old.name === item.name && old.version === item.version);
    if (index >= 0) {
      remainingRemoved.splice(index, 1);
    } else {
      remainingAdded.push(item);
    }
  }
  const changes: LanguageChange[] = [];
  for (const item of remainingAdded) {
    const normalized = normalizeToolName(item.name);
    const index = remainingRemoved.findIndex((old) => normalizeToolName(old.name) === normalized);
    if (index >= 0) {
      const [before] = remainingRemoved.splice(index, 1);
      changes.push({ kind: "replace", before, after: item });
    } else {
      changes.push({ kind: "add", after: item });
    }
  }
  for (const before of remainingRemoved) changes.push({ kind: "remove", before });
  return changes;
}

export type DeclaredMetadataInput = ImageMetadata & {
  platform?: Platform;
  measured_tools?: MeasuredToolEvidence[];
};

export type DeclaredCorrection = {
  metadata: ImageMetadata;
  distribution: { changed: boolean; before: string; after: string };
  distributionVersion: { changed: boolean; before: string; after: string };
  languages: {
    changed: boolean;
    before: Language[];
    after: Language[];
    removed: Language[];
    added: Language[];
    changes: LanguageChange[];
  };
  changed: boolean;
};

// Correct only declared distribution/version/languages from observations. All
// other metadata attributes are copied through untouched.
export function correctDeclaredMetadata(image: DeclaredMetadataInput): DeclaredCorrection {
  const beforeDistribution = image.declared_distribution ?? "";
  const beforeVersion = image.declared_distribution_version ?? "";
  const beforeLanguages = (image.declared_languages ?? []).map((item) => ({ ...item }));

  const observedDistribution = image.platform?.distribution?.trim() ?? "";
  const afterDistribution = observedDistribution || beforeDistribution;
  const afterVersion = observedDistribution
    ? (image.platform?.distribution_version?.trim() ?? "")
    : beforeVersion;

  const measuredLanguages = detectedLanguages(image.measured_tools);
  const detectedNames = new Set(measuredLanguages.map((item) => normalizeToolName(item.name)));
  const retained = beforeLanguages.filter((item) => !detectedNames.has(normalizeToolName(item.name)));
  const afterLanguages = [...retained, ...measuredLanguages];
  const removed = beforeLanguages.filter((item) => detectedNames.has(normalizeToolName(item.name)));

  const metadata: ImageMetadata = {
    description: image.description,
    purpose: image.purpose,
    tags: [...image.tags],
    preferences: [...image.preferences],
    declared_distribution: afterDistribution,
    declared_distribution_version: afterVersion,
    declared_languages: afterLanguages,
    ...(image.release_notes !== undefined ? { release_notes: image.release_notes } : {}),
  };

  const distribution = {
    changed: beforeDistribution !== afterDistribution,
    before: beforeDistribution,
    after: afterDistribution,
  };
  const distributionVersion = {
    changed: beforeVersion !== afterVersion,
    before: beforeVersion,
    after: afterVersion,
  };
  const languages = {
    changed: !sameLanguages(beforeLanguages, afterLanguages),
    before: beforeLanguages,
    after: afterLanguages,
    removed,
    added: [...measuredLanguages],
    changes: diffLanguages(removed, measuredLanguages),
  };
  return {
    metadata,
    distribution,
    distributionVersion,
    languages,
    changed: distribution.changed || distributionVersion.changed || languages.changed,
  };
}
