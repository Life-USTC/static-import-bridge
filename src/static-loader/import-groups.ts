import { createHash } from "node:crypto";
import type { SchedulePlan } from "./schedule-plan";
import type { Prisma } from "../generated/prisma-node/client";
import { STATIC_IMPORT_TRANSFORM_REVISION } from "./import-state";

// Both official profile mappers serialize jwId first, and the merge guarantees
// unique positive IDs. The comma also orders prefix IDs (1 before 10).
export function profilesInJsonOrder<T extends { jwId: number }>(profiles: readonly T[]) {
  const ordered = profiles.map(profile => ({ key: String(profile.jwId) + ",", profile }));
  ordered.sort((a, b) => a.key < b.key ? -1 : a.key > b.key ? 1 : 0);
  return { orderedProfiles: ordered.map(entry => entry.profile) };
}

/** Hash mapped values, not SQLite row IDs, fetch receipts or timestamps. */
export function importGroupDigest(
  collections: readonly (
    | readonly unknown[]
    | { orderedProfiles: readonly unknown[] }
    | { scheduleLines: string[] }
  )[],
): string {
  const hash = createHash("sha256");
  for (const rows of collections) {
    hash.update("[");
    if ("scheduleLines" in rows) {
      for (const line of rows.scheduleLines.sort())
        hash.update(line).update("\n");
      hash.update("]");
      continue;
    }
    if ("orderedProfiles" in rows) {
      let processed = 0;
      for (const profile of rows.orderedProfiles) {
        hash.update(JSON.stringify(profile)).update("\n");
        if (++processed % 8192 === 0) Bun.gc(true);
      }
      hash.update("]");
      continue;
    }
    // Sort by a copied prefix, resolving ties with the complete serialization.
    // Holding every serialized official profile at once duplicates hundreds
    // of MB. UTF-16 preserves JavaScript's string ordering, including surrogates.
    const ordered = rows.map((row) => {
      const json = JSON.stringify(row);
      if (json.length <= 256) return { key: json, complete: true, row };
      const key = Buffer.from(json.slice(0, 256), "utf16le").toString(
        "utf16le",
      );
      return { key, complete: false, row };
    });
    ordered.sort((left, right) => {
      if (left.key < right.key) return -1;
      if (left.key > right.key) return 1;
      if (left.complete) return right.complete ? 0 : -1;
      if (right.complete) return 1;
      const first = JSON.stringify(left.row);
      const second = JSON.stringify(right.row);
      return first < second ? -1 : first > second ? 1 : 0;
    });
    for (const entry of ordered)
      hash
        .update(entry.complete ? entry.key : JSON.stringify(entry.row))
        .update("\n");
    hash.update("]");
  }
  return hash.digest("hex");
}

export async function changedImportGroups(
  tx: Prisma.TransactionClient,
  groups: ReadonlyMap<string, string>,
): Promise<Set<string>> {
  const previous = await tx.staticImportState.findMany({
    where: {
      id: { in: [...groups.keys()] },
      transformRevision: STATIC_IMPORT_TRANSFORM_REVISION,
    },
    select: { id: true, snapshotSha256: true },
  });
  const changed = new Set(groups.keys());
  for (const row of previous)
    if (groups.get(row.id) === row.snapshotSha256) changed.delete(row.id);
  return changed;
}

/** Older importers only updated the global row. Rebuild the section cache
 * generation once when resuming after such an import. */
export async function previousSectionRevisionTracked(
  tx: Prisma.TransactionClient,
): Promise<boolean> {
  const states = await tx.staticImportState.findMany({
    where: { id: { in: ["global", "section-page-core-source"] } },
    select: { id: true, snapshotSha256: true, transformRevision: true },
  });
  const global = states.find((row) => row.id === "global");
  const source = states.find((row) => row.id === "section-page-core-source");
  return Boolean(
    global &&
      source &&
      global.snapshotSha256 === source.snapshotSha256 &&
      global.transformRevision === source.transformRevision,
  );
}

export function semesterImportDigests(
  sections: readonly { jwId: number; semesterCode: number }[],
  examSemesters: ReadonlySet<number>,
  schedules: SchedulePlan,
  collections: readonly (readonly (
    { lessonJwId: number } | { sectionJwId: number }
  )[])[],
): Map<string, string> {
  const terms = new Map(sections.map((row) => [row.jwId, row.semesterCode]));
  const grouped = new Map<number, unknown[][]>();
  for (const section of sections) {
    if (!grouped.has(section.semesterCode))
      grouped.set(
        section.semesterCode,
        Array.from({ length: collections.length + 1 }, () => []),
      );
    grouped.get(section.semesterCode)?.[0]?.push(section);
  }
  for (const [index, rows] of collections.entries()) {
    for (const row of rows) {
      const term = terms.get(
        "lessonJwId" in row ? row.lessonJwId : row.sectionJwId,
      );
      if (term === undefined)
        throw new Error("Import group references an unmapped section");
      grouped.get(term)?.[index + 1]?.push(row);
    }
  }
  return new Map(
    [...grouped].map(([term, rows]) => [
      `semester:${term}`,
      importGroupDigest([
        rows[0],
        rows[1],
        {
          scheduleLines: (rows[0] as { jwId: number }[]).flatMap((s) =>
            schedules.lines(s.jwId),
          ),
        },
        ...rows.slice(2),
        [examSemesters.has(term)],
      ]),
    ]),
  );
}
