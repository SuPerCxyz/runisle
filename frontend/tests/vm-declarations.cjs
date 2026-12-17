// Node 24 can execute this type-only TypeScript boundary without a DOM.
const { strict: assert } = require("node:assert");
const {
  compareVersions, matchDistribution, matchLanguage, correctDeclaredMetadata,
  detectedLanguages, normalizeToolName,
} = require("../src/lib/vm-declarations.ts");

assert.equal(normalizeToolName("python"), "python3");
assert.equal(normalizeToolName("NodeJS"), "node");
assert.equal(normalizeToolName("golang"), "go");
assert.equal(normalizeToolName("rust"), "rustc");

assert.equal(compareVersions("9", "9.8"), "partial");
assert.equal(compareVersions("3.9", "3.9.25"), "partial");
assert.equal(compareVersions("1.8.0", "1.8.0_392"), "partial");
assert.equal(compareVersions("9.8", "9.8"), "confirmed");
assert.equal(compareVersions("9", "90"), "conflict");
assert.equal(compareVersions("3.9", "3.12"), "conflict");

assert.deepEqual(matchDistribution("rocky", "9", { os: "linux", architecture: "amd64", distribution: "rocky", distribution_version: "9.8" }),
  { status: "partial", observed: "rocky 9.8" });
assert.deepEqual(matchDistribution("rocky", "9", { os: "linux", architecture: "amd64", distribution: "Rocky", distribution_version: "9.8" }),
  { status: "partial", observed: "Rocky 9.8" });
assert.equal(matchDistribution("rocky", "9", { os: "linux", architecture: "amd64", distribution: "almalinux", distribution_version: "9.8" }).status, "conflict");
assert.equal(matchDistribution("rocky", undefined, { os: "linux", architecture: "amd64", distribution: "rocky" }).status, "confirmed");
assert.equal(matchDistribution("rocky", "9", undefined).status, "unobserved");
assert.equal(matchDistribution("rocky", "9", { os: "linux", architecture: "amd64" }).status, "unobserved");

const tools = [
  { name: "python3", version: "3.9.25" },
  { name: "go", version: "1.24.2" },
  { name: "node", version: "22.0.0" },
];
assert.deepEqual(matchLanguage({ name: "python", version: "3.9" }, tools), { status: "partial", observed: "python3 3.9.25" });
assert.deepEqual(matchLanguage({ name: "python", version: "3.9.25" }, tools), { status: "confirmed", observed: "python3 3.9.25" });
assert.equal(matchLanguage({ name: "python3", version: "2.7" }, tools).status, "conflict");
assert.equal(matchLanguage({ name: "python3", version: "3.9" }, []).status, "unobserved");
assert.equal(matchLanguage({ name: "nodejs", version: "22.0.0" }, tools).status, "confirmed");
assert.equal(matchLanguage({ name: "python3", version: "3.9" }, [...tools, { name: "python3", version: "3.12.0" }]).status, "partial");
assert.equal(matchLanguage({ name: "python3", version: "3.9.25" }, [...tools, { name: "python3", version: "3.9" }]).status, "confirmed");

assert.deepEqual(detectedLanguages([
  { name: "python", version: "3.9.25" },
  { name: "python3", version: "3.9.25" },
  { name: "go", version: "1.24.2" },
  { name: "npm", version: "10.9.0" },
  { name: "pip3", version: "24.0" },
  { name: "cargo", version: "1.80.0" },
  { name: "gcc", version: "13.2.0" },
]), [{ name: "python3", version: "3.9.25" }, { name: "go", version: "1.24.2" }]);

const original = {
  description: "keep description",
  purpose: "keep purpose",
  tags: ["tag-a", "tag-b"],
  preferences: ["pref-a"],
  release_notes: "keep notes",
  declared_distribution: "rocky",
  declared_distribution_version: "9",
  declared_languages: [
    { name: "python", version: "3.9" },
    { name: "runisle-custom", version: "7" },
  ],
  platform: { os: "linux", architecture: "amd64", distribution: "rocky", distribution_version: "9.8" },
  measured_tools: [
    { name: "python3", version: "3.9.25", executable_path: "/usr/bin/python3", default_active: true },
    { name: "python3", version: "3.9.25", executable_path: "/usr/local/bin/python3", default_active: false },
    { name: "go", version: "1.24.2", executable_path: "/usr/bin/go", default_active: true },
    { name: "npm", version: "10.9.0", executable_path: "/usr/bin/npm", default_active: true },
    { name: "gcc", version: "13.2.0", executable_path: "/usr/bin/gcc", default_active: true },
  ],
};
const correction = correctDeclaredMetadata(original);
assert.equal(correction.changed, true);
assert.deepEqual(correction.distribution, { changed: false, before: "rocky", after: "rocky" });
assert.deepEqual(correction.distributionVersion, { changed: true, before: "9", after: "9.8" });
assert.deepEqual(correction.metadata.declared_languages, [
  { name: "runisle-custom", version: "7" },
  { name: "python3", version: "3.9.25" },
  { name: "go", version: "1.24.2" },
]);
assert.equal(correction.metadata.description, original.description);
assert.equal(correction.metadata.purpose, original.purpose);
assert.deepEqual(correction.metadata.tags, original.tags);
assert.deepEqual(correction.metadata.preferences, original.preferences);
assert.equal(correction.metadata.release_notes, original.release_notes);
assert.notEqual(correction.metadata.tags, original.tags);
assert.deepEqual(correction.metadata.tags, ["tag-a", "tag-b"]);
assert.ok(correction.languages.changes.some((change) =>
  change.kind === "replace" && change.before.name === "python" && change.after.name === "python3" &&
  change.before.version === "3.9" && change.after.version === "3.9.25"));
assert.ok(correction.languages.changes.some((change) =>
  change.kind === "add" && change.after.name === "go" && change.after.version === "1.24.2"));

const noVersion = correctDeclaredMetadata({
  ...original,
  declared_languages: [{ name: "python3", version: "3.9.25" }],
  platform: { os: "linux", architecture: "amd64", distribution: "rocky" },
  measured_tools: [{ name: "python3", version: "3.9.25" }],
});
assert.equal(noVersion.metadata.declared_distribution, "rocky");
assert.equal(noVersion.metadata.declared_distribution_version, "");
assert.equal(noVersion.distributionVersion.after, "");

const already = correctDeclaredMetadata({
  ...original,
  declared_distribution_version: "9.8",
  declared_languages: [
    { name: "runisle-custom", version: "7" },
    { name: "go", version: "1.24.2" },
    { name: "python3", version: "3.9.25" },
  ],
});
assert.equal(already.changed, false);
assert.equal(already.languages.changed, false);

const unobserved = correctDeclaredMetadata({
  ...original,
  platform: undefined,
  measured_tools: [
    { name: "npm", version: "10.9.0" },
    { name: "gcc", version: "13.2.0" },
  ],
});
assert.equal(unobserved.changed, false);
assert.deepEqual(unobserved.metadata.declared_languages, original.declared_languages);
assert.equal(unobserved.metadata.declared_distribution, "rocky");

const aliasCorrection = correctDeclaredMetadata({
  ...original,
  declared_languages: [{ name: "nodejs", version: "20.0.0" }, { name: "python3", version: "3.9.25" }],
  platform: { os: "linux", architecture: "amd64", distribution: "rocky", distribution_version: "9.8" },
  measured_tools: [
    { name: "node", version: "20.0.0" },
    { name: "python3", version: "3.9.25" },
    { name: "python3", version: "3.11.2" },
  ],
});
assert.deepEqual(aliasCorrection.metadata.declared_languages, [
  { name: "node", version: "20.0.0" },
  { name: "python3", version: "3.9.25" },
  { name: "python3", version: "3.11.2" },
]);
assert.equal(aliasCorrection.languages.changed, true);
assert.ok(aliasCorrection.languages.changes.some((change) =>
  change.kind === "replace" && change.before.name === "nodejs" && change.after.name === "node"));

console.log("PASS VM declared attribute matching, alias/partial versions and metadata auto-correction");