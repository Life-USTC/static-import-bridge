import { Prisma } from "../generated/prisma-node/client";
import { chunks, syncJoinPairs } from "./database-writes";
import type {
  AdminClassSectionPair,
  SectionTeacherPair,
  TeacherAssignmentBuild,
} from "./mappers";
import { requiredId } from "./required-id";

// Limit the temporary Prisma payload for new teacher links on a cold import.
const teacherInsertBatchSize = 128;

export async function writeSectionTeachers(
  tx: Prisma.TransactionClient,
  sectionMap: Map<number, number>,
  teacherMap: Map<number, number>,
  pairs: SectionTeacherPair[],
  sectionDbIds: number[],
): Promise<void> {
  const resolved = uniqueBy(
    pairs.map((pair) => ({
      sectionId: requiredId(
        sectionMap,
        pair.sectionJwId,
        `Section jwId ${pair.sectionJwId} for teacher relation`,
      ),
      teacherId: requiredId(
        teacherMap,
        pair.teacherJwId,
        `Teacher jwId ${pair.teacherJwId} for Section jwId ${pair.sectionJwId}`,
      ),
    })),
    (pair) => `${pair.sectionId}:${pair.teacherId}`,
  );

  await syncJoinPairs(
    tx,
    "_SectionTeachers",
    "A",
    sectionDbIds,
    resolved.map((pair) => ({ a: pair.sectionId, b: pair.teacherId })),
  );

  const desired = new Map(
    resolved.map((row) => [`${row.sectionId}:${row.teacherId}`, row]),
  );
  const retire: number[] = [];
  const reactivate: number[] = [];
  for (const ids of chunks(sectionDbIds, 1000)) {
    const existing = await tx.sectionTeacher.findMany({
      where: { sectionId: { in: ids } },
      select: { id: true, sectionId: true, teacherId: true, retiredAt: true },
    });
    for (const row of existing) {
      const active = desired.delete(`${row.sectionId}:${row.teacherId}`);
      if (active && row.retiredAt !== null) reactivate.push(row.id);
      if (!active && row.retiredAt === null) retire.push(row.id);
    }
  }
  const now = new Date();
  for (const ids of chunks(reactivate, 1000)) {
    await tx.sectionTeacher.updateMany({
      where: { id: { in: ids } },
      data: { retiredAt: null },
    });
  }
  for (const ids of chunks(retire, 1000)) {
    await tx.sectionTeacher.updateMany({
      where: { id: { in: ids } },
      data: { retiredAt: now },
    });
  }
  for (const data of chunks([...desired.values()], teacherInsertBatchSize)) {
    await tx.sectionTeacher.createMany({ data, skipDuplicates: true });
  }
}

export async function writeTeacherAssignments(
  tx: Prisma.TransactionClient,
  builds: TeacherAssignmentBuild[],
  sectionMap: Map<number, number>,
  teacherMap: Map<number, number>,
  teacherLessonTypeMap: Map<number, number>,
  teacherTitleMap: Map<number, number>,
): Promise<void> {
  const desired = new Map<string, Prisma.TeacherAssignmentCreateManyInput>();
  for (const build of builds) {
    const row = {
      teacherId: requiredId(
        teacherMap,
        build.teacherJwId,
        `Teacher jwId ${build.teacherJwId} for Section jwId ${build.sectionJwId}`,
      ),
      sectionId: requiredId(
        sectionMap,
        build.sectionJwId,
        `Section jwId ${build.sectionJwId} for TeacherAssignment`,
      ),
      role: build.role ?? null,
      period: build.period ?? null,
      weekIndices: build.weekIndices ?? Prisma.DbNull,
      weekIndicesMsg: build.weekIndicesMsg ?? null,
      teacherLessonTypeId:
        build.teacherLessonTypeId == null
          ? null
          : requiredId(
              teacherLessonTypeMap,
              build.teacherLessonTypeId,
              `TeacherLessonType jwId ${build.teacherLessonTypeId}`,
            ),
      teacherTitleId:
        build.teacherTitleJwId == null
          ? null
          : requiredId(
              teacherTitleMap,
              build.teacherTitleJwId,
              `TeacherTitle jwId ${build.teacherTitleJwId}`,
            ),
    };
    const key = `${row.sectionId}:${row.teacherId}`;
    if (!desired.has(key)) desired.set(key, row);
  }
  const removed: number[] = [];
  for (const ids of chunks([...sectionMap.values()], 1000)) {
    const existing = await tx.teacherAssignment.findMany({
      where: { sectionId: { in: ids } },
    });
    const updates = new Map<
      string,
      {
        data: Prisma.TeacherAssignmentUpdateManyMutationInput;
        ids: number[];
      }
    >();
    for (const previous of existing) {
      const key = `${previous.sectionId}:${previous.teacherId}`;
      const next = desired.get(key);
      if (!next) {
        removed.push(previous.id);
        continue;
      }
      desired.delete(key);
      const weeks =
        next.weekIndices === Prisma.DbNull ? null : next.weekIndices;
      if (
        previous.role !== next.role ||
        previous.period !== next.period ||
        previous.weekIndicesMsg !== next.weekIndicesMsg ||
        previous.teacherLessonTypeId !== next.teacherLessonTypeId ||
        previous.teacherTitleId !== next.teacherTitleId ||
        JSON.stringify(previous.weekIndices) !== JSON.stringify(weeks)
      ) {
        const data = {
          role: next.role,
          period: next.period,
          weekIndices: next.weekIndices,
          weekIndicesMsg: next.weekIndicesMsg,
          teacherLessonTypeId: next.teacherLessonTypeId,
          teacherTitleId: next.teacherTitleId,
        };
        const updateKey = JSON.stringify({ ...data, weekIndices: weeks });
        const group = updates.get(updateKey);
        if (group) group.ids.push(previous.id);
        else updates.set(updateKey, { data, ids: [previous.id] });
      }
    }
    for (const { data, ids: changedIds } of updates.values()) {
      for (const batch of chunks(changedIds, 1000)) {
        await tx.teacherAssignment.updateMany({
          where: { id: { in: batch } },
          data,
        });
      }
    }
  }
  for (const ids of chunks(removed, 1000)) {
    await tx.teacherAssignment.deleteMany({ where: { id: { in: ids } } });
  }
  for (const data of chunks([...desired.values()], teacherInsertBatchSize)) {
    await tx.teacherAssignment.createMany({ data });
  }
}

export async function writeAdminClassSections(
  tx: Prisma.TransactionClient,
  pairs: AdminClassSectionPair[],
  sectionMap: Map<number, number>,
  adminClassMap: Map<number, number>,
): Promise<void> {
  const resolved = pairs.map((pair) => ({
    a: requiredId(
      adminClassMap,
      pair.adminClassJwId,
      `AdminClass jwId ${pair.adminClassJwId}`,
    ),
    b: requiredId(
      sectionMap,
      pair.sectionJwId,
      `Section jwId ${pair.sectionJwId} for AdminClass jwId ${pair.adminClassJwId}`,
    ),
  }));
  const unique = uniqueBy(resolved, (pair) => `${pair.a}:${pair.b}`);
  await syncJoinPairs(
    tx,
    "_SectionAdminClasses",
    "B",
    Array.from(sectionMap.values()),
    unique,
  );
}

function uniqueBy<T>(values: readonly T[], key: (value: T) => string): T[] {
  const seen = new Set<string>();
  return values.filter((value) => {
    const id = key(value);
    if (seen.has(id)) return false;
    seen.add(id);
    return true;
  });
}
