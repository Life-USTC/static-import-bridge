import type { DatabaseSync } from "node:sqlite";
import type { Prisma } from "../../src/generated/prisma-node/client";
import { importPublication } from "../shared/bridge-publication";
import { staticImporterTest as it } from "../shared/static-importer-fixture";

type StaticImportSnapshot = {
  metadata: Record<string, string>;
  tables: Record<string, Record<string, string | number | boolean | null>[]>;
};

function prepareSnapshot(input: StaticImportSnapshot, snapshot: DatabaseSync) {
  snapshot.exec("BEGIN");
  const tables = snapshot
    .prepare("SELECT name FROM sqlite_master WHERE type='table'")
    .all() as { name: string }[];
  const identifier = (value: string) => `"${value.replaceAll('"', '""')}"`;
  for (const { name } of tables)
    snapshot.exec(`DELETE FROM ${identifier(name)}`);
  const values: StaticImportSnapshot["tables"] = {
    ...input.tables,
    metadata: Object.entries(input.metadata).map(([key, value]) => ({
      key,
      value,
    })),
  };
  for (const [table, rows] of Object.entries(values)) {
    if (rows.length === 0) continue;
    const columns = [...new Set(rows.flatMap((row) => Object.keys(row)))];
    const insert = snapshot.prepare(
      `INSERT INTO ${identifier(table)} (${columns.map(identifier).join(", ")}) VALUES (${columns.map(() => "?").join(", ")})`,
    );
    for (const row of rows)
      insert.run(
        ...columns.map((column) => {
          const value = row[column];
          if (typeof value === "boolean") return value ? 1n : 0n;
          if (typeof value === "number" && Number.isInteger(value))
            return BigInt(value);
          return value ?? null;
        }),
      );
  }
  snapshot.exec("COMMIT");
}

function importSnapshot(database: string, input: StaticImportSnapshot) {
  return importPublication(
    database,
    new Date(input.metadata.generated_at),
    (db) => prepareSnapshot(input, db),
  );
}

it("section.empty-semester-retirement", {
  tags: ["@StaticImport/Service"],
}, async ({ isolatedDatabase: { owner: prisma, name }, expect }) => {
  const snapshot: StaticImportSnapshot = { metadata: {}, tables: {} };
  const { metadata, tables } = snapshot;
  const marker = 1_940_000_000;
  const observedAt = new Date("2026-09-25T00:00:00.000Z");
  // Outside coverage; legacy with no exams fetched; legacy fetched empty;
  // current exams fetched; catalog fetched empty.
  const semesterJwIds = [0, 1, 2, 3, 4].map((offset) => marker + offset);
  const importedSemesters = semesterJwIds.slice(1, 4);
  const courseJwId = marker + 10;
  const sectionJwIds = semesterJwIds.map((semester) => semester + 20);
  Object.assign(metadata, {
    schema_version: "6",
    generated_at: observedAt.toISOString(),
    catalog_lesson_min_semester_id: String(semesterJwIds[1]),
    catalog_exam_min_semester_id: String(semesterJwIds[3]),
    jw_schedule_chunk_size: "100",
  });
  tables.catalog_teach_semester_list = semesterJwIds.map((id) => ({
    id,
    code: String(id),
    nameZh: `[integration-test] semester ${id}`,
  }));
  tables.catalog_teach_lesson_list_for_teach = importedSemesters.map(
    (semester_id) => ({
      id: semester_id + 20,
      store_id: semester_id,
      semester_id,
      code: String(semester_id),
    }),
  );
  tables.catalog_teach_lesson_list_for_teach_course = importedSemesters.map(
    (parent_store_id) => ({
      parent_store_id,
      id: courseJwId,
      cn: "[integration-test] coverage",
      code: String(courseJwId),
    }),
  );
  tables.jw_ws_schedule_table_datum_result_lessonList = importedSemesters.map(
    (semester_id) => ({
      id: semester_id + 20,
      store_id: semester_id,
      semester_id,
    }),
  );
  tables.upstream_fetches = semesterJwIds.slice(1).flatMap((semester) => [
    {
      source: "catalog_teach_lesson_list_for_teach",
      context: `semester_id=${semester}`,
      ok: true,
    },
    ...(semester === semesterJwIds[4]
      ? []
      : [
          {
            source: "jw_ws_schedule_table_datum",
            context: `semester_id=${semester}&chunk_index=0`,
            ok: true,
          },
        ]),
    ...(semester === semesterJwIds[1]
      ? []
      : [
          {
            source: "catalog_teach_exam_list",
            context: `semester_id=${semester}`,
            ok: true,
          },
        ]),
  ]);
  const coveredExamJwId = marker + 33;
  tables.catalog_teach_exam_list = [
    {
      id: coveredExamJwId,
      store_id: 1,
      examTakeCount: 25,
      startTime: 900,
      endTime: 1100,
    },
  ];
  tables.catalog_teach_exam_list_lesson = [
    { parent_store_id: 1, id: sectionJwIds[3] },
  ];
  tables.catalog_teach_exam_list_examRooms = [
    { parent_store_id: 1, room: "new-room", count: 25 },
  ];

  const { sections, exams, omittedCoveredExam } = await prisma.$transaction(
    async (tx) => {
      const course = await tx.course.create({
        data: {
          jwId: courseJwId,
          code: String(courseJwId),
          nameCn: "[integration-test] coverage",
        },
      });
      const sections = [];
      const exams = [];
      for (const [index, semesterJwId] of semesterJwIds.entries()) {
        const semester = await tx.semester.create({
          data: {
            jwId: semesterJwId,
            code: String(semesterJwId),
            nameCn: "[integration-test] coverage",
          },
        });
        const section = await tx.section.create({
          data: {
            jwId: sectionJwIds[index],
            code: String(semesterJwId),
            courseId: course.id,
            semesterId: semester.id,
          },
        });
        sections.push(section);
        exams.push(
          await tx.exam.create({
            data: {
              jwId: marker + 30 + index,
              sectionId: section.id,
              examTakeCount: 1,
              examRooms: { create: { room: "old-room", count: 1 } },
            },
            include: { examRooms: true },
          }),
        );
      }
      const omittedCoveredExam = await tx.exam.create({
        data: {
          jwId: marker + 40,
          sectionId: sections[3].id,
          examRooms: { create: { room: "obsolete-room", count: 1 } },
        },
      });
      return { sections, exams, omittedCoveredExam };
    },
  );

  const failedFetch = {
    source: "catalog_teach_exam_list",
    context: `semester_id=${semesterJwIds[1]}`,
    ok: false,
  };
  tables.upstream_fetches.push(failedFetch);
  await expect(importSnapshot(name, snapshot)).rejects.toThrow();
  expect(
    await prisma.staticImportState.findUnique({ where: { id: "global" } }),
  ).toBeNull();
  expect(
    await prisma.exam.findUnique({ where: { id: exams[2].id } }),
  ).not.toBeNull();
  tables.upstream_fetches.pop();

  const report = await importSnapshot(name, snapshot);
  expect(report.outcome).toBe("committed");
  expect(report.reconciliation.sectionPresence).toMatchObject({
    scopeSemesterCount: 4,
    seenSectionCount: 3,
    deactivatedCount: 1,
  });
  for (const index of [0, 1]) {
    expect(
      await prisma.exam.findUnique({
        where: { id: exams[index].id },
        include: { examRooms: true },
      }),
    ).toEqual(exams[index]);
  }
  expect(
    await prisma.exam.findUnique({ where: { id: exams[2].id } }),
  ).toBeNull();
  expect(await prisma.examRoom.count({ where: { examId: exams[2].id } })).toBe(
    0,
  );
  expect(
    await prisma.exam.findUnique({ where: { id: omittedCoveredExam.id } }),
  ).toBeNull();
  expect(
    await prisma.examRoom.count({
      where: { examId: omittedCoveredExam.id },
    }),
  ).toBe(0);
  expect(
    await prisma.exam.findUnique({
      where: { id: exams[3].id },
      include: { examRooms: true },
    }),
  ).toMatchObject({
    jwId: BigInt(coveredExamJwId),
    examTakeCount: 25,
    startTime: 900,
    endTime: 1100,
    examRooms: [{ room: "new-room", count: 25 }],
  });
  expect(
    await prisma.section.findUnique({ where: { id: sections[4].id } }),
  ).toMatchObject({ retiredAt: observedAt });
  expect(
    await prisma.section.findUnique({ where: { id: sections[0].id } }),
  ).toMatchObject({ retiredAt: null });
  expect(await importSnapshot(name, snapshot)).toMatchObject({
    outcome: "unchanged",
  });
});

it("preserves unavailable curriculum and exams while importing available curriculum", {
  tags: ["@StaticImport/Service"],
}, async ({ isolatedDatabase: { owner: prisma, name }, expect }) => {
  const snapshot: StaticImportSnapshot = { metadata: {}, tables: {} };
  const { metadata, tables } = snapshot;
  const marker = 1_941_000_000;
  const unavailableSemester = marker;
  const availableSemester = marker + 1;
  Object.assign(metadata, {
    schema_version: "6",
    generated_at: "2026-09-25T00:00:00.000Z",
    catalog_lesson_min_semester_id: String(marker),
    catalog_exam_min_semester_id: String(marker),
    curriculum_unavailable_semester_ids: String(unavailableSemester),
    catalog_exam_unavailable_semester_ids: String(availableSemester),
    jw_schedule_chunk_size: "100",
  });
  tables.jw_room_types = [];
  tables.catalog_teach_semester_list = [
    unavailableSemester,
    availableSemester,
  ].map((id) => ({
    id,
    code: String(id),
    nameZh: `[integration-test] semester ${id}`,
  }));
  tables.catalog_teach_lesson_list_for_teach = [
    {
      id: marker + 21,
      store_id: 1,
      semester_id: availableSemester,
      code: "refreshed-section",
      period: 48,
    },
  ];
  tables.catalog_teach_lesson_list_for_teach_course = [
    {
      parent_store_id: 1,
      id: marker + 10,
      cn: "[integration-test] available curriculum",
      code: String(marker + 10),
    },
  ];
  tables.jw_ws_schedule_table_datum_result_lessonList = [
    {
      id: marker + 21,
      store_id: 1,
      semester_id: availableSemester,
    },
  ];
  tables.upstream_fetches = [
    {
      source: "catalog_teach_lesson_list_for_teach",
      context: `semester_id=${unavailableSemester}`,
      ok: false,
    },
    {
      source: "catalog_teach_lesson_list_for_teach",
      context: `semester_id=${availableSemester}`,
      ok: true,
    },
    {
      source: "jw_ws_schedule_table_datum",
      context: `semester_id=${availableSemester}&chunk_index=0`,
      ok: true,
    },
    {
      source: "catalog_teach_exam_list",
      context: `semester_id=${availableSemester}`,
      ok: false,
    },
  ];
  // Even residual cached exam rows cannot overwrite data when that source
  // is explicitly unavailable for this snapshot.
  tables.catalog_teach_exam_list = [0, 1].map((index) => ({
    id: marker + 30 + index,
    store_id: index + 1,
    examTakeCount: 999,
  }));
  tables.catalog_teach_exam_list_lesson = [0, 1].map((index) => ({
    parent_store_id: index + 1,
    id: marker + 20 + index,
  }));
  tables.catalog_teach_exam_list_examRooms = [0, 1].map((index) => ({
    parent_store_id: index + 1,
    room: "stale-source-room",
    count: 999,
  }));

  const { sections, include, before, preservedExam } =
    await prisma.$transaction(async (tx) => {
      const course = await tx.course.create({
        data: {
          jwId: marker + 10,
          code: String(marker + 10),
          nameCn: "[integration-test] original course",
        },
      });
      const sections = [];
      for (const [index, jwId] of [
        unavailableSemester,
        availableSemester,
      ].entries()) {
        const semester = await tx.semester.create({
          data: {
            jwId,
            code: String(jwId),
            nameCn: "[integration-test] source unavailable",
          },
        });
        sections.push(
          await tx.section.create({
            data: {
              jwId: marker + 20 + index,
              code: "original-section",
              period: 16,
              semesterId: semester.id,
              courseId: course.id,
              exams: {
                create: {
                  jwId: marker + 30 + index,
                  examTakeCount: 20,
                  examRooms: {
                    create: { room: "original-room", count: 20 },
                  },
                },
              },
            },
          }),
        );
      }
      const teacher = await tx.teacher.create({
        data: {
          jwId: marker + 40,
          personId: marker + 40,
          nameCn: "[integration-test] original teacher",
        },
      });
      await tx.section.update({
        where: { id: sections[0].id },
        data: {
          teachers: { connect: { id: teacher.id } },
          sectionTeachers: { create: { teacherId: teacher.id } },
          teacherAssignments: {
            create: { teacherId: teacher.id, period: 1.5 },
          },
        },
      });
      const group = await tx.scheduleGroup.create({
        data: {
          jwId: marker + 50,
          sectionId: sections[0].id,
          no: 1,
          limitCount: 30,
          stdCount: 20,
          actualPeriods: 16,
          isDefault: true,
        },
      });
      await tx.schedule.create({
        data: {
          sectionId: sections[0].id,
          scheduleGroupId: group.id,
          periods: 2,
          weekday: 1,
          startTime: 750,
          endTime: 925,
          weekIndex: 1,
          startUnit: 1,
          endUnit: 2,
          teacherParticipations: { create: { teacherId: teacher.id } },
        },
      });
      const include = {
        teachers: true,
        sectionTeachers: true,
        teacherAssignments: true,
        scheduleGroups: true,
        schedules: {
          include: {
            teacherParticipations: { include: { teacher: true } },
          },
        },
        exams: { include: { examRooms: true } },
      } satisfies Prisma.SectionInclude;
      const before = await tx.section.findUniqueOrThrow({
        where: { id: sections[0].id },
        include,
      });
      const preservedExam = await tx.exam.findUniqueOrThrow({
        where: { jwId: marker + 31 },
        include: { examRooms: true },
      });
      return { sections, include, before, preservedExam };
    });

  const report = await importSnapshot(name, snapshot);
  expect(report).toMatchObject({
    outcome: "committed",
    sourceAvailability: {
      unavailableCurriculumSemesterJwIds: [unavailableSemester],
      unavailableExamSemesterJwIds: [availableSemester],
    },
    plannedRecordCounts: { sections: 1, exams: 0 },
    reconciliation: {
      sectionPresence: {
        scopeSemesterCount: 1,
        seenSectionCount: 1,
        deactivatedCount: 0,
      },
    },
  });
  expect(
    await prisma.section.findUniqueOrThrow({
      where: { id: sections[0].id },
      include,
    }),
  ).toEqual(before);
  expect(
    await prisma.section.findUniqueOrThrow({
      where: { id: sections[1].id },
    }),
  ).toMatchObject({
    code: "refreshed-section",
    period: 48,
    retiredAt: null,
  });
  expect(
    await prisma.exam.findUniqueOrThrow({
      where: { jwId: marker + 31 },
      include: { examRooms: true },
    }),
  ).toEqual(preservedExam);
  expect(await importSnapshot(name, snapshot)).toMatchObject({
    outcome: "unchanged",
    sourceAvailability: report.sourceAvailability,
  });
});
