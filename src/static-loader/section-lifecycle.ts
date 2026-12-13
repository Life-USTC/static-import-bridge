import type { Prisma } from "../generated/prisma-node/client";
import { acquireSectionLifecycleAdvisoryLocks } from "../lib/db/section-lifecycle-lock";
import { chunks } from "./database-writes";

type SectionPresenceTransaction = Pick<
  Prisma.TransactionClient,
  "$queryRawUnsafe"
> & {
  auditLog: Pick<Prisma.TransactionClient["auditLog"], "createMany">;
};

type SectionPresenceCounts = {
  active: number;
  retired: number;
  total: number;
};

export type SectionPresenceStats = {
  status: "applied";
  scopeSemesterCount: number;
  seenSectionCount: number;
  missingSectionCount: number;
  deactivatedCount: number;
  reactivatedCount: number;
  before: SectionPresenceCounts;
  after: SectionPresenceCounts;
};

type SectionPresenceInput = {
  observedAt: Date;
  scopedSemesterIds: readonly number[];
  seenSectionJwIds: readonly number[];
  snapshotSha256: string;
};

function uniqueSorted(values: readonly number[]) {
  return [...new Set(values)].sort((left, right) => left - right);
}

function lifecycleCounts(active: number, retired: number) {
  return { active, retired, total: active + retired };
}

export function emptySectionPresenceStats(): SectionPresenceStats {
  return {
    status: "applied",
    scopeSemesterCount: 0,
    seenSectionCount: 0,
    missingSectionCount: 0,
    deactivatedCount: 0,
    reactivatedCount: 0,
    before: lifecycleCounts(0, 0),
    after: lifecycleCounts(0, 0),
  };
}

export async function reconcileSectionPresence(
  tx: SectionPresenceTransaction,
  input: SectionPresenceInput,
): Promise<SectionPresenceStats> {
  const scopedSemesterIds = uniqueSorted(input.scopedSemesterIds);
  const seenSectionJwIds = uniqueSorted(input.seenSectionJwIds);
  if (scopedSemesterIds.length === 0) return emptySectionPresenceStats();
  if (seenSectionJwIds.length === 0) {
    throw new Error(
      "Refusing to deactivate Sections because the validated source set is empty",
    );
  }

  // A single bind per set avoids the parameter limit on large snapshots.
  const [scope] = await tx.$queryRawUnsafe<Array<{
    active: number;
    retired: number;
    candidates: number[] | null;
    reappearing: number[] | null;
  }>>(
    `SELECT count(*) FILTER (WHERE s."retiredAt" IS NULL)::int AS active,
            count(s."retiredAt")::int AS retired,
            array_agg(s.id ORDER BY s.id) FILTER (
              WHERE (s."retiredAt" IS NULL) <> (seen.id IS NOT NULL)
            ) AS candidates,
            array_agg(s.id) FILTER (
              WHERE s."retiredAt" IS NOT NULL AND seen.id IS NOT NULL
            ) AS reappearing
       FROM "Section" s
       LEFT JOIN unnest(string_to_array($2, ',')::int[]) seen(id) ON seen.id = s."jwId"
      WHERE s."semesterId" = ANY($1::int[])`,
    scopedSemesterIds, seenSectionJwIds.join(","),
  );
  const { active: activeBefore, retired: retiredBefore } = scope;
  const candidates = scope.candidates ?? [];
  for (const ids of chunks(candidates, 1000)) {
    await acquireSectionLifecycleAdvisoryLocks(tx, ids, "exclusive");
  }

  // Use a fresh statement snapshot after acquiring the subscription locks.
  const changed = candidates.length === 0 ? [] : await tx.$queryRawUnsafe<
    Array<{ id: number; jwId: number; retiredAt: Date | null }>
  >(
    `WITH previous AS MATERIALIZED (
       SELECT s.id, s."jwId", s."retiredAt"
         FROM "Section" s
        WHERE s.id = ANY($1::int[]) AND s."semesterId" = ANY($2::int[])
          AND (s."retiredAt" IS NULL) <> (s.id = ANY($3::int[]))
        FOR UPDATE
     )
     UPDATE "Section" s
        SET "retiredAt" = CASE WHEN p."retiredAt" IS NULL THEN $4::timestamp END
       FROM previous p WHERE s.id = p.id
     RETURNING p.id, p."jwId", p."retiredAt"`,
    candidates, scopedSemesterIds, scope.reappearing ?? [], input.observedAt,
  );
  const reactivatedSections = changed.filter(row => row.retiredAt !== null);
  const missingSections = changed.filter(row => row.retiredAt === null);

  const observedAt = input.observedAt.toISOString();
  const auditRows: Prisma.AuditLogCreateManyInput[] = [
    ...reactivatedSections.map((section) => ({
      action: "section_reactivate" as const,
      targetId: String(section.id),
      targetType: "section",
      metadata: {
        jwId: section.jwId,
        observedAt,
        previousRetiredAt: section.retiredAt?.toISOString() ?? null,
        snapshotSha256: input.snapshotSha256,
        source: "static-loader",
      },
    })),
    ...missingSections.map((section) => ({
      action: "section_retire" as const,
      targetId: String(section.id),
      targetType: "section",
      metadata: {
        jwId: section.jwId,
        observedAt,
        snapshotSha256: input.snapshotSha256,
        source: "static-loader",
      },
    })),
  ];
  for (const batch of chunks(auditRows, 1000)) {
    await tx.auditLog.createMany({ data: batch });
  }

  const reactivatedCount = reactivatedSections.length;
  const deactivatedCount = missingSections.length;
  return {
    status: "applied",
    scopeSemesterCount: scopedSemesterIds.length,
    seenSectionCount: seenSectionJwIds.length,
    missingSectionCount: missingSections.length,
    deactivatedCount,
    reactivatedCount,
    before: lifecycleCounts(activeBefore, retiredBefore),
    after: lifecycleCounts(
      activeBefore + reactivatedCount - deactivatedCount,
      retiredBefore - reactivatedCount + deactivatedCount,
    ),
  };
}
