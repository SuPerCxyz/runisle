// Node 24 can execute this type-only TypeScript boundary without a DOM.
const { strict: assert } = require("node:assert");
const { defaultOutbound, disconnected, rules, invalidNetwork } = require("../src/pages/settings/model.ts");

assert.deepEqual(defaultOutbound, { mode: "business", allow: [], deny: [] });
assert.deepEqual(disconnected, { mode: "disabled", allow: [], deny: [] });
assert.deepEqual(rules(defaultOutbound), { mode: "business", allow: [], deny: [] });
assert.deepEqual(rules(disconnected), disconnected);
assert.deepEqual(rules({
  mode: "business",
  allow: [{ protocol: "tcp", target: "203.0.113.10", port: 443 }],
  deny: [{ protocol: "tcp", target: "0.0.0.0/0", port: 25 }],
}), {
  mode: "business", allow: [],
  deny: [{ protocol: "tcp", target: "0.0.0.0/0", port: 25 }],
});

const valid = [
  { protocol: "tcp", target: "0.0.0.0/0", port: 443 },
  { protocol: "udp", target: "0.0.0.0/0", port: 53 },
  { protocol: "icmp", target: "0.0.0.0/0" },
  { protocol: "tcp", target: "10.0.0.0/8", port: 443 },
];
assert.equal(invalidNetwork({ mode: "allowlist", allow: [valid[0]], deny: [valid[1], valid[2]] }), false);
assert.equal(invalidNetwork({ mode: "allowlist", allow: [], deny: [] }), true);
assert.equal(invalidNetwork({ mode: "business", allow: [], deny: [valid[0]] }), false);
assert.equal(invalidNetwork({ mode: "business", allow: [], deny: [{ protocol: "tcp", target: "0.0.0.0/0" }] }), true);

for (const target of [
  "0.0.0.0/00", "0.0.0.0/33", "1.2.3.4/0", "10.0.0.1/8", "256.0.0.0/8",
  "0.0.0.0/", "/0", "0.0.0.0/-1", "0.0.0.0/1.2", "example.com/0",
]) {
  assert.equal(invalidNetwork({ mode: "allowlist", allow: [{ protocol: "tcp", target, port: 443 }], deny: [] }), true, target);
}
assert.equal(invalidNetwork({ mode: "allowlist", allow: [{ protocol: "tcp", target: "0.0.0.0/0" }], deny: [] }), true);
assert.equal(invalidNetwork({ mode: "allowlist", allow: [{ protocol: "icmp", target: "0.0.0.0/0", port: 1 }], deny: [] }), false);
assert.equal(invalidNetwork({ mode: "allowlist", allow: [{ protocol: "tcp", target: "example.com/0", port: 443 }], deny: [] }), true);
console.log("PASS default public outbound, explicit offline, 0.0.0.0/0 and invalid CIDR validation");
