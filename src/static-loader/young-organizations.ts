import type { Prisma } from "../generated/prisma-node/client";
import { chunks } from "./database-writes";
import type { Snapshot } from "./snapshot";
import type { YoungEventBuild } from "./young-plan";

const NAME_SOURCE = "young_referenced_organization_names";
const ROLES = ["organizer", "sponsor"] as const;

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

export async function syncYoungOrganizations(
  tx: Prisma.TransactionClient,
  builds: YoungEventBuild[],
  names: NameObservation[],
  eventIds: ReadonlyMap<string, number>,
): Promise<void> {
  const namesById = new Map(names.map((row) => [row.sourceId, row]));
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
      const organizations = [...new Set(rows.map((row) => row.sourceId))].map(
        (sourceId) => {
          const evidence = namesById.get(sourceId);
          return evidence
            ? {
                sourceId,
                name: evidence.name,
                nameObservedAt: evidence.observedAt,
                nameSourceSha256: evidence.sha256,
              }
            : { sourceId };
        },
      );
      for (const data of chunks(organizations, 128))
        await tx.youngOrganization.createMany({ data, skipDuplicates: true });
      for (const data of chunks(
        rows.map((row) => ({
          eventId: row.eventId,
          role: row.role,
          organizationSourceId: row.sourceId,
        })),
        128,
      ))
        await tx.youngEventOrganizationMember.createMany({
          data,
          skipDuplicates: true,
        });
      cursor = rows[rows.length - 1];
    }
  }

  for (const batch of chunks(builds, 500)) {
    const complete = new Map<number, Map<string, Set<string>>>();
    for (const build of batch) {
      for (const role of ROLES) {
        const source = build.organizationSources?.[role];
        if (!source?.complete) continue;
        const eventId = eventIds.get(build.youngId);
        if (eventId === undefined)
          throw new Error(
            "Missing imported Young event for organization membership",
          );
        let roles = complete.get(eventId);
        if (!roles) {
          roles = new Map();
          complete.set(eventId, roles);
        }
        roles.set(role, new Set(source.ids));
      }
    }
    if (!complete.size) continue;
    const existing = await tx.youngEventOrganizationMember.findMany({
      where: { eventId: { in: [...complete.keys()] } },
      select: { eventId: true, role: true, organizationSourceId: true },
    });
    const stale = existing.filter((row) => {
      const desired = complete.get(row.eventId)?.get(row.role);
      return desired !== undefined && !desired.has(row.organizationSourceId);
    });
    for (const OR of chunks(stale, 128))
      await tx.youngEventOrganizationMember.deleteMany({ where: { OR } });
  }

  for (const batch of chunks(names, 500)) {
    const rows = await tx.youngOrganization.findMany({
      where: { sourceId: { in: batch.map((row) => row.sourceId) } },
      select: { sourceId: true, nameObservedAt: true },
    });
    const previous = new Map(
      rows.map((row) => [row.sourceId, row.nameObservedAt]),
    );
    for (const row of batch) {
      if (!previous.has(row.sourceId)) continue;
      const observedAt = previous.get(row.sourceId);
      if (observedAt && observedAt >= row.observedAt) continue;
      await tx.youngOrganization.updateMany({
        where: {
          sourceId: row.sourceId,
          OR: [
            { nameObservedAt: null },
            { nameObservedAt: { lt: row.observedAt } },
          ],
        },
        data: {
          name: row.name,
          nameObservedAt: row.observedAt,
          nameSourceSha256: row.sha256,
        },
      });
    }
  }
}
