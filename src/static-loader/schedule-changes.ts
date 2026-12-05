import { SchedulePlan } from "./schedule-plan";
import { buildAcademicPlan, sectionCoreGroup } from "./academic-plan";
import { importGroupDigest, semesterImportDigests } from "./import-groups";
import { loadScheduleData } from "./section-plan";
import type { History } from "./semester-history";
import { Snapshot } from "./snapshot";
import type { SnapshotCompleteness } from "./validation";

export const scheduleTable = "jw_ws_schedule_table_datum_result_scheduleList";

export function buildScheduleChanges(
  snapshot: Snapshot,
  completeness: SnapshotCompleteness,
  previousPath: string,
  reference: ReturnType<typeof buildAcademicPlan>["reference"],
  expectedScheduleDigest: string | undefined,
): ReturnType<typeof buildAcademicPlan> | undefined {
  const cached = reference.history;
  if (!cached || !expectedScheduleDigest) return;
  let old: Snapshot | undefined;
  try {
    old = new Snapshot(previousPath);
    if (old.fingerprint([scheduleTable]) !== expectedScheduleDigest) return;
  } catch {
    return;
  } finally {
    old?.close();
  }
  const lessons = snapshot.changedScheduleLessons(previousPath);
  if (!lessons) return;
  const changedTerms = new Set<number>();
  for (const lesson of lessons) {
    const term = cached.termsBySection.get(lesson);
    if (term !== undefined) changedTerms.add(term);
  }
  const plan: History = {
    sections: [],
    scheduleGroups: [],
    sectionTeacherPairs: [],
    teacherAssignments: [],
    adminClassSectionPairs: [],
    exams: [],
  };
  for (const term of changedTerms) {
    const rows = cached.read(term);
    for (const key of Object.keys(plan) as (keyof History)[]) {
      for (const row of rows[key]) (plan[key] as unknown[]).push(row);
    }
  }
  const schedules = changedTerms.size
    ? loadScheduleData(
        snapshot,
        new Set(plan.sections.map((s) => s.jwId)),
        [],
        [],
      ).schedules
    : new SchedulePlan();
  snapshot.clearCachedRows();
  Bun.gc(true);
  const groupDigests = new Map(reference.groupDigests);
  const updated = semesterImportDigests(
    plan.sections,
    new Set(completeness.examSemesterJwIds),
    schedules,
    [
      plan.scheduleGroups,
      plan.sectionTeacherPairs,
      plan.teacherAssignments,
      plan.adminClassSectionPairs,
      plan.exams,
    ],
  );
  for (const [key, digest] of updated) groupDigests.set(key, digest);
  groupDigests.delete(sectionCoreGroup);
  groupDigests.set(sectionCoreGroup, importGroupDigest([[...groupDigests]]));
  const previousCount = [...changedTerms].reduce(
    (count, term) => count + (reference.scheduleCounts.get(term) ?? 0),
    0,
  );
  const scheduleCounts = new Map(reference.scheduleCounts);
  for (const term of changedTerms) scheduleCounts.set(term, 0);
  for (const section of plan.sections)
    scheduleCounts.set(
      section.semesterCode,
      scheduleCounts.get(section.semesterCode)! +
        schedules.sectionCount(section.jwId),
    );
  return {
    reference: {
      ...reference,
      groupDigests,
      scheduleCounts,
      counts: {
        ...reference.counts,
        schedules: reference.counts.schedules - previousCount + schedules.count,
      },
    },
    history: { ...plan, schedules, officialProfiles: undefined },
    reusedSemesters: new Set(
      [...reference.scheduleCounts.keys()].filter(
        (term) => !changedTerms.has(term),
      ),
    ),
  };
}
