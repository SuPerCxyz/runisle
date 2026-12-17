// Node 24 can execute this type-only TypeScript boundary without a DOM.
const { strict: assert } = require("node:assert");
const { displayVm, vmMetadata } = require("../src/lib/vm-selection.ts");
const revision = "example-revision";
const legacy = {
  image_id: "example-series", template_revision_id: revision, state: "published",
  name: "Prior name", version: 12, actions: [], tags: ["old"],
  source: { missing_chunks: [1] }, declared_languages: [{ name: "python3", version: "3.8" }],
  measured_tools: [{ name: "python3", version: "3.12", executable_path: "/usr/bin/python3", default_active: true }],
};
const shared = {
  template_revision_id: revision, series_id: legacy.image_id, name: "Current name", tags: ["new"],
  declared_languages: [{ name: "python3", version: "3.11" }],
  measured_tools: [{ name: "python3", version: "3.12", default_active: true }],
  kernel_source: "reused", verification_state: "verified", candidate_eligible: true,
};
assert.equal(displayVm(legacy), legacy);
assert.equal(vmMetadata({ ...legacy, vm_metadata: { ...shared, series_id: "another" } }), undefined);
assert.equal(vmMetadata({ ...legacy, vm_metadata: { ...shared, template_revision_id: "another" } }), undefined);
assert.equal(vmMetadata({ image_id: "catalog-id", template_revision_id: revision, vm_metadata: shared }), shared);
const result = displayVm({ ...legacy, vm_metadata: shared });
assert.equal(result.name, shared.name);
assert.deepEqual(result.tags, shared.tags);
assert.deepEqual(result.declared_languages, shared.declared_languages);
assert.deepEqual(result.measured_tools, legacy.measured_tools);
assert.equal(result.actions, legacy.actions);
assert.equal(result.source, legacy.source);
assert.equal(result.version, legacy.version);
assert.equal(result.kernel_source, "reused");
const none = displayVm({ ...legacy, vm_metadata: { ...shared, measured_tools: [], candidate_eligible: false } });
assert.deepEqual(none.measured_tools, []);
const changed = displayVm({ ...legacy, vm_metadata: { ...shared, measured_tools: [{ name: "go", version: "1.24", default_active: true }] } });
assert.equal(changed.measured_tools[0].executable_path, "");

const desktop = { available: true, environments: ["gnome", "kde"], display_servers: ["x11", "wayland"] };
const sharedBrowsers = {
  supported: true,
  items: [
    { name: "chrome", source: "system", version: "126.0" },
    { name: "chromium", source: "playwright", version: "1.52.0", bundle_revision: "1169" },
    { name: "webkit", source: "playwright", version: "1.52.0", bundle_revision: "1169" },
  ],
};
const localBrowsers = {
  supported: true,
  items: [
    { name: "chrome", source: "system", version: "126.0", executable_path: "/usr/bin/google-chrome" },
    { name: "chromium", source: "playwright", version: "1.52.0", bundle_revision: "1170", executable_path: "/wrong/path" },
    { name: "chromium", source: "playwright", version: "1.52.0", bundle_revision: "1169", executable_path: "/ms-playwright/chromium/chrome" },
    { name: "webkit", source: "playwright", version: "1.51.0", bundle_revision: "1169", executable_path: "/wrong/webkit" },
  ],
};
const observed = displayVm({
  ...legacy,
  desktop: { available: false, environments: [], display_servers: [] },
  browsers: localBrowsers,
  vm_metadata: { ...shared, desktop, browsers: sharedBrowsers },
});
assert.deepEqual(observed.desktop, desktop);
assert.deepEqual(observed.browsers.items.map((item) => [item.name, item.executable_path]), [
  ["chrome", "/usr/bin/google-chrome"],
  ["chromium", "/ms-playwright/chromium/chrome"],
  ["webkit", undefined],
]);
const noObservations = displayVm({ ...legacy, vm_metadata: shared });
assert.equal(noObservations.desktop, undefined);
assert.equal(noObservations.browsers, undefined);
console.log("PASS VM catalog identity, shared selection, evidence, desktop/browser merge, management boundary and legacy fallback");
