import { deepStrictEqual, rejects, strictEqual } from "node:assert";
import type { DatabaseSync } from "node:sqlite";
import { importPublication } from "../shared/bridge-publication";
import type { TestPrismaClient } from "../shared/prisma";
import { staticImporterTest as it } from "../shared/static-importer-fixture";

const semesterJwId = 401;
const sectionJwId = 101;
const courseJwId = 201;
const catalog = "catalog_teach_lesson_list_for_teach";
const originalTime = Date.parse("2026-09-01T00:00:00Z");
const service = { tags: ["@StaticImport/Service"] };

function publications(name: string, prisma: TestPrismaClient) {
  const changes: ((db: DatabaseSync) => void)[] = [];
  let generation = 0;
  let observedAt = new Date(originalTime);
  let snapshotSha256 = "";
  function change(sql: string, ...values: (string | number)[]) {
    const parameters = values.map((v) =>
      typeof v === "number" && Number.isInteger(v) ? BigInt(v) : v,
    );
    changes.push((db) => db.prepare(sql).run(...parameters));
  }

  async function apply() {
    observedAt = new Date(originalTime + ++generation * 1000);
    const report = await importPublication(name, observedAt, (db) => {
      for (const update of changes) update(db);
    });
    snapshotSha256 = report.snapshot.sha256;
    return report;
  }
  const section = () =>
    prisma.section.findUniqueOrThrow({
      where: { jwId: sectionJwId },
      include: { course: true },
    });
  async function storedRevision() {
    return prisma.staticImportState.findUnique({ where: { id: "global" } });
  }
  async function presenceFixture() {
    await apply();
    const current = await section();
    await prisma.section.update({
      where: { id: current.id },
      data: { retiredAt: new Date(originalTime - 1000) },
    });
    const missing = await prisma.section.create({
      data: {
        jwId: 102,
        code: `missing`,
        semesterId: current.semesterId,
        courseId: current.courseId,
      },
    });
    return { current, missing };
  }

  return {
    apply,
    change,
    section,
    storedRevision,
    presenceFixture,
    get observedAt() {
      return observedAt;
    },
    get snapshotSha256() {
      return snapshotSha256;
    },
  };
}

it(
  "course.official-profile-import",
  service,
  async ({ isolatedDatabase: { owner: prisma, name } }) => {
    const sourceSeries = publications(name, prisma);
    const { apply, change, section } = sourceSeries;
    await apply();
    const legacy = await section();
    const addedId = courseJwId + 1;
    const category = await prisma.courseCategory.create({
      data: { nameCn: "目录类别", nameEn: "Existing translation" },
    });
    change(
      "CREATE TABLE catalog_teach_course_infos (id INTEGER, code TEXT, payload_json TEXT)",
    );
    change(
      "CREATE TABLE catalog_teach_lesson_infos (id INTEGER, code TEXT, courseId INTEGER, semester_id INTEGER, payload_json TEXT)",
    );

    const courseProfile = {
      id: courseJwId,
      code: "FIXTURE-NEW",
      desc: { cn: "<p>简介</p>", en: null },
    };
    const added = {
      id: addedId,
      code: "ADDED",
      name: { cn: "目录课程" },
      courseCategory: category.nameCn,
    };
    for (const profile of [courseProfile, added]) {
      change(
        "INSERT INTO catalog_teach_course_infos VALUES (?, ?, ?)",
        profile.id,
        profile.code,
        JSON.stringify(profile),
      );
    }
    const sectionProfile = {
      id: sectionJwId,
      code: legacy.code,
      courseId: courseJwId,
      syllabus: [{ topic: "Topic" }],
    };
    const missing = {
      ...sectionProfile,
      id: sectionJwId + 1,
      code: "FIXTURE.03",
    };
    const wrongTerm = { ...missing, id: sectionJwId + 2, code: "WRONG-TERM" };
    const wrongCourse = {
      ...missing,
      id: sectionJwId + 3,
      code: "WRONG-COURSE",
      courseId: addedId,
    };
    const retiredAt = new Date(originalTime - 1000);
    const archived = await prisma.section.create({
      data: {
        jwId: sectionJwId + 4,
        code: legacy.code,
        courseId: legacy.courseId,
        semesterId: legacy.semesterId,
        retiredAt,
      },
    });
    await prisma.section.createMany({
      data: [
        {
          jwId: wrongTerm.id,
          code: wrongTerm.code,
          courseId: legacy.courseId,
        },
        {
          jwId: wrongCourse.id,
          code: wrongCourse.code,
          courseId: legacy.courseId,
          semesterId: legacy.semesterId,
        },
      ],
    });
    for (const profile of [sectionProfile, missing, wrongTerm, wrongCourse]) {
      change(
        "INSERT INTO catalog_teach_lesson_infos VALUES (?, ?, ?, ?, ?)",
        profile.id,
        profile.code,
        profile.courseId,
        semesterJwId,
        JSON.stringify(profile),
      );
    }

    const applied = await apply();
    strictEqual(applied.reconciliation.officialProfiles?.sectionMissing, 1);
    strictEqual(
      applied.reconciliation.officialProfiles?.sectionIdentityConflicts,
      2,
    );
    const current = await section();
    strictEqual(current.id, legacy.id);
    strictEqual(current.code, legacy.code);
    strictEqual(current.course.code, legacy.course.code);
    deepStrictEqual(current.course.officialProfile, courseProfile);
    deepStrictEqual(current.officialProfile, sectionProfile);
    deepStrictEqual(
      await prisma.section.findUniqueOrThrow({ where: { id: archived.id } }),
      archived,
    );

    const addedCourse = () =>
      prisma.course.findUniqueOrThrow({
        where: { jwId: addedId },
        include: { category: true },
      });
    const inserted = await addedCourse();
    strictEqual(inserted.nameCn, added.name.cn);
    strictEqual(inserted.officialCatalogOnly, true);
    deepStrictEqual(inserted.category, category);

    const renamed = { ...added, name: { cn: "目录更名" } };
    change(
      "UPDATE catalog_teach_course_infos SET payload_json = ? WHERE id = ?",
      JSON.stringify(renamed),
      addedId,
    );
    await apply();
    strictEqual((await addedCourse()).nameCn, renamed.name.cn);

    change(
      `UPDATE ${catalog}_course SET id = ?, code = ?, cn = ?`,
      addedId,
      "ARCHIVE",
      "学期课程",
    );
    await apply();
    const promoted = (await section()).course;
    strictEqual(promoted.id, inserted.id);
    strictEqual(promoted.nameCn, "学期课程");
    strictEqual(promoted.officialCatalogOnly, false);

    change("DROP TABLE catalog_teach_course_infos");
    change("DROP TABLE catalog_teach_lesson_infos");
    await apply();
    deepStrictEqual((await addedCourse()).officialProfile, renamed);
    deepStrictEqual((await section()).officialProfile, sectionProfile);
  },
);

it(
  "course.static-section-course-link",
  service,
  async ({ isolatedDatabase: { owner: prisma, name } }) => {
    const sourceSeries = publications(name, prisma);
    const { apply, change, section, storedRevision } = sourceSeries;
    await apply();
    strictEqual((await section()).course.jwId, courseJwId);
    change(`UPDATE ${catalog}_course SET id = ?`, courseJwId + 1);
    await apply();
    strictEqual((await section()).course.jwId, courseJwId + 1);
    const before = await storedRevision();
    change(`DELETE FROM ${catalog}_course`);
    await rejects(apply);
    deepStrictEqual(await storedRevision(), before);
    strictEqual((await section()).course.jwId, courseJwId + 1);
  },
);

it(
  "course.static-classification-unsupported",
  service,
  async ({ isolatedDatabase: { owner: prisma, name } }) => {
    const sourceSeries = publications(name, prisma);
    const { apply, change, section } = sourceSeries;
    change(`ALTER TABLE ${catalog}_courseCategory ADD COLUMN cn TEXT`);
    change(
      `INSERT INTO ${catalog}_courseCategory (parent_store_id, cn) VALUES (11, ?)`,
      `自然科学`,
    );
    await apply();
    strictEqual((await section()).course.classifyId, null);
    const classify = await prisma.courseClassify.create({
      data: { nameCn: `obsolete` },
    });
    await prisma.course.update({
      where: { jwId: courseJwId },
      data: { classifyId: classify.id },
    });
    await apply();
    strictEqual((await section()).course.classifyId, null);
  },
);

it(
  "section.source-import-atomicity",
  service,
  async ({ isolatedDatabase: { owner: prisma, name } }) => {
    const sourceSeries = publications(name, prisma);
    const { apply, change, section, storedRevision } = sourceSeries;
    change("UPDATE upstream_fetches SET ok = 0 WHERE source = ?", catalog);
    const emptyRevision = await storedRevision();
    await rejects(apply);
    strictEqual(
      await prisma.semester.count({ where: { jwId: semesterJwId } }),
      0,
    );
    strictEqual(await prisma.course.count({ where: { jwId: courseJwId } }), 0);
    strictEqual(
      await prisma.section.count({ where: { jwId: sectionJwId } }),
      0,
    );
    deepStrictEqual(await storedRevision(), emptyRevision);
    change("UPDATE upstream_fetches SET ok = 1 WHERE source = ?", catalog);
    await apply();
    const group = () =>
      prisma.staticImportState.findMany({
        where: { id: { notIn: ["global", "section-page-core-source"] } },
        orderBy: { id: "asc" },
      });
    const source = () =>
      prisma.staticImportState.findUniqueOrThrow({
        where: { id: "section-page-core-source" },
      });
    const firstGroups = await group();
    const firstAssignments = await prisma.teacherAssignment.findMany();
    await apply(); // Changed file timestamp, identical school data.
    deepStrictEqual(await group(), firstGroups);
    deepStrictEqual(
      await prisma.teacherAssignment.findMany(),
      firstAssignments,
    );
    const before = await storedRevision();
    const beforeSource = await source();
    strictEqual(beforeSource.snapshotSha256, before?.snapshotSha256);
    const current = await section();
    // A real PostgreSQL trigger fails the final revision write, after all
    // catalog writes and lifecycle auditing have run in the same transaction.
    await prisma.$executeRawUnsafe(
      `CREATE FUNCTION public.reject_static_contract() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW."snapshotSha256" <> OLD."snapshotSha256" THEN RAISE EXCEPTION 'static contract final write rejected'; END IF; RETURN NEW; END $$`,
    );
    await prisma.$executeRawUnsafe(
      `CREATE TRIGGER reject_static_contract BEFORE UPDATE ON public."StaticImportState" FOR EACH ROW EXECUTE FUNCTION public.reject_static_contract()`,
    );
    try {
      change(`UPDATE ${catalog}_course SET cn = 'Changed but rolled back'`);
      change(`UPDATE ${catalog} SET credits = 99`);
      await rejects(apply);
      deepStrictEqual(await storedRevision(), before);
      deepStrictEqual(await section(), current);
      deepStrictEqual(await source(), beforeSource);
      deepStrictEqual(await group(), firstGroups);
    } finally {
      await prisma.$executeRawUnsafe(
        `DROP TRIGGER reject_static_contract ON public."StaticImportState"`,
      );
      await prisma.$executeRawUnsafe(
        `DROP FUNCTION public.reject_static_contract()`,
      );
    }
    await apply();
    strictEqual((await section()).course.nameCn, "Changed but rolled back");
    strictEqual((await section()).credits, 99);
    const committed = await storedRevision();
    strictEqual(committed?.snapshotSha256, sourceSeries.snapshotSha256);
    strictEqual(
      committed?.snapshotGeneratedAt.toISOString(),
      sourceSeries.observedAt.toISOString(),
    );
    strictEqual(committed?.transformRevision, 11);
  },
);

it(
  "section.source-section-presence",
  service,
  async ({ isolatedDatabase: { owner: prisma, name } }) => {
    const sourceSeries = publications(name, prisma);
    const { apply, change, section, presenceFixture } = sourceSeries;
    const { current, missing } = await presenceFixture();
    await apply();
    strictEqual((await section()).retiredAt, null);
    strictEqual(
      (
        await prisma.section.findUniqueOrThrow({ where: { id: missing.id } })
      ).retiredAt?.toISOString(),
      sourceSeries.observedAt.toISOString(),
    );
    // The same upstream identity returns without replacing its database row.
    change(`UPDATE ${catalog} SET id = ?`, missing.jwId);
    await apply();
    strictEqual(
      (await prisma.section.findUniqueOrThrow({ where: { id: missing.id } }))
        .retiredAt,
      null,
    );
    strictEqual(
      (
        await prisma.section.findUniqueOrThrow({ where: { id: current.id } })
      ).retiredAt?.toISOString(),
      sourceSeries.observedAt.toISOString(),
    );
  },
);

it(
  "section.retirement-audit",
  service,
  async ({ isolatedDatabase: { owner: prisma, name } }) => {
    const sourceSeries = publications(name, prisma);
    const { apply, presenceFixture } = sourceSeries;
    const { current, missing } = await presenceFixture();
    await apply();
    const where = {
      targetType: "section",
      targetId: { in: [String(current.id), String(missing.id)] },
    };
    const rows = await prisma.auditLog.findMany({
      where,
      orderBy: { action: "asc" },
    });
    deepStrictEqual(
      rows
        .sort((a, b) => a.action.localeCompare(b.action))
        .map((row) => [row.action, row.targetId]),
      [
        ["section_reactivate", String(current.id)],
        ["section_retire", String(missing.id)],
      ],
    );
    for (const row of rows) {
      const metadata = row.metadata as Record<string, unknown>;
      strictEqual(metadata.snapshotSha256, sourceSeries.snapshotSha256);
      strictEqual(metadata.observedAt, sourceSeries.observedAt.toISOString());
    }
    await apply();
    strictEqual(await prisma.auditLog.count({ where }), 2);
  },
);

it(
  "section.retirement-report",
  service,
  async ({ isolatedDatabase: { owner: prisma, name } }) => {
    const sourceSeries = publications(name, prisma);
    const { apply, presenceFixture } = sourceSeries;
    await presenceFixture();
    const report = await apply();
    deepStrictEqual(report.reconciliation.sectionPresence, {
      status: "applied",
      scopeSemesterCount: 1,
      seenSectionCount: 1,
      missingSectionCount: 1,
      deactivatedCount: 1,
      reactivatedCount: 1,
      before: { active: 1, retired: 1, total: 2 },
      after: { active: 1, retired: 1, total: 2 },
    });
    strictEqual(report.outcome, "committed");
    strictEqual(report.snapshot.sha256, sourceSeries.snapshotSha256);
    const replay = await apply();
    deepStrictEqual(replay.reconciliation.sectionPresence, {
      status: "applied",
      scopeSemesterCount: 1,
      seenSectionCount: 1,
      missingSectionCount: 0,
      deactivatedCount: 0,
      reactivatedCount: 0,
      before: { active: 1, retired: 1, total: 2 },
      after: { active: 1, retired: 1, total: 2 },
    });
  },
);
