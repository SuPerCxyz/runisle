// Node 24 can execute this type-only TypeScript boundary without a DOM.
const { strict: assert } = require("node:assert");
const { sandboxTemplateOptions, publishedBaseVmImages } = require("../src/lib/sandbox-templates.ts");

const providers = [
  {
    template_revision_id: "go-git-v4-local", provider_kind: "e2b_runtime",
    runtime_instance_id: "go-git-v4-local", runtime_source_revision: "fixture",
    configured_runtime_version: "1", capabilities: {}, supported_idle_actions: ["stop"],
  },
  {
    template_revision_id: "native", provider_kind: "native_firecracker",
    runtime_instance_id: "host", runtime_source_revision: "fixture",
    configured_runtime_version: "1", capabilities: {}, supported_idle_actions: ["stop"],
  },
];
const image = (overrides) => ({
  template_revision_id: "vmimg_rocky", image_id: "rocky9", name: "rocky9", revision_number: 1,
  kind: "base", state: "published", is_current: true, runtime_instance_id: "rocky-local",
  ...overrides,
});
const images = [
  image({}),
  image({ template_revision_id: "vmimg_custom", name: "custom", revision_number: 2, kind: "custom" }),
  image({ template_revision_id: "vmimg_old", name: "old", revision_number: 1, is_current: false }),
  image({ template_revision_id: "vmimg_draft", name: "draft", revision_number: 1, state: "verified" }),
  image({ template_revision_id: "vmimg_noruntime", name: "no-runtime", revision_number: 1, runtime_instance_id: "" }),
  image({ template_revision_id: "native", name: "duplicate", revision_number: 1 }),
];

assert.deepEqual(publishedBaseVmImages(images).map((item) => item.template_revision_id), ["vmimg_rocky", "native"]);
const label = (item) => `${item.name} · v${item.revision_number}（Firecracker）`;
const options = sandboxTemplateOptions(providers, images, label);
assert.deepEqual(options.map((item) => [item.template_revision_id, item.label, item.provider_kind, item.source]), [
  ["go-git-v4-local", "go-git-v4-local", "e2b_runtime", "provider"],
  ["native", "native", "native_firecracker", "provider"],
  ["vmimg_rocky", "rocky9 · v1（Firecracker）", "native_firecracker", "vm-image"],
]);
const rocky = options.find((item) => item.template_revision_id === "vmimg_rocky");
assert.equal(rocky.runtime_instance_id, "rocky-local");
assert.deepEqual(rocky.supported_idle_actions, []);
console.log("PASS sandbox template filtering, provider labels, published VM merge, dedupe and native metadata");
