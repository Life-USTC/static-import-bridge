import { expect, test } from "bun:test";
import type { Snapshot } from "../src/static-loader/snapshot";
import { loadYoungOrganizationNames } from "../src/static-loader/young-organizations";

const source = "young_referenced_organization_names";
const sha256 = "a".repeat(64);
const date = "2026-12-01T12:00:00.000+08:00";
const rows = [{ id: "001", title: "校内组织", fetch_id: 1 }];
const fetch = {
  id: 1,
  source,
  ok: 1,
  context: `observed_at=${date}&response_sha256=${sha256}`,
};

function fixture(receipt?: Record<string, unknown>): Snapshot {
  return {
    hasTable: (table: string) => table === source,
    queryAll: (table: string) =>
      table === source ? rows : receipt ? [receipt] : [],
  } as unknown as Snapshot;
}

test("reads an organization name with its own exact ID and fetch timestamp", () => {
  expect(loadYoungOrganizationNames(fixture(fetch))).toEqual([
    { sourceId: "001", name: "校内组织", observedAt: new Date(date), sha256 },
  ]);
});

test("rejects names with missing or mismatched provenance", () => {
  expect(() => loadYoungOrganizationNames(fixture())).toThrow(
    "Invalid Young organization name",
  );
  expect(() =>
    loadYoungOrganizationNames(fixture({ ...fetch, source: "other" })),
  ).toThrow("Invalid Young organization name");
});
