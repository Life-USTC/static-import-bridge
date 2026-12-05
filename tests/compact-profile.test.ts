import { expect, test } from "bun:test";
import { ProfileStore } from "../src/static-loader/compact-profile";
import { loadCatalogProfiles } from "../src/static-loader/catalog-profiles";

const store = new ProfileStore();

test("retained documents preserve text, property order and JSON serialization", () => {
  const payloadJson = JSON.stringify({ description: "课程详情 🧪\n".repeat(4096) });
  const original = { jwId: 1, code: "TEST", payloadJson, semesterJwId: 12 };
  const expected = JSON.stringify(original);
  const compact = store.retain(original);
  expect(compact.payloadJson).toBe(payloadJson);
  expect(compact.payloadJson).toBe(payloadJson);
  expect(JSON.stringify(compact)).toBe(expected);
  expect(JSON.stringify({ ...compact })).toBe(expected);
  expect(Object.getOwnPropertyDescriptor(compact, "payloadJson")?.get).toBeDefined();
  expect(JSON.stringify(store.retain(compact))).toBe(expected);
});

test("small documents remain ordinary string properties", () => {
  const profile = { payloadJson: "{}" };
  expect(store.retain(profile)).toBe(profile);
  expect(Object.getOwnPropertyDescriptor(profile, "payloadJson")?.value).toBe("{}");
});

test("compressed profiles still merge fallback fields without replacing primary text", () => {
  const description = "官方课程详情".repeat(4096);
  const tables = new Map([
    ["catalog_teach_course_infos", [{ id: 1, code: "C1", payload_json: JSON.stringify({ id: 1, code: "C1", name: { cn: "课程", en: "" }, description }) }]],
    ["jw_catalog_course_infos", [{ id: 1, code: "C1", payload_json: JSON.stringify({ id: 1, code: "C1", name: { cn: "fallback", en: "Course" }, description: "fallback", credits: 3 }) }]],
  ]);
  const profiles = loadCatalogProfiles({
    hasTable: (table) => tables.has(table),
    *iterateAll(table) { yield* tables.get(table) ?? []; },
  });
  expect(profiles.courseIdentityConflicts).toBe(0);
  expect(profiles.courses).toHaveLength(1);
  expect(JSON.parse(profiles.courses[0].payloadJson)).toEqual({
    id: 1, code: "C1", name: { cn: "课程", en: "Course" }, description, credits: 3,
  });
});
