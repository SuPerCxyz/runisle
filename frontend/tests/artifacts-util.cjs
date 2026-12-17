// Node 24 can execute these type-only TypeScript modules without a DOM.
const assert = require("node:assert/strict");
const crypto = require("node:crypto");
const { Sha256 } = require("../src/lib/sha256.ts");
const { formatArtifactBytes, parseArtifactQuota, DEFAULT_ARTIFACT_QUOTA_BYTES, MAX_ARTIFACT_QUOTA_BYTES } = require("../src/lib/artifacts.ts");

const inputs = [
  Buffer.alloc(0),
  Buffer.from("abc"),
  Buffer.alloc(55, 1),
  Buffer.alloc(56, 2),
  Buffer.alloc(64, 3),
  Buffer.alloc(65, 4),
  Buffer.from(Array.from({ length: 100000 }, (_, i) => (i * 17 + 3) % 256)),
];
for (const data of inputs) {
  const expected = crypto.createHash("sha256").update(data).digest("hex");
  for (const size of [1, 7, 63, 64, 65, 1000, 65536]) {
    const hash = new Sha256();
    for (let offset = 0; offset < data.length; offset += size) hash.update(data.subarray(offset, offset + size));
    assert.equal(hash.digestHex(), expected, `mismatch for ${data.length} bytes in ${size}-byte chunks`);
  }
}

assert.equal(formatArtifactBytes(0), "0 B");
assert.equal(formatArtifactBytes(44), "44 B");
assert.equal(formatArtifactBytes(8 * 1024 ** 2), "8 MiB");
assert.equal(formatArtifactBytes(2147483648), "2 GiB");
assert.equal(formatArtifactBytes(DEFAULT_ARTIFACT_QUOTA_BYTES), "10 GiB");
assert.equal(formatArtifactBytes(MAX_ARTIFACT_QUOTA_BYTES), "10 TiB");
assert.equal(parseArtifactQuota("0"), 0);
assert.equal(parseArtifactQuota(String(DEFAULT_ARTIFACT_QUOTA_BYTES)), DEFAULT_ARTIFACT_QUOTA_BYTES);
assert.equal(parseArtifactQuota(String(MAX_ARTIFACT_QUOTA_BYTES)), MAX_ARTIFACT_QUOTA_BYTES);
for (const invalid of ["", "-1", "1.5", "abc", String(MAX_ARTIFACT_QUOTA_BYTES + 1), "9007199254740992"]) {
  assert.equal(parseArtifactQuota(invalid), null, invalid);
}
console.log("PASS incremental SHA-256 vectors, byte formatting and quota parsing");
