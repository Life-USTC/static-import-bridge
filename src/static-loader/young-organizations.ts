import type { Prisma } from "../generated/prisma-node/client";
import { chunks } from "./database-writes";
import type { Snapshot } from "./snapshot";
import {
  type YoungEventBuild,
  YOUNG_ORGANIZATION_ROLES as ROLES,
} from "./young-plan";

const NAME_SOURCE = "young_referenced_organization_names";

type NameObservation = {
  sourceId: string;
  name: string;
  observedAt: Date;
  sha256: string;
};

/** Each cached dictionary row retains the provenance of the response that named its ID. */
export function loadYoungOrganizationNames(
  snapshot: Snapshot,
): NameObservation[] {
  if (!snapshot.hasTable(NAME_SOURCE)) return [];
  const fetches = new Map(
    snapshot
      .queryAll("upstream_fetches")
      .filter((row) => row.source === NAME_SOURCE && row.ok === 1)
      .map((row) => [
        row.id,
        // Static writes key/value pairs without URL-encoding the UTC offset.
        new URLSearchParams(
          typeof row.context === "string"
            ? row.context.replaceAll("+", "%2B")
            : "",
        ),
      ]),
  );
  const seen = new Set<string>();
  return snapshot.queryAll(NAME_SOURCE).map((row) => {
    const sourceId = row.id;
    const name = row.title;
    const provenance = fetches.get(row.fetch_id);
    const observed = provenance?.get("observed_at") ?? "";
    const observedAt = new Date(observed);
    const sha256 = provenance?.get("response_sha256");
    if (
      typeof sourceId !== "string" ||
      sourceId.length === 0 ||
      seen.has(sourceId) ||
      typeof name !== "string" ||
      name.trim().length === 0 ||
      !/(?:Z|[+-]\d{2}:\d{2})$/.test(observed) ||
      !Number.isFinite(observedAt.getTime()) ||
      !sha256 ||
      !/^[0-9a-f]{64}$/.test(sha256)
    ) {
      throw new Error("Invalid Young organization name or source observation");
    }
    seen.add(sourceId);
    return { sourceId, name, observedAt, sha256 };
  });
}

async function removeStaleMemberships(
  tx: Prisma.TransactionClient,
  builds: YoungEventBuild[],
  eventIds: ReadonlyMap<string, number>,
): Promise<void> {
  for (const batch of chunks(builds, 500)) {
    const complete = new Map<number, Map<string, Set<string>>>();
    for (const build of batch) {
      const roles = new Map<string, Set<string>>();
      for (const role of ROLES) {
        const source = build.organizationSources?.[role];
        if (source?.complete) roles.set(role, new Set(source.ids));
      }
      if (!roles.size) continue;
      const eventId = eventIds.get(build.youngId);
      if (eventId === undefined)
        throw new Error(
          "Missing imported Young event for organization membership",
        );
      complete.set(eventId, roles);
    }
    if (!complete.size) continue;

    const ids = [...complete.keys()];
    const pageSize = 1000;
    let cursor: Prisma.YoungEventOrganizationMemberWhereUniqueInput | undefined;
    for (;;) {
      const page = await tx.youngEventOrganizationMember.findMany({
        where: { eventId: { in: ids } },
        select: { eventId: true, role: true, organizationSourceId: true },
        orderBy: [
          { eventId: "asc" },
          { role: "asc" },
          { organizationSourceId: "asc" },
        ],
        take: pageSize + 1,
        cursor,
      });
      // The last processed row may be deleted. Keep an unprocessed row as
      // the inclusive cursor for the next page.
      const next = page.length > pageSize ? page.pop() : undefined;
      const stale = page.filter((row) => {
        const desired = complete.get(row.eventId)?.get(row.role);
        return desired !== undefined && !desired.has(row.organizationSourceId);
      });
      for (const OR of chunks(stale, 250))
        await tx.youngEventOrganizationMember.deleteMany({ where: { OR } });
      if (!next) break;
      cursor = { eventId_role_organizationSourceId: next };
    }
  }
}

export async function syncYoungOrganizations(
  tx: Prisma.TransactionClient,
  builds: YoungEventBuild[],
  names: NameObservation[],
  eventIds: ReadonlyMap<string, number>,
  observedAt: Date,
): Promise<void> {
  const namesById = new Map(names.map((row) => [row.sourceId, row]));
  await removeStaleMemberships(tx, builds, eventIds);

  if (builds.length > 0) {
    // Include observations left by an older worker during schema rollout.
    // Composite-key pagination bounds memory even when history grows.
    let cursor:
      | Prisma.YoungEventOrganizationSourceEventIdRoleSourceIdCompoundUniqueInput
      | undefined;
    for (;;) {
      const rows = await tx.youngEventOrganizationSource.findMany({
        select: { eventId: true, role: true, sourceId: true },
        orderBy: [{ eventId: "asc" }, { role: "asc" }, { sourceId: "asc" }],
        take: 1000,
        ...(cursor
          ? { cursor: { eventId_role_sourceId: cursor }, skip: 1 }
          : {}),
      });
      if (!rows.length) break;
      await tx.youngOrganization.createMany({
        data: [...new Set(rows.map((row) => row.sourceId))].map((sourceId) => {
          const evidence = namesById.get(sourceId);
          return evidence
            ? {
                sourceId,
                name: evidence.name,
                nameObservedAt: evidence.observedAt,
                nameSourceSha256: evidence.sha256,
              }
            : { sourceId };
        }),
        skipDuplicates: true,
      });
      await tx.youngEventOrganizationMember.createMany({
        data: rows.map((row) => ({
          eventId: row.eventId,
          role: row.role,
          organizationSourceId: row.sourceId,
        })),
        skipDuplicates: true,
      });
      cursor = rows[rows.length - 1];
    }
  }

  for (const batch of chunks(names, 500)) {
    const rows = await tx.youngOrganization.findMany({
      where: { sourceId: { in: batch.map((row) => row.sourceId) } },
      select: { sourceId: true, nameObservedAt: true, nameSourceSha256: true },
    });
    const previous = new Map(rows.map((row) => [row.sourceId, row]));
    for (const row of batch) {
      const old = previous.get(row.sourceId);
      if (
        !old ||
        (old.nameSourceSha256 &&
          old.nameObservedAt &&
          old.nameObservedAt >= row.observedAt)
      )
        continue;
      await tx.youngOrganization.updateMany({
        where: {
          sourceId: row.sourceId,
          OR: [
            { nameSourceSha256: null },
            { nameObservedAt: { lt: row.observedAt } },
          ],
        },
        data: {
          name: row.name,
          nameObservedAt: row.observedAt,
          nameSourceSha256: row.sha256,
          nameSourceYoungId: null,
        },
      });
    }
  }

  // A name attached to the exact organizing-unit ID is independent evidence.
  // Conflicting names in the same snapshot cannot replace an earlier observation.
  const unitNames = new Map<string, { name: string; youngId: string } | null>();
  for (const build of builds) {
    const sourceId = build.organizationSources?.organizing_unit?.ids[0];
    const name = build.department?.trim();
    if (!sourceId || !name) continue;
    const current = unitNames.get(sourceId);
    if (current === null) continue;
    if (current && current.name !== name) {
      unitNames.set(sourceId, null);
    } else if (!current || build.youngId < current.youngId) {
      unitNames.set(sourceId, { name, youngId: build.youngId });
    }
  }

  for (const batch of chunks([...unitNames.keys()], 500)) {
    const rows = await tx.youngOrganization.findMany({
      where: { sourceId: { in: batch }, nameSourceSha256: null },
      select: { sourceId: true, name: true, nameObservedAt: true },
    });
    for (const row of rows) {
      const evidence = unitNames.get(row.sourceId);
      if (
        !evidence ||
        row.name === evidence.name ||
        (row.nameObservedAt && row.nameObservedAt >= observedAt)
      )
        continue;
      await tx.youngOrganization.updateMany({
        where: {
          sourceId: row.sourceId,
          nameSourceSha256: null,
          OR: [
            { nameObservedAt: null },
            { nameObservedAt: { lt: observedAt } },
          ],
        },
        data: {
          name: evidence.name,
          nameObservedAt: observedAt,
          nameSourceYoungId: evidence.youngId,
        },
      });
    }
  }
}
