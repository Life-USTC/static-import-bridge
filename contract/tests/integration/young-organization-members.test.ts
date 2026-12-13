import { importActivities } from "../shared/bridge-publication";
import { staticImporterTest } from "../shared/static-importer-fixture";

staticImporterTest(
  "persists canonical Young organizations and replaces only the complete role's memberships",
  { tags: ["@Young/Service"] },
  async ({ importer, isolatedDatabase: { name }, expect }) => {
    const day = (offset: number) => new Date(Date.UTC(2026, 3, offset));
    const event = {
      id: "source-organizations",
      itemName: "Organization memberships",
      organizer_dictText: "旧组合",
    };
    const names = ["01", "02"].map((sourceId) => ({
      sourceId,
      name: "同名组织",
      observedAt: day(1),
    }));
    await importActivities(
      name,
      day(1),
      [{ ...event, organizer: ["01", "02"], sponsor: ["03"] }],
      day(1),
      names,
    );
    expect(
      await importer.youngOrganization.findMany({
        orderBy: { sourceId: "asc" },
        select: { sourceId: true, name: true },
      }),
    ).toEqual([
      { sourceId: "01", name: "同名组织" },
      { sourceId: "02", name: "同名组织" },
      { sourceId: "03", name: null },
    ]);

    await importActivities(
      name,
      day(2),
      [{ ...event, organizer: ["02"] }],
      day(2),
      [{ sourceId: "02", name: "更旧的名称", observedAt: day(0) }],
    );
    expect(
      await importer.youngEventOrganizationMember.findMany({
        orderBy: { role: "asc" },
        select: {
          role: true,
          organization: { select: { sourceId: true, name: true } },
        },
      }),
    ).toEqual([
      { role: "organizer", organization: { sourceId: "02", name: "同名组织" } },
      { role: "sponsor", organization: { sourceId: "03", name: null } },
    ]);
    // Cross two membership pages and preserve the unknown sponsor role.
    const ids = Array.from(
      { length: 2002 },
      (_, index) => "page-" + String(index).padStart(4, "0"),
    );
    await importActivities(name, day(3), [{ ...event, organizer: ids }]);
    expect(
      await importer.youngEventOrganizationMember.count({
        where: { role: "organizer" },
      }),
    ).toBe(ids.length);
    expect(
      await importer.youngEventOrganizationMember.count({
        where: { role: "sponsor" },
      }),
    ).toBe(1);

    // Drop the end of each page and keep its successor. A cursor based on
    // a deleted row could skip the remaining stale memberships.
    const remaining = [ids[0], ids[1000], ids[2000]];
    await importActivities(name, day(4), [{ ...event, organizer: remaining }]);
    expect(
      await importer.youngEventOrganizationMember.findMany({
        orderBy: [{ role: "asc" }, { organizationSourceId: "asc" }],
        select: { role: true, organizationSourceId: true },
      }),
    ).toEqual([
      ...remaining.map((organizationSourceId) => ({
        role: "organizer",
        organizationSourceId,
      })),
      { role: "sponsor", organizationSourceId: "03" },
    ]);

    await importActivities(name, day(5), [{ ...event, organizer: [] }]);
    expect(
      await importer.youngEventOrganizationMember.count({
        where: { role: "organizer" },
      }),
    ).toBe(0);
    expect(
      await importer.youngEventOrganizationMember.count({
        where: { role: "sponsor" },
      }),
    ).toBe(1);
  },
);
