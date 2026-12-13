import { syncYoungSnapshot } from "@/static-loader/import-young";
import { staticImporterTest } from "../shared/static-importer-fixture";

staticImporterTest(
  "persists canonical Young organizations and replaces only the complete role's memberships",
  { tags: ["@Young/Service"] },
  async ({ importer, expect }) => {
    const seenAt = new Date("2030-01-01T00:00:00Z");
    const event = {
      youngId: "source-organizations",
      name: "Organization memberships",
      organizer: "旧组合",
      isActive: true,
      rawJson: "{}",
    };
    const names = ["01", "02"].map((sourceId) => ({
      sourceId,
      name: "同名组织",
      observedAt: seenAt,
      sha256: "a".repeat(64),
    }));
    await importer.$transaction((tx) =>
      syncYoungSnapshot(
        tx,
        [
          {
            ...event,
            organizationSources: {
              organizer: { ids: ["01", "02"], complete: true },
              sponsor: { ids: ["03"], complete: true },
            },
          },
        ],
        seenAt,
        names,
      ),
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

    await importer.$transaction((tx) =>
      syncYoungSnapshot(
        tx,
        [
          {
            ...event,
            organizationSources: {
              organizer: { ids: ["02"], complete: true },
              sponsor: { ids: [], complete: false },
            },
          },
        ],
        new Date("2030-01-02T00:00:00Z"),
        [
          {
            ...names[1],
            name: "更旧的名称",
            observedAt: new Date("2029-12-31T00:00:00Z"),
          },
        ],
      ),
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
    await importer.$transaction((tx) =>
      syncYoungSnapshot(
        tx,
        [
          {
            ...event,
            organizationSources: { organizer: { ids, complete: true } },
          },
        ],
        new Date("2030-01-03T00:00:00Z"),
      ),
    );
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
    await importer.$transaction((tx) =>
      syncYoungSnapshot(
        tx,
        [
          {
            ...event,
            organizationSources: {
              organizer: { ids: remaining, complete: true },
              sponsor: { ids: [], complete: false },
            },
          },
        ],
        new Date("2030-01-04T00:00:00Z"),
      ),
    );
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

    await importer.$transaction((tx) =>
      syncYoungSnapshot(
        tx,
        [
          {
            ...event,
            organizationSources: { organizer: { ids: [], complete: true } },
          },
        ],
        new Date("2030-01-05T00:00:00Z"),
      ),
    );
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
