import type { Prisma } from "../generated/prisma-node/client";
import { chunks } from "./database-writes";
import { type ScheduleBuild, scheduleKey } from "./mappers";
import { requiredId } from "./required-id";

const SCHEDULE_COLUMNS = [
  "periods",
  "date",
  "weekday",
  "startTime",
  "endTime",
  "experiment",
  "customPlace",
  "lessonType",
  "weekIndex",
  "exerciseClass",
  "startUnit",
  "endUnit",
  "roomId",
  "sectionId",
  "scheduleGroupId",
] as const;

type ScheduleValues = Pick<
  Prisma.ScheduleUncheckedCreateInput,
  (typeof SCHEDULE_COLUMNS)[number]
>;
type ResolvedSchedule = ScheduleValues & {
  key: string;
  teacherParticipations: ScheduleBuild["teacherParticipations"];
};

export async function writeSchedules(
  tx: Prisma.TransactionClient,
  builds: ScheduleBuild[],
  sectionMap: Map<number, number>,
  scheduleGroupMap: Map<number, number>,
  roomMap: Map<number, number>,
  teacherMap: Map<number, number>,
  sectionDbIds: number[],
): Promise<void> {
  const scope = new Set(sectionDbIds);
  const resolved: ResolvedSchedule[] = [];
  for (const build of builds) {
    const sectionId = requiredId(
      sectionMap,
      build.lessonJwId,
      `Section jwId ${build.lessonJwId} for Schedule`,
    );
    if (!scope.has(sectionId)) continue;
    const scheduleGroupId = requiredId(
      scheduleGroupMap,
      build.scheduleGroupJwId,
      `ScheduleGroup jwId ${build.scheduleGroupJwId} for Section jwId ${build.lessonJwId}`,
    );
    const roomId =
      build.roomJwId == null
        ? undefined
        : requiredId(
            roomMap,
            build.roomJwId,
            `Room jwId ${build.roomJwId} for Section jwId ${build.lessonJwId}`,
          );
    resolved.push({
      periods: build.periods ?? 0,
      date: build.date,
      weekday: build.weekday,
      startTime: build.startTime,
      endTime: build.endTime,
      experiment: build.experiment,
      customPlace: build.customPlace,
      lessonType: build.lessonType,
      weekIndex: build.weekIndex,
      exerciseClass: build.exerciseClass,
      startUnit: build.startUnit,
      endUnit: build.endUnit,
      roomId,
      sectionId,
      scheduleGroupId,
      key: scheduleKey(
        {
          lessonId: sectionId,
          scheduleGroupId,
          date: build.dateStr,
          weekday: build.weekday,
          startTime: build.startTime,
          endTime: build.endTime,
          startUnit: build.startUnit,
          endUnit: build.endUnit,
          customPlace: build.customPlace,
          weekIndex: build.weekIndex,
        },
        roomId,
      ),
      teacherParticipations: build.teacherParticipations,
    });
  }

  const existingRows = await tx.schedule.findMany({
    where: { sectionId: { in: sectionDbIds } },
    orderBy: { id: "asc" },
  });

  const existingByKey = new Map<string, (typeof existingRows)[number]>();
  const staleIds: number[] = [];
  for (const row of existingRows) {
    const key = scheduleRowKey(row);
    if (existingByKey.has(key)) staleIds.push(row.id);
    else existingByKey.set(key, row);
  }

  const inserts: ResolvedSchedule[] = [];
  const retained = new Map<number, ResolvedSchedule>();
  for (const schedule of resolved) {
    const existing = existingByKey.get(schedule.key);
    if (!existing) {
      inserts.push(schedule);
      continue;
    }
    retained.set(existing.id, schedule);
    existingByKey.delete(schedule.key);
    if (!scheduleRowMatches(existing, schedule)) {
      await tx.schedule.update({
        where: { id: existing.id },
        data: scheduleData(schedule),
      });
    }
  }
  for (const { id } of existingByKey.values()) staleIds.push(id);
  for (const ids of chunks(staleIds, 1000)) {
    await tx.schedule.deleteMany({ where: { id: { in: ids } } });
  }

  for (const batch of chunks(inserts, 1000)) {
    const byValues = new Map<string, ResolvedSchedule[]>();
    for (const schedule of batch) {
      const key = storedValuesKey(schedule);
      const matches = byValues.get(key) ?? [];
      matches.push(schedule);
      byValues.set(key, matches);
    }
    const inserted = await tx.schedule.createManyAndReturn({
      data: batch.map(scheduleData),
    });
    if (inserted.length !== batch.length)
      throw new Error("Not all new schedules were returned");
    // Prisma does not guarantee output order. Correlate by persisted values,
    // including normalizing dates to the precision of PostgreSQL DATE.
    const teachers = inserted.flatMap((row) => {
      const schedule = byValues.get(storedValuesKey(row))?.pop();
      if (!schedule) throw new Error(`Unexpected inserted schedule ${row.id}`);
      return teacherRows(row.id, schedule, teacherMap);
    });
    await createTeachers(tx, teachers);
  }

  for (const ids of chunks([...retained.keys()], 1000)) {
    const current = await tx.scheduleTeacher.findMany({
      where: { scheduleId: { in: ids } },
    });
    const desired = new Map(
      ids
        .flatMap((id) => teacherRows(id, retained.get(id)!, teacherMap))
        .map((row) => [teacherKey(row), row]),
    );
    const stale: Prisma.ScheduleTeacherWhereInput[] = [];
    for (const row of current) {
      const key = teacherKey(row);
      const next = desired.get(key);
      const where = {
        scheduleId_teacherId: {
          scheduleId: row.scheduleId,
          teacherId: row.teacherId,
        },
      };
      if (!next) {
        stale.push(where.scheduleId_teacherId);
        continue;
      }
      desired.delete(key);
      if (
        row.periods !== next.periods ||
        row.exerciseClass !== next.exerciseClass
      ) {
        await tx.scheduleTeacher.update({
          where,
          data: {
            periods: next.periods,
            exerciseClass: next.exerciseClass,
          },
        });
      }
    }
    for (const pairs of chunks(stale, 250)) {
      await tx.scheduleTeacher.deleteMany({ where: { OR: pairs } });
    }
    await createTeachers(tx, [...desired.values()]);
  }
}

async function createTeachers(
  tx: Prisma.TransactionClient,
  rows: Prisma.ScheduleTeacherCreateManyInput[],
) {
  for (const data of chunks(rows, 1000))
    await tx.scheduleTeacher.createMany({ data });
}

function teacherRows(
  scheduleId: number,
  schedule: ResolvedSchedule,
  teachers: Map<number, number>,
) {
  return schedule.teacherParticipations.map((p) => ({
    scheduleId,
    teacherId: requiredId(
      teachers,
      p.teacherJwId,
      `Teacher jwId ${p.teacherJwId} for Schedule ${schedule.key}`,
    ),
    periods: p.periods ?? null,
    exerciseClass: p.exerciseClass ?? null,
  }));
}

function teacherKey(row: { scheduleId: number; teacherId: number }) {
  return `${row.scheduleId}:${row.teacherId}`;
}

function scheduleData(schedule: ResolvedSchedule) {
  const { key: _key, teacherParticipations: _teachers, ...data } = schedule;
  return {
    ...data,
    date: data.date ?? null,
    experiment: data.experiment ?? null,
    customPlace: data.customPlace ?? null,
    lessonType: data.lessonType ?? null,
    exerciseClass: data.exerciseClass ?? null,
    roomId: data.roomId ?? null,
  };
}

function storedValuesKey(row: ScheduleValues) {
  return JSON.stringify(
    SCHEDULE_COLUMNS.map((column) => {
      const value = row[column];
      return value instanceof Date
        ? value.toISOString().slice(0, 10)
        : (value ?? null);
    }),
  );
}

function scheduleRowKey(row: Prisma.ScheduleGetPayload<object>): string {
  return scheduleKey(
    {
      ...row,
      lessonId: row.sectionId,
      date: row.date == null ? undefined : formatLocalDate(row.date),
    },
    row.roomId ?? undefined,
  );
}

function scheduleRowMatches(
  row: Prisma.ScheduleGetPayload<object>,
  schedule: ResolvedSchedule,
): boolean {
  const normalize = (value: unknown) =>
    value instanceof Date ? value.getTime() : (value ?? null);
  return SCHEDULE_COLUMNS.every(
    (column) => normalize(row[column]) === normalize(schedule[column]),
  );
}

function formatLocalDate(date: Date): string {
  const year = date.getFullYear();
  const month = String(date.getMonth() + 1).padStart(2, "0");
  const day = String(date.getDate()).padStart(2, "0");
  return `${year}-${month}-${day}`;
}
