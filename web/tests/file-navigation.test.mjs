import assert from "node:assert/strict";
import {
  isAbsoluteFilePath,
  normalizePathForRoot,
  parseFileLocation,
  scrollElementIntoCenter,
  shouldRedirectToRelayNodes,
} from "../src/services/fileNavigation.ts";

const root = "/Volumes/Extention/Users/csdc/project/mindfs";
const external = "/Volumes/Extention/Users/csdc/.codex/backups/astra-skills-20260912-212006/REPORT.md";
assert.equal(normalizePathForRoot(external, root), external);
assert.equal(normalizePathForRoot(external), external);
assert.equal(normalizePathForRoot(root + "/README.md", root), "README.md");
assert.equal(normalizePathForRoot("docs/README.md", root), "docs/README.md");
assert.equal(normalizePathForRoot(root + "-other/README.md", root), root + "-other/README.md");
assert.equal(normalizePathForRoot("C:\\other\\REPORT.md", "C:\\project"), "C:/other/REPORT.md");
assert.equal(normalizePathForRoot("C:\\project\\README.md", "C:\\project"), "README.md");
assert.equal(normalizePathForRoot("/D:/mindfs/server/internal/kanban/plan.go", "D:\\mindfs"), "server/internal/kanban/plan.go");
assert.equal(normalizePathForRoot("d:/mindfs/web/package.json", "D:\\mindfs"), "web/package.json");
assert.equal(normalizePathForRoot("D:/mindfs/", "D:\\mindfs"), "");
assert.equal(normalizePathForRoot("D:/other/report.md", "D:\\mindfs"), "D:/other/report.md");

assert.equal(isAbsoluteFilePath("/etc/hosts"), true);
assert.equal(isAbsoluteFilePath("D:/mindfs/README.md"), true);
assert.equal(isAbsoluteFilePath("C:\\project\\README.md"), true);
assert.equal(isAbsoluteFilePath("web/src/App.tsx"), false);

assert.deepEqual(
  parseFileLocation("D:/mindfs/server/internal/kanban/orchestration_execution.go#L51-L113"),
  {
    path: "D:/mindfs/server/internal/kanban/orchestration_execution.go",
    targetLine: 51,
    targetColumn: undefined,
  },
);
assert.deepEqual(
  parseFileLocation("D:/mindfs/web/package.json#L37"),
  {
    path: "D:/mindfs/web/package.json",
    targetLine: 37,
    targetColumn: undefined,
  },
);
assert.deepEqual(
  parseFileLocation("web/src/App.tsx#L12C4-L20C8"),
  {
    path: "web/src/App.tsx",
    targetLine: 12,
    targetColumn: 4,
  },
);
assert.deepEqual(
  parseFileLocation("README.md:10:2"),
  {
    path: "README.md",
    targetLine: 10,
    targetColumn: 2,
  },
);
assert.deepEqual(
  parseFileLocation("README.md:10-20"),
  {
    path: "README.md",
    targetLine: 10,
    targetColumn: undefined,
  },
);
assert.deepEqual(
  parseFileLocation("D:/mindfs/README.md"),
  {
    path: "D:/mindfs/README.md",
  },
);
for (const status of [403, 404, 502, 503]) {
  assert.equal(await shouldRedirectToRelayNodes(status, "", async () => 200), false);
  assert.equal(await shouldRedirectToRelayNodes(status, "", async () => 503), false);
  assert.equal(await shouldRedirectToRelayNodes(status, "", async () => { throw new Error("offline"); }), false);
}
for (const status of [403, 404]) {
  for (const probeStatus of [403, 404]) {
    assert.equal(await shouldRedirectToRelayNodes(status, "", async () => probeStatus), true);
  }
}
for (const status of [502, 503]) {
  assert.equal(await shouldRedirectToRelayNodes(status, "", async () => { assert.fail("outage must not probe or redirect"); }), false);
}
for (const code of ["node_offline", "connector_unavailable"]) {
  assert.equal(await shouldRedirectToRelayNodes(503, code, async () => { assert.fail("outage must not probe or redirect"); }), false);
}
for (const code of ["node_not_found", "forbidden"]) {
  assert.equal(await shouldRedirectToRelayNodes(404, code, async () => { assert.fail("unnecessary probe"); }), true);
}
assert.equal(await shouldRedirectToRelayNodes(400, "", async () => { assert.fail("unnecessary probe"); }), false);

// scrollElementIntoCenter must return false while hidden (e.g. display: none -> height 0),
// and center the target element inside the scroll container once visible.
{
  const hiddenContainer = {
    scrollTop: 0,
    getBoundingClientRect: () => ({ top: 0, height: 0 }),
  };
  const hiddenTarget = {
    getBoundingClientRect: () => ({ top: 0, height: 0 }),
    scrollIntoView: () => { assert.fail("must not call scrollIntoView when container is hidden"); },
  };
  assert.equal(scrollElementIntoCenter(hiddenTarget, hiddenContainer), false);
  assert.equal(hiddenContainer.scrollTop, 0);

  let currentScrollTop = 100;
  const visibleContainer = {
    get scrollTop() { return currentScrollTop; },
    set scrollTop(value) { currentScrollTop = value; },
    getBoundingClientRect: () => ({ top: 80, height: 600 }),
  };
  // Target sits at absolute content offset 5020 relative to container viewport top when scrollTop=0:
  // visual top = 80 + 5020 - scrollTop.
  const visibleTarget = {
    getBoundingClientRect: () => ({ top: 80 + 5020 - currentScrollTop, height: 20 }),
    scrollIntoView: () => { assert.fail("should scroll container directly when available"); },
  };
  assert.equal(scrollElementIntoCenter(visibleTarget, visibleContainer), true);
  // Centered: container midpoint (80 + 300 = 380) should match target midpoint (top + 10) => scrollTop = 5020 - 290 = 4730.
  assert.equal(currentScrollTop, 4730);
  // Calling again must be idempotent.
  assert.equal(scrollElementIntoCenter(visibleTarget, visibleContainer), true);
  assert.equal(currentScrollTop, 4730);

  // Near-top target clamps scrollTop to 0.
  currentScrollTop = 50;
  const topTarget = {
    getBoundingClientRect: () => ({ top: 80 + 24 - currentScrollTop, height: 20 }),
    scrollIntoView: () => {},
  };
  assert.equal(scrollElementIntoCenter(topTarget, visibleContainer), true);
  assert.equal(currentScrollTop, 0);
}
