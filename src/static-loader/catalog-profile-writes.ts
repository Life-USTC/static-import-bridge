import { Prisma } from "../generated/prisma-node/client";
import type { CatalogProfiles } from "./catalog-profiles";
import { chunks } from "./database-writes";

/** Aliases and codes owned by a different course cannot claim a new identity. */
export async function findOfficialCourseConflicts(
  tx: Prisma.TransactionClient,
  courses: Pick<CatalogProfiles["courses"][number], "jwId" | "code">[],
) {
  const conflicts = new Set<number>();
  for (const batch of chunks(courses, 500)) {
    const keys = batch.map(
      ({ jwId, code }) => Prisma.sql`(${jwId}::int, ${code}::text)`,
    );
    const rows = await tx.$queryRaw<{ jwId: number }[]>`
      SELECT p.id AS "jwId" FROM (VALUES ${Prisma.join(keys)}) AS p(id, code)
      WHERE EXISTS (SELECT FROM "CourseAlias" WHERE "jwId" = p.id)
         OR EXISTS (SELECT FROM "Course" WHERE code = p.code AND "jwId" <> p.id)
    `;
    for (const { jwId } of rows) conflicts.add(jwId);
  }
  return conflicts;
}

async function writeMatchedProfiles(
  tx: Prisma.TransactionClient,
  table: "Course" | "Section",
  candidates: Prisma.Sql,
) {
  const [counts] = await tx.$queryRaw<
    { matched: number; missing: number; conflicts: number }[]
  >`
    WITH candidates AS (${candidates}), updated AS (
      UPDATE ${Prisma.raw(`"${table}"`)} AS target SET "officialProfile" = c.payload
      FROM candidates c WHERE target.id = c.id AND NOT c.conflict
        AND target."officialProfile" IS DISTINCT FROM c.payload
    )
    SELECT count(id) FILTER (WHERE NOT conflict)::int AS matched,
           count(*) FILTER (WHERE id IS NULL AND NOT conflict)::int AS missing,
           count(*) FILTER (WHERE conflict)::int AS conflicts
    FROM candidates
  `;
  return counts;
}

export async function upsertOfficialProfiles(
  tx: Prisma.TransactionClient,
  profiles: CatalogProfiles,
  conflicts: ReadonlySet<number>,
) {
  const stats = {
    courses: 0,
    sections: 0,
    courseIdentityConflicts: profiles.courseIdentityConflicts + conflicts.size,
    courseMissing: 0,
    sectionIdentityConflicts: profiles.sectionIdentityConflicts,
    sectionMissing: 0,
  };
  let processed = 0;
  const courses = profiles.courses.filter(({ jwId }) => !conflicts.has(jwId));
  for (const batch of chunks(courses, 250)) {
    if (processed >= 2000) {
      Bun.gc(true);
      processed = 0;
    }
    processed += batch.length;
    // Each payload is already validated JSON. Send it once as a bound
    // recordset, without escaping every document into another JSON string.
    const input =
      "[" +
      batch
        .map(({ jwId, payloadJson }) => `[${jwId},${payloadJson}]`)
        .join(",") +
      "]";
    const counts = await writeMatchedProfiles(
      tx,
      "Course",
      Prisma.sql`
      SELECT c.id, p.row->1 AS payload, false AS conflict
      FROM jsonb_array_elements(${input}::jsonb) AS p(row)
      LEFT JOIN "Course" c ON c."jwId" = (p.row->>0)::int
    `,
    );
    stats.courses += counts.matched;
    stats.courseMissing += counts.missing;
  }
  // Class codes can be reused; attach profiles by school ID and verify their parents.
  for (const batch of chunks(profiles.sections, 250)) {
    if (processed >= 2000) {
      Bun.gc(true);
      processed = 0;
    }
    processed += batch.length;
    const input =
      "[" +
      batch
        .map(
          ({ jwId, courseJwId, semesterJwId, payloadJson }) =>
            `[${jwId},${courseJwId},${semesterJwId},${payloadJson}]`,
        )
        .join(",") +
      "]";
    const counts = await writeMatchedProfiles(
      tx,
      "Section",
      Prisma.sql`
      SELECT s.id, p.row->3 AS payload,
        (s.id IS NOT NULL AND (
          s."courseId" IS DISTINCT FROM c.id OR term.id IS NULL OR s."semesterId" IS DISTINCT FROM term.id
        )) AS conflict
      FROM jsonb_array_elements(${input}::jsonb) AS p(row)
      LEFT JOIN "Section" s ON s."jwId" = (p.row->>0)::int
      LEFT JOIN "Course" c ON c."jwId" = (p.row->>1)::int
      LEFT JOIN "Semester" term ON term."jwId" = (p.row->>2)::int
    `,
    );
    stats.sections += counts.matched;
    stats.sectionMissing += counts.missing;
    stats.sectionIdentityConflicts += counts.conflicts;
  }
  return stats;
}
