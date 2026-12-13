import {
  toYoungEventSummary,
  YOUNG_EVENT_SELECT,
} from "@/features/young/server/young-event-service";
import {
  importActivities,
  type SchoolActivity,
} from "../shared/bridge-publication";
import type { TestPrismaClient } from "../shared/prisma";
import { staticImporterTest as it } from "../shared/static-importer-fixture";

const first = new Date("2026-07-18T00:00:00Z");
const next = (step: number) => new Date(first.getTime() + step * 1000);

it("young-event.organizer-identity", { tags: ["@Young/Service"] }, async ({
  isolatedDatabase: { name, owner },
  expect,
}) => {
  const labels = [" Club   A ", "ＣＬＵＢ A", "Club B", "  "];
  await importActivities(
    name,
    first,
    labels.map((label, i) => ({
      id: String(i),
      organizer_dictText: label,
    })),
  );
  const rows = await owner.youngEvent.findMany({
    orderBy: { youngId: "asc" },
    select: { organizerId: true },
  });
  expect(rows[0].organizerId).toBeTruthy();
  expect(rows[1].organizerId).toBe(rows[0].organizerId);
  expect(rows[2].organizerId).not.toBe(rows[0].organizerId);
  expect(rows[3].organizerId).toBeNull();
  expect(
    await owner.youngOrganizer.findUnique({
      where: { id: rows[0].organizerId as string },
      select: { normalizedName: true },
    }),
  ).toEqual({ normalizedName: "club a" });
  await importActivities(name, next(1), [
    { id: "0", organizer_dictText: "CLUB A" },
  ]);
  expect(
    (await owner.youngEvent.findUniqueOrThrow({ where: { youngId: "0" } }))
      .organizerId,
  ).toBe(rows[0].organizerId);
});

it("young-event.snapshot-authoritative", { tags: ["@Young/Service"] }, async ({
  isolatedDatabase: { name, owner },
  expect,
}) => {
  const records = ["present", "missing"].map((id) => ({
    id,
    itemName: id,
    itemStatus_dictText: "Published",
    itemStatus: "26",
  }));
  const read = () => owner.youngEvent.findMany({ orderBy: { youngId: "asc" } });
  await importActivities(name, first, records);
  const before = await read();
  await importActivities(
    name,
    next(1),
    [{ id: "present", itemName: "partial update" }],
    null,
  );
  expect(await read()).toEqual(before);
  await importActivities(name, next(2), [records[0]]);
  expect(await read()).toMatchObject([
    {
      sourceMissing: true,
      lastSeenAt: first,
      status: "Published",
      activityStatusCode: "26",
      isActive: false,
    },
    { sourceMissing: false, lastSeenAt: next(2), isActive: true },
  ]);
  // Earlier imports could leave missing rows active.
  await owner.youngEvent.update({
    where: { youngId: "missing" },
    data: { isActive: true },
  });
  await importActivities(name, next(3), []);
  expect(
    await owner.youngEvent.count({
      where: { sourceMissing: true, isActive: false },
    }),
  ).toBe(2);
  await importActivities(name, next(4), [records[1]]);
  expect((await read())[0]).toMatchObject({
    id: before[0].id,
    sourceMissing: false,
    lastSeenAt: next(4),
    status: "Published",
    isActive: true,
  });
});

let generation = 0;
async function importSource(
  name: string,
  db: TestPrismaClient,
  input: SchoolActivity,
) {
  const youngId = crypto.randomUUID();
  await importActivities(name, next(++generation), [{ id: youngId, ...input }]);
  return toYoungEventSummary(
    await db.youngEvent.findUniqueOrThrow({
      where: { youngId },
      select: YOUNG_EVENT_SELECT,
    }),
  );
}

it("young-event.structured-participation", {
  tags: ["@Young/Service"],
}, async ({
  isolatedDatabase: { name, owner: db },
  protocolRuntime,
  expect,
}) => {
  await protocolRuntime.run(async () => {
    const event = await importSource(name, db, {
      itemCategory: "0",
      itemCategory_dictText: "Category label",
      module: "I",
      module_dictText: "智",
      form: 0,
      form_dictText: "Form label",
      activityLevel: "school",
      activityLevel_dictText: "Level label",
      businessDeptId: "dept-1",
      organizer: "a,b,a",
      organizer_dictText: "Display organizer",
      sponsor: "s1, s2",
      itemLable: "tag-2,tag-1,tag-2,",
      applyRange: 2,
      rangeDeptIds: "d1,d2,d1",
    });
    expect(event).toMatchObject({
      categoryCode: "0",
      category: "Category label",
      moduleCode: "I",
      module: "智",
      formCode: "0",
      form: "Form label",
      activityLevelCode: "school",
      activityLevel: "Level label",
      departmentId: "dept-1",
      organizer: "Display organizer",
      upstreamOrganizerIds: ["a", "b"],
      upstreamSponsorIds: ["s1", "s2"],
      tagIds: ["tag-2", "tag-1"],
      signupScopeCode: "2",
      signupDepartmentIds: ["d1", "d2"],
    });
    expect(event.organizerId).toBeTruthy();
    expect(event.upstreamOrganizerIds).not.toContain(event.organizerId);
  });
});

it("young-event.participation-flag-normalization", {
  tags: ["@Young/Service"],
}, async ({
  isolatedDatabase: { name, owner: db },
  protocolRuntime,
  expect,
}) => {
  await protocolRuntime.run(async () => {
    for (const [value, expected] of [
      [1, true],
      ["1", true],
      [0, false],
      ["0", false],
      [2, null],
      ["true", null],
      [null, null],
    ] as const) {
      const event = await importSource(name, db, {
        needSignInfo: value,
        onlineStatus: value,
      });
      expect(event.requiresSignupInfo).toBe(expected);
      expect(event.isOnline).toBe(expected);
      expect(event.tagIds).toEqual([]);
      expect(event.allowedAttachmentTypes).toEqual([]);
      expect(event.upstreamOrganizerIds).toEqual([]);
      expect(event.upstreamSponsorIds).toEqual([]);
      expect(event.signupDepartmentIds).toEqual([]);
    }
  });
});

it("young-event.participation-sponsor-normalization", {
  tags: ["@Young/Service"],
}, async ({
  isolatedDatabase: { name, owner: db },
  protocolRuntime,
  expect,
}) => {
  await protocolRuntime.run(async () => {
    for (const ewSponsor of [null, "", "暂无", " 无 "]) {
      const event = await importSource(name, db, {
        ewSponsor,
        attaType: "PDF,.docx,pdf, bad/type,,ZIP",
      });
      expect(event.externalSponsor).toBeNull();
      expect(event.allowedAttachmentTypes).toEqual(["pdf", "docx", "zip"]);
    }
    expect(
      (await importSource(name, db, { ewSponsor: " External sponsor " }))
        .externalSponsor,
    ).toBe("External sponsor");
  });
});
