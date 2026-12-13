import { expect, test } from "bun:test";
import { createHash } from "node:crypto";
import { importGroupDigest, profilesInJsonOrder } from "../src/static-loader/import-groups";
import { ProfileStore } from "../src/static-loader/compact-profile";

const store = new ProfileStore();

function previousDigest(collections: unknown[][]) {
  const hash = createHash("sha256");
  for (const rows of collections) {
    hash.update("[");
    for (const row of rows.map((row) => JSON.stringify(row)).sort())
      hash.update(row).update("\n");
    hash.update("]");
  }
  return hash.digest("hex");
}

test("bounded sorting preserves existing digests including long prefix ties", () => {
  const prefix = "x".repeat(300);
  const collections = [
    [null, false, 12, 2, {}, [], "", "🧪", "\uffff", "\ud800"],
    [prefix + "z", prefix, prefix + "a", prefix + "a", prefix + "🧪", prefix + "\uffff"],
    [store.retain({ jwId: 2, payloadJson: "课程".repeat(5000) }),
      store.retain({ jwId: 1, payloadJson: "中文".repeat(5000) })],
    [],
  ];
  expect(importGroupDigest(collections)).toBe(previousDigest(collections));
  expect(importGroupDigest(collections.map((rows) => [...rows].reverse())))
    .toBe(previousDigest(collections));
});

test("official profiles retain the existing digest across ID prefix boundaries", () => {
  const profiles = [100, 11, 2, 1, 10].map(jwId =>
    store.retain({ jwId, code: String(jwId), payloadJson: "课程".repeat(5000) }));
  expect(importGroupDigest([profilesInJsonOrder(profiles)])).toBe(previousDigest([profiles]));
});
