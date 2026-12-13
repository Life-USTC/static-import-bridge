/** Static-import upserts for semesters, departments, and catalog lookup tables. */
import type { Prisma } from "../generated/prisma-node/client";
import type { loadCatalogLookups } from "./catalog-plan";
import { bulkUpsert, chunks } from "./database-writes";
import type {
  CourseBuild,
  DepartmentBuild,
  DepartmentPlaceholderRequest,
  SemesterBuild,
} from "./mappers";

export async function upsertSemesters(
  tx: Prisma.TransactionClient,
  builds: SemesterBuild[],
): Promise<Map<number, number>> {
  return bulkUpsert(
    tx,
    "Semester",
    "jwId",
    "int",
    ["nameCn", "code", "startDate", "endDate"],
    ["text", "text", "date", "date"],
    builds.map((build) => ({
      key: build.jwId,
      values: [build.nameCn, build.code, build.start, build.end],
    })),
  );
}

export async function upsertDepartments(
  tx: Prisma.TransactionClient,
  builds: DepartmentBuild[],
  placeholders: DepartmentPlaceholderRequest[],
): Promise<Map<string, number>> {
  const map = new Map<string, number>();
  for (const batch of chunks(builds, 500)) {
    const rows = await tx.department.findMany({
      where: { jwId: { in: batch.map((build) => build.jwId) } },
      select: {
        id: true,
        jwId: true,
        code: true,
        nameCn: true,
        nameEn: true,
        isCollege: true,
      },
    });
    const existing = new Map(rows.map((row) => [row.jwId, row]));
    const created = await tx.department.createManyAndReturn({
      data: batch
        .filter((build) => !existing.has(build.jwId))
        .map((build) => ({
          jwId: build.jwId,
          code: build.code,
          nameCn: build.nameCn,
          nameEn: build.nameEn,
          isCollege: build.isCollege,
        })),
      select: { id: true, jwId: true },
    });
    const newIds = new Map(created.map((row) => [row.jwId, row.id]));
    for (const build of batch) {
      const previous = existing.get(build.jwId);
      if (
        previous &&
        (previous.code !== build.code ||
          previous.nameCn !== build.nameCn ||
          (build.nameEn !== undefined && previous.nameEn !== build.nameEn) ||
          (build.isCollege !== undefined &&
            previous.isCollege !== build.isCollege))
      ) {
        await tx.department.update({
          where: { id: previous.id },
          data: {
            code: build.code,
            nameCn: build.nameCn,
            nameEn: build.nameEn,
            isCollege: build.isCollege,
          },
          select: { id: true },
        });
      }
      const id = previous?.id ?? newIds.get(build.jwId);
      if (id === undefined)
        throw new Error(`Department jwId ${build.jwId} was not returned`);
      map.set(build.code, id);
    }
  }

  for (const batch of chunks(placeholders, 500)) {
    const rows = await tx.department.findMany({
      where: { jwId: null, code: { in: batch.map((row) => row.code) } },
      select: { id: true, code: true },
      orderBy: { id: "asc" },
    });
    const byCode = new Map<string, number>();
    for (const row of rows)
      if (!byCode.has(row.code)) byCode.set(row.code, row.id);
    const missing = new Map(
      batch
        .filter((row) => !byCode.has(row.code))
        .map((row) => [row.code, row]),
    );
    const created = await tx.department.createManyAndReturn({
      data: [...missing.values()].map((row) => ({
        jwId: null,
        code: row.code,
        nameCn: row.nameCn,
        isCollege: false,
      })),
      select: { id: true, code: true },
    });
    for (const row of created) byCode.set(row.code, row.id);
    for (const row of batch) {
      const id = byCode.get(row.code);
      if (id === undefined)
        throw new Error(`Department code ${row.code} was not returned`);
      map.set(row.code, id);
    }
  }
  return map;
}

export type LookupMaps = {
  courseCategory: Map<string, number>;
  courseClassify: Map<string, number>;
  courseGradation: Map<string, number>;
  courseType: Map<string, number>;
  educationLevel: Map<string, number>;
  classType: Map<string, number>;
  examMode: Map<string, number>;
  teachLanguage: Map<string, number>;
};

type LookupName = { nameCn: string; nameEn?: string };

export async function loadLookupTables(
  tx: Prisma.TransactionClient,
  lookups: ReturnType<typeof loadCatalogLookups>,
  officialCourses: CourseBuild[],
): Promise<LookupMaps> {
  async function loadModel(
    table: Capitalize<keyof LookupMaps>,
    items: LookupName[],
    field?: "categoryName" | "classifyName" | "typeName",
  ) {
    const upsert = (names: LookupName[], ignoreConflicts = false) =>
      bulkUpsert(
        tx,
        table,
        "nameCn",
        "text",
        ["nameEn"],
        ["text"],
        names.map((item) => ({ key: item.nameCn, values: [item.nameEn] })),
        { ignoreConflicts },
      );
    const ids = await upsert(items);
    if (!field) return ids;
    const names = new Set(
      officialCourses.flatMap((course) => course[field] ?? []),
    );
    const missing = [...names].filter((name) => !ids.has(name));
    const added = await upsert(
      missing.map((nameCn) => ({ nameCn })),
      true,
    );
    return new Map([...ids, ...added]);
  }

  return {
    courseCategory: await loadModel(
      "CourseCategory",
      lookups.courseCategories,
      "categoryName",
    ),
    courseClassify: await loadModel(
      "CourseClassify",
      lookups.courseClassifies,
      "classifyName",
    ),
    courseGradation: await loadModel(
      "CourseGradation",
      lookups.courseGradations,
    ),
    courseType: await loadModel("CourseType", lookups.courseTypes, "typeName"),
    educationLevel: await loadModel("EducationLevel", lookups.educationLevels),
    classType: await loadModel("ClassType", lookups.classTypes),
    examMode: await loadModel("ExamMode", lookups.examModes),
    teachLanguage: await loadModel("TeachLanguage", lookups.teachLanguages),
  };
}
