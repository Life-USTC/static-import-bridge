import { profileTables } from "./catalog-profiles";
/** Static snapshot import orchestration (transaction boundaries stay here). */
import type { Prisma, PrismaClient } from "../generated/prisma-node/client";
import {
  buildAcademicPlan,
  sectionCoreGroup,
  sectionReferenceGroup,
} from "./academic-plan";
import {
  findOfficialCourseConflicts,
  upsertOfficialProfiles,
} from "./catalog-profiles";
import { loadRelatedCatalog, replaceRelatedCatalog } from "./catalog-related";
import { chunks, deleteMissingSnapshotRows } from "./database-writes";
import {
  upsertCourses,
  upsertExamBatches,
  upsertTeacherLessonTypes,
  upsertTeachers,
  upsertTeacherTitles,
} from "./import-courses";
import {
  changedImportGroups,
  previousSectionRevisionTracked,
} from "./import-groups";
import {
  upsertAdminClasses,
  upsertBuildings,
  upsertCampuses,
  upsertRooms,
  upsertRoomTypes,
} from "./import-infrastructure";
import { acquireStaticImportLock } from "./import-lock";
import {
  loadLookupTables,
  upsertDepartments,
  upsertSemesters,
} from "./import-lookups";
import {
  upsertExams,
  upsertScheduleGroups,
  upsertSections,
  writeExamRooms,
} from "./import-sections";
import {
  assertStaticImportStateAllowsSnapshot,
  recordStaticImportState,
  STATIC_IMPORT_TRANSFORM_REVISION,
} from "./import-state";
import type {
  ImportConfig,
  ImportRecordCounts,
  ImportReport,
} from "./import-types";
import { countStats, syncYoungSnapshot } from "./import-young";
import {
  writeAdminClassSections,
  writeSectionTeachers,
  writeTeacherAssignments,
} from "./relation-writes";
import { writeSchedules } from "./schedule-writes";
import {
  reconcileSectionPresence,
  type SectionPresenceStats,
} from "./section-lifecycle";
import { Snapshot } from "./snapshot";
import {
  parseSnapshotGeneratedAt,
  sameSnapshotTime,
  validateSnapshotCompleteness,
} from "./validation";
import { loadYoungObservations } from "./young-observations";
import { loadYoungOrganizationNames } from "./young-organizations";
import { loadYoungEvents, youngSnapshotSyncedAt } from "./young-plan";

export { upsertAdminClasses } from "./import-infrastructure";
export type {
  ImportConfig,
  ImportRecordCounts,
  ImportReport,
} from "./import-types";

export type AcademicReuse = {
  previous?: {
    academic?: string;
    profiles?: string;
    scope: string;
    reference: ReturnType<typeof buildAcademicPlan>["reference"];
  };
};

export async function runImport(
  prisma: PrismaClient,
  config: ImportConfig,
  reuse?: AcademicReuse,
): Promise<ImportReport> {
  const snapshot = new Snapshot(config.snapshotPath);
  try {
    return await importSnapshot(prisma, config, snapshot, reuse);
  } finally {
    snapshot.close();
  }
}

async function importSnapshot(
  prisma: PrismaClient,
  config: ImportConfig,
  snapshot: Snapshot,
  reuse?: AcademicReuse,
): Promise<ImportReport> {
  const metadata = snapshot.metadata();
  const schemaVersion = metadata.schema_version;
  if (schemaVersion !== "6") {
    throw new Error(
      `Unsupported snapshot schema version: ${schemaVersion ?? "unknown"}`,
    );
  }
  const snapshotGeneratedAt = parseSnapshotGeneratedAt(metadata.generated_at);
  if (
    config.manifestGeneratedAt &&
    !sameSnapshotTime(metadata.generated_at, config.manifestGeneratedAt)
  ) {
    throw new Error("SQLite generation differs from the published manifest");
  }
  const completeness = validateSnapshotCompleteness({
    metadata,
    semesterRows: snapshot.queryAll("catalog_teach_semester_list"),
    catalogLessonRows: snapshot.queryAll("catalog_teach_lesson_list_for_teach"),
    fetchRows: snapshot.queryAll("upstream_fetches"),
  });

  if (!config.dryRun) {
    const alreadyImported = await prisma.$transaction(
      async (tx) => {
        await acquireStaticImportLock(tx);
        return assertStaticImportStateAllowsSnapshot(tx, {
          observedAt: snapshotGeneratedAt,
          snapshotSha256: config.snapshotSha256,
          transformRevision: STATIC_IMPORT_TRANSFORM_REVISION,
        });
      },
      { maxWait: 60_000, timeout: 60_000 },
    );
    if (alreadyImported) {
      return {
        mode: "apply",
        outcome: "unchanged",
        snapshot: {
          sha256: config.snapshotSha256,
          schemaVersion,
          generatedAt: metadata.generated_at ?? null,
        },
        sourceAvailability: {
          unavailableCurriculumSemesterJwIds:
            completeness.unavailableCurriculumSemesterJwIds,
          unavailableExamSemesterJwIds:
            completeness.unavailableExamSemesterJwIds,
        },
        plannedRecordCounts: null,
        databaseRecordCounts: null,
        reconciliation: {
          sectionPresence: { status: "already-applied" },
        },
      };
    }
  }

  const scope = JSON.stringify([
    completeness.catalogMinSemester,
    completeness.examSemesterJwIds,
  ]);
  const previous = reuse?.previous;
  const profiles = reuse ? snapshot.fingerprint(profileTables) : undefined;
  let academic = previous
    ? snapshot.fingerprint(previous.reference.inputs)
    : undefined;
  const sameProfiles =
    profiles !== undefined && profiles === previous?.profiles;
  const canReuse =
    sameProfiles &&
    previous?.scope === scope &&
    academic !== undefined &&
    academic === previous.academic;
  let full = canReuse
    ? undefined
    : buildAcademicPlan(
        snapshot,
        completeness,
        sameProfiles ? previous?.reference.summary : undefined,
      );
  if (
    full &&
    reuse &&
    (!previous ||
      full.reference.inputs.join() !== previous.reference.inputs.join())
  ) {
    academic = snapshot.fingerprint(full.reference.inputs);
  }
  const reference = full?.reference ?? previous!.reference;
  const {
    semesters,
    departments,
    departmentPlaceholders,
    courses,
    catalogLookups,
    teacherTitles,
    teacherLessonTypes,
    examBatches,
    teachers,
    campuses,
    roomTypes,
    buildings,
    rooms,
    adminClasses,
    groupDigests,
    summary: { officialKeys, officialOnlyCourses },
  } = reference;
  const examSemesterJwIds = new Set(completeness.examSemesterJwIds);
  const relatedCatalog = loadRelatedCatalog(snapshot, metadata);
  const youngEvents = loadYoungEvents(snapshot);
  const youngSyncedAt = youngSnapshotSyncedAt(snapshot);
  const youngNames = youngSyncedAt ? loadYoungOrganizationNames(snapshot) : [];
  const youngObservations = youngSyncedAt ? loadYoungObservations(snapshot) : [];
  snapshot.clearCachedRows();
  Bun.gc(true);
  const plannedRecordCounts = {
    ...reference.counts,
    youngEvents: youngEvents?.length ?? 0,
  };
  const catalogStats: Pick<
    ImportReport["reconciliation"],
    "officialProfiles" | "officialRelationships"
  > = {};
  let sectionPresenceStats:
    SectionPresenceStats | { status: "already-applied" } = {
    status: "already-applied",
  };
  const observedAt = snapshotGeneratedAt;
  let unchanged = false;

  async function step<A extends unknown[], R>(
    fn: (...args: A) => Promise<R>,
    ...args: A
  ): Promise<R> {
    const start = Date.now();
    const result = await fn(...args);
    console.log(`${fn.name}: done in ${Date.now() - start}ms`);
    return result;
  }

  const runInTransaction = async (tx: Prisma.TransactionClient) => {
    await step(acquireStaticImportLock, tx);
    const alreadyImported = await step(
      assertStaticImportStateAllowsSnapshot,
      tx,
      {
        observedAt,
        snapshotSha256: config.snapshotSha256,
        transformRevision: STATIC_IMPORT_TRANSFORM_REVISION,
      },
    );
    if (alreadyImported && !config.dryRun) {
      unchanged = true;
      return null;
    }
    const changed = await changedImportGroups(tx, groupDigests);
    console.log(
      `Section reference data: ${changed.has(sectionReferenceGroup) ? "changed" : "unchanged"}`,
    );
    // Another worker or an older importer may have changed PostgreSQL since
    // this worker last applied this input. Rebuild under the transaction lock.
    if (
      (!full && changed.size) ||
      (changed.has("official-profiles") && !full?.history.officialProfiles)
    ) {
      full = buildAcademicPlan(snapshot, completeness);
    }
    if (!changed.size) full = undefined;
    const plan = full?.history;
    const sections = (plan?.sections ?? []).filter((row) =>
      changed.has(`semester:${row.semesterCode}`),
    );
    const sectionIds = new Set(sections.map((row) => row.jwId));
    const forSections = <T extends { sectionJwId: number }>(rows: T[]) =>
      rows.filter((row) => sectionIds.has(row.sectionJwId));
    const forLessons = <T extends { lessonJwId: number }>(rows: T[]) =>
      rows.filter((row) => sectionIds.has(row.lessonJwId));
    const scheduleGroups = forLessons(plan?.scheduleGroups ?? []);
    const sectionTeacherPairs = forSections(plan?.sectionTeacherPairs ?? []);
    const teacherAssignments = forSections(plan?.teacherAssignments ?? []);
    const adminClassSectionPairs = forSections(
      plan?.adminClassSectionPairs ?? [],
    );
    const exams = forSections(plan?.exams ?? []);
    if (plan) {
      // Only changed semesters need child records in the transaction. Counts
      // and digests already describe the complete source generation.
      plan.schedules.keepSections(sectionIds);
      plan.scheduleGroups.length = 0;
      plan.sectionTeacherPairs.length = 0;
      plan.teacherAssignments.length = 0;
      plan.adminClassSectionPairs.length = 0;
      plan.exams.length = 0;
    }

    console.log(
      `Import groups: ${changed.size} changed, ${groupDigests.size - changed.size} unchanged`,
    );
    const semesterMap = await step(upsertSemesters, tx, semesters);
    const scopedSemesterIds = completeness.sectionSemesterJwIds.map(
      (semesterJwId) => {
        const semesterId = semesterMap.get(semesterJwId);
        if (semesterId == null) {
          throw new Error(
            `Validated snapshot semester ${semesterJwId} did not resolve to a database row`,
          );
        }
        return semesterId;
      },
    );
    const departmentMap = await step(
      upsertDepartments,
      tx,
      departments,
      departmentPlaceholders,
    );
    const lookupMaps = await step(
      loadLookupTables,
      tx,
      catalogLookups,
      officialOnlyCourses,
    );
    const courseMap = await step(upsertCourses, tx, courses, lookupMaps);
    const blockedOfficialCourseIds = await findOfficialCourseConflicts(
      tx,
      officialKeys,
    );
    await upsertCourses(
      tx,
      officialOnlyCourses.filter(
        (course) => !blockedOfficialCourseIds.has(course.jwId),
      ),
      lookupMaps,
      "officialCatalog",
    );
    const teacherTitleMap = await step(upsertTeacherTitles, tx, teacherTitles);
    const teacherLessonTypeMap = await step(
      upsertTeacherLessonTypes,
      tx,
      teacherLessonTypes,
    );
    const examBatchMap = await step(upsertExamBatches, tx, examBatches);
    const teacherMap = await step(upsertTeachers, tx, teachers, departmentMap);
    const campusMap = await step(upsertCampuses, tx, campuses);
    const roomTypeMap = await step(upsertRoomTypes, tx, roomTypes);
    const buildingMap = await step(upsertBuildings, tx, buildings, campusMap);
    const roomMap = await step(
      upsertRooms,
      tx,
      rooms,
      buildingMap,
      roomTypeMap,
    );
    const adminClassMap = await step(upsertAdminClasses, tx, adminClasses);
    const examSectionDbIds: number[] = [];
    if (plan) plan.sections.length = 0;
    const sectionMap = await step(async function syncSections() {
      const ids = new Map<number, number>();
      // Wide section records contain several JSON columns. Convert, bind and
      // release one batch before creating the next batch's JSON strings.
      for (let offset = 0; offset < sections.length; offset += 500) {
        const batch = sections.slice(offset, offset + 500);
        const written = await upsertSections(
          tx,
          batch,
          semesterMap,
          departmentMap,
          courseMap,
          lookupMaps,
          campusMap,
          roomTypeMap,
        );
        for (const [jwId, id] of written) ids.set(jwId, id);
        for (const section of batch) {
          if (examSemesterJwIds.has(section.semesterCode))
            examSectionDbIds.push(written.get(section.jwId)!);
        }
        if (offset % 4000 === 3500) Bun.gc(true);
      }
      sections.length = 0;
      return ids;
    });
    if (
      plan?.officialProfiles &&
      (plan.officialProfiles.courses.length ||
        plan.officialProfiles.sections.length ||
        plan.officialProfiles.courseIdentityConflicts ||
        plan.officialProfiles.sectionIdentityConflicts) &&
      changed.has("official-profiles")
    ) {
      const profileStats = await step(
        upsertOfficialProfiles,
        tx,
        plan.officialProfiles,
        blockedOfficialCourseIds,
      );
      catalogStats.officialProfiles = profileStats;
    }
    if (plan?.officialProfiles) {
      plan.officialProfiles.courses.length = 0;
      plan.officialProfiles.sections.length = 0;
      // Release compressed profiles before allocating the teacher relations.
      Bun.gc(true);
    }
    const scheduleGroupMap = await step(
      upsertScheduleGroups,
      tx,
      scheduleGroups,
      sectionMap,
    );

    const sectionDbIds = Array.from(sectionMap.values());
    await step(
      writeSectionTeachers,
      tx,
      sectionMap,
      teacherMap,
      sectionTeacherPairs,
      sectionDbIds,
    );
    sectionTeacherPairs.length = 0;
    if (sectionDbIds.length) Bun.gc(true);
    await step(
      writeTeacherAssignments,
      tx,
      teacherAssignments,
      sectionMap,
      teacherMap,
      teacherLessonTypeMap,
      teacherTitleMap,
    );
    teacherAssignments.length = 0;
    await step(
      writeAdminClassSections,
      tx,
      adminClassSectionPairs,
      sectionMap,
      adminClassMap,
    );

    adminClassSectionPairs.length = 0;
    Bun.gc(true);

    await step(async function syncSchedules() {
      // The transaction holds the import lease. Each section belongs to a
      // single batch, so earlier inserts cannot match a later batch.
      const batchSize = 500;
      const startsEmpty =
        sectionMap.size > batchSize &&
        (await tx.schedule.findFirst({ select: { id: true } })) === null;
      for (const batch of chunks([...sectionMap], batchSize)) {
        await writeSchedules(
          tx,
          batch.flatMap(([id]) => plan!.schedules.takeRows(id)),
          sectionMap,
          scheduleGroupMap,
          roomMap,
          teacherMap,
          batch.map(([, id]) => id),
          startsEmpty,
        );
      }
    });
    const examMap = await step(
      upsertExams,
      tx,
      exams,
      sectionMap,
      examBatchMap,
    );
    await step(writeExamRooms, tx, exams, examMap);
    await step(async function reconcileRemovedSnapshotRows() {
      await deleteMissingSnapshotRows(
        tx,
        "scheduleGroup",
        sectionDbIds,
        scheduleGroups.map((group) => group.jwId),
      );
      await deleteMissingSnapshotRows(
        tx,
        "exam",
        examSectionDbIds,
        exams.map((exam) => exam.jwId),
      );
    });
    if (scheduleGroups.length || exams.length) {
      scheduleGroups.length = 0;
      exams.length = 0;
      Bun.gc(true);
    }
    if (
      relatedCatalog.rules ||
      relatedCatalog.directory ||
      relatedCatalog.programs
    ) {
      catalogStats.officialRelationships = await replaceRelatedCatalog(
        tx,
        relatedCatalog,
      );
    }
    const importedYoungSyncedAt =
      youngEvents == null
        ? undefined
        : await step(
            syncYoungSnapshot,
            tx,
            youngEvents,
            youngSyncedAt,
            youngNames,
            youngObservations,
          );
    const databaseRecordCounts = await step(countStats, tx);
    sectionPresenceStats = await step(reconcileSectionPresence, tx, {
      observedAt,
      scopedSemesterIds,
      seenSectionJwIds: completeness.sectionJwIds,
      snapshotSha256: config.snapshotSha256,
    });
    // Related-section counts and previews exclude retired sections. A change
    // in presence must advance the revision even for identical mapped rows.
    if (
      sectionPresenceStats.deactivatedCount > 0 ||
      sectionPresenceStats.reactivatedCount > 0
    ) {
      changed.add(sectionCoreGroup);
    }
    if (
      !changed.has(sectionCoreGroup) &&
      !(await previousSectionRevisionTracked(tx))
    ) {
      changed.add(sectionCoreGroup);
    }
    for (const [id, digest] of groupDigests) {
      if (!changed.has(id)) continue;
      await recordStaticImportState(tx, {
        id,
        observedAt,
        snapshotSha256: digest,
        transformRevision: STATIC_IMPORT_TRANSFORM_REVISION,
      });
    }
    await recordStaticImportState(tx, {
      id: "section-page-core-source",
      observedAt,
      snapshotSha256: config.snapshotSha256,
      transformRevision: STATIC_IMPORT_TRANSFORM_REVISION,
    });
    await step(recordStaticImportState, tx, {
      observedAt,
      youngSyncedAt: importedYoungSyncedAt,
      snapshotSha256: config.snapshotSha256,
      transformRevision: STATIC_IMPORT_TRANSFORM_REVISION,
    });

    if (config.dryRun) throw new Error("DRY_RUN: rolling back transaction");

    return databaseRecordCounts;
  };

  let databaseRecordCounts: ImportRecordCounts | null = null;
  try {
    databaseRecordCounts = await prisma.$transaction(runInTransaction, {
      maxWait: 60_000,
      timeout: 7_200_000,
    });
  } catch (error) {
    if (
      config.dryRun &&
      error instanceof Error &&
      error.message.startsWith("DRY_RUN")
    ) {
      console.log("dry run complete, transaction rolled back");
    } else {
      throw error;
    }
  }

  if (reuse && !unchanged && !config.dryRun) {
    reuse.previous = {
      academic,
      profiles,
      scope,
      reference,
    };
  }
  return {
    mode: config.dryRun ? "dry-run" : "apply",
    outcome: config.dryRun
      ? "rolled-back"
      : unchanged
        ? "unchanged"
        : "committed",
    snapshot: {
      sha256: config.snapshotSha256,
      schemaVersion,
      generatedAt: metadata.generated_at ?? null,
    },
    sourceAvailability: {
      unavailableCurriculumSemesterJwIds:
        completeness.unavailableCurriculumSemesterJwIds,
      unavailableExamSemesterJwIds: completeness.unavailableExamSemesterJwIds,
    },
    plannedRecordCounts,
    databaseRecordCounts,
    reconciliation: {
      sectionPresence: sectionPresenceStats,
      ...catalogStats,
    },
  };
}
