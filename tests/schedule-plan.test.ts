import { expect, test } from "bun:test";
import { randomBytes } from "node:crypto";
import { mapSchedule } from "../src/static-loader/mappers";
import { SchedulePlan } from "../src/static-loader/schedule-plan";

test("packed sections survive oversized documents and release consumed rows", () => {
  const plan = new SchedulePlan();
  const row = mapSchedule({
    lessonId: 1,
    scheduleGroupId: 1,
    date: "2030-01-02",
    customPlace: "实验室" + randomBytes(400000).toString("base64"),
  });
  plan.addSection(1, new Map([["first", row]]));
  for (let id = 2; id <= 100; id++) {
    plan.addSection(
      id,
      new Map([["row", { ...row, lessonJwId: id, customPlace: "教室 " + id }]]),
    );
  }
  expect(plan.lines(1)).toEqual([JSON.stringify(row)]);
  expect(plan.takeRows(1)).toEqual([row]);
  expect(plan.takeRows(1)).toEqual([]);
  plan.keepSections(new Set([99, 100]));
  expect(plan.lines(2)).toEqual([]);
  expect(plan.takeRows(99)[0].customPlace).toBe("教室 99");
  expect(plan.count).toBe(100);
});
