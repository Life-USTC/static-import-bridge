/** Static-import young-event sync and post-import database counts. */

import {
  displayYoungOrganizerName,
  normalizeYoungOrganizerName,
} from "../features/young/server/young-organizer-normalization";
import type { Prisma } from "../generated/prisma-node/client";
import { bulkUpsert, chunks, type ColumnValue } from "./database-writes";
import type { ImportRecordCounts } from "./import-types";
import {
  syncYoungObservations,
  type YoungObservation,
} from "./young-observations";
import { syncYoungOrganizationSources } from "./young-organization-sources";
import { syncYoungOrganizations } from "./young-organizations";
import type { YoungEventBuild } from "./young-plan";

export const YOUNG_OBSERVATION_TRANSFORM_REVISION = 11;

/** Skip reused or older Young data even when another dataset advances the snapshot. */
export async function syncYoungSnapshot(
  tx: Prisma.TransactionClient,
  builds: YoungEventBuild[],
  syncedAt: Date | undefined,
  names: Parameters<typeof syncYoungOrganizations>[2] = [],
  observations: YoungObservation[] = [],
): Promise<Date | undefined> {
  if (!syncedAt) return undefined;
  const current = await tx.staticImportState.findUnique({
    where: { id: "global" },
    select: { youngSyncedAt: true, transformRevision: true },
  });
  if (current?.youngSyncedAt && syncedAt <= current.youngSyncedAt) {
    // Populate the new archive once when the current Young generation is reused.
    if (
      syncedAt.getTime() === current.youngSyncedAt.getTime() &&
      current.transformRevision < YOUNG_OBSERVATION_TRANSFORM_REVISION
    ) {
      await syncYoungObservations(tx, observations);
    }
    return undefined;
  }
  await syncYoungEvents(tx, builds, { observedAt: syncedAt, complete: true });
  const eventIds = await syncYoungOrganizationSources(tx, builds, {
    sourceObservedAt: syncedAt,
    complete: true,
  });
  await syncYoungOrganizations(tx, builds, names, eventIds, syncedAt);
  await syncYoungObservations(tx, observations);
  return syncedAt;
}

export type YoungEventSyncOptions = {
  /** Timestamp attached to rows observed by this static snapshot. */
  observedAt?: Date;
  /** Whether the snapshot is complete enough to reconcile absent rows. */
  complete?: boolean;
};

async function upsertYoungOrganizers(
  tx: Prisma.TransactionClient,
  builds: YoungEventBuild[],
): Promise<Map<string, string>> {
  const names = new Map<string, string>();
  for (const build of builds) {
    const normalizedName = normalizeYoungOrganizerName(build.organizer);
    if (normalizedName == null) continue;
    names.set(
      normalizedName,
      displayYoungOrganizerName(build.organizer as string),
    );
  }

  if (names.size === 0) return new Map();
  await tx.youngOrganizer.createMany({
    data: [...names].map(([normalizedName, name]) => ({
      name,
      normalizedName,
    })),
    skipDuplicates: true,
  });
  const rows = await tx.youngOrganizer.findMany({
    where: { normalizedName: { in: [...names.keys()] } },
    select: { id: true, normalizedName: true },
  });
  return new Map(rows.map((row) => [row.normalizedName, row.id]));
}

export async function syncYoungEvents(
  tx: Prisma.TransactionClient,
  builds: YoungEventBuild[],
  options: YoungEventSyncOptions = {},
): Promise<void> {
  const observedAt = options.observedAt ?? new Date();
  const organizerIds = await upsertYoungOrganizers(tx, builds);
  const columns = [
    "name",
    "category",
    "department",
    "organizer",
    "organizerId",
    "status",
    "activityStatusCode",
    "signupStatusCode",
    "requiresSignup",
    "location",
    "imageUrl",
    "hours",
    "capacity",
    "appliedCount",
    "startAt",
    "endAt",
    "applyStartAt",
    "applyEndAt",
    "isActive",
    "sourceMissing",
    "lastSeenAt",
    "rawJson",
    "description",
    "participationNotes",
    "activityLevel",
    "module",
    "form",
    "grades",
    "sponsor",
    "contactName",
    "contactTel",
    "duration",
    "serviceHour",
    "sumHours",
    "sumPersons",
    "partakeNum",
    "favCount",
    "limitNum",
    "createdAtUpstream",
    "auditedAt",
    "updatedAtUpstream",
    "places",
    "categoryCode",
    "moduleCode",
    "formCode",
    "activityLevelCode",
    "departmentId",
    "upstreamOrganizerIds",
    "upstreamSponsorIds",
    "tagIds",
    "signupScopeCode",
    "signupDepartmentIds",
    "requiresSignupInfo",
    "allowedAttachmentTypes",
    "isOnline",
    "onlineMeetingInfo",
    "externalSponsor",
  ];
  for (const batch of chunks(builds, 500)) {
    await bulkUpsert(
      tx,
      "YoungEvent",
      "youngId",
      "text",
      columns,
      [
        "text",
        "text",
        "text",
        "text",
        "text",
        "text",
        "text",
        "text",
        "boolean",
        "text",
        "text",
        "float8",
        "int",
        "int",
        "timestamp",
        "timestamp",
        "timestamp",
        "timestamp",
        "boolean",
        "boolean",
        "timestamp",
        "jsonb",
        "text",
        "text",
        "text",
        "text",
        "text",
        "text",
        "text",
        "text",
        "text",
        "float8",
        "float8",
        "float8",
        "int",
        "int",
        "int",
        "int",
        "timestamp",
        "timestamp",
        "timestamp",
        "jsonb",
        "text",
        "text",
        "text",
        "text",
        "text",
        "_text",
        "_text",
        "_text",
        "text",
        "_text",
        "boolean",
        "_text",
        "boolean",
        "text",
        "text",
      ],
      batch.map((build) => ({
        key: build.youngId,
        values: [
          build.name,
          build.category,
          build.department,
          build.organizer,
          normalizeYoungOrganizerName(build.organizer) == null
            ? null
            : (organizerIds.get(
                normalizeYoungOrganizerName(build.organizer) as string,
              ) ?? null),
          build.status,
          build.activityStatusCode,
          build.signupStatusCode,
          build.requiresSignup,
          build.location,
          build.imageUrl,
          build.hours,
          build.capacity,
          build.appliedCount,
          build.startAt,
          build.endAt,
          build.applyStartAt,
          build.applyEndAt,
          build.isActive,
          false,
          observedAt,
          build.rawJson,
          build.description,
          build.participationNotes,
          build.activityLevel,
          build.module,
          build.form,
          build.grades,
          build.sponsor,
          build.contactName,
          build.contactTel,
          build.duration,
          build.serviceHour,
          build.sumHours,
          build.sumPersons,
          build.partakeNum,
          build.favCount,
          build.limitNum,
          build.createdAtUpstream,
          build.auditedAt,
          build.updatedAtUpstream,
          build.places == null ? undefined : JSON.stringify(build.places),
          build.categoryCode,
          build.moduleCode,
          build.formCode,
          build.activityLevelCode,
          build.departmentId,
          build.upstreamOrganizerIds ?? [],
          build.upstreamSponsorIds ?? [],
          build.tagIds ?? [],
          build.signupScopeCode,
          build.signupDepartmentIds ?? [],
          build.requiresSignupInfo,
          build.allowedAttachmentTypes ?? [],
          build.isOnline,
          build.onlineMeetingInfo,
          build.externalSponsor,
        ] satisfies ColumnValue[],
      })),
    );
  }

  // A complete snapshot can retire signup membership without discarding the
  // last observed upstream status, detail, or subscriptions.
  if (!options.complete) return;
  await tx.youngEvent.updateMany({
    where: {
      OR: [{ sourceMissing: false }, { isActive: true }],
      ...(builds.length > 0
        ? { youngId: { notIn: builds.map((build) => build.youngId) } }
        : {}),
    },
    data: { sourceMissing: true, isActive: false },
  });
}

export async function countStats(
  prisma: Prisma.TransactionClient,
): Promise<ImportRecordCounts> {
  const semesters = await prisma.semester.count();
  const departments = await prisma.department.count();
  const courses = await prisma.course.count();
  const sections = await prisma.section.count();
  const teachers = await prisma.teacher.count();
  const scheduleGroups = await prisma.scheduleGroup.count();
  const schedules = await prisma.schedule.count();
  const exams = await prisma.exam.count();
  const rooms = await prisma.room.count();
  const buildings = await prisma.building.count();
  const campuses = await prisma.campus.count();
  const adminClasses = await prisma.adminClass.count();
  const youngEvents = await prisma.youngEvent.count();

  return {
    semesters,
    departments,
    courses,
    sections,
    teachers,
    scheduleGroups,
    schedules,
    exams,
    rooms,
    buildings,
    campuses,
    adminClasses,
    youngEvents,
  };
}
