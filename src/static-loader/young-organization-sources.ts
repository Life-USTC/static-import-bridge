import type { Prisma } from "../generated/prisma-node/client";
import { chunks } from "./database-writes";
import type { YoungEventBuild } from "./young-plan";

const ROLES = ["sponsor", "organizer"] as const;
type SourceScope = Prisma.YoungEventOrganizationSourceWhereInput;
type SourceRow = Prisma.YoungEventOrganizationSourceCreateManyInput;

/** Called within the existing import transaction only after the Young freshness gate. */
export async function syncYoungOrganizationSources(
  tx: Prisma.TransactionClient,
  builds: YoungEventBuild[],
  options: { sourceObservedAt: Date; complete: boolean },
): Promise<Map<string, number>> {
  if (!Number.isFinite(options.sourceObservedAt.getTime())) {
    throw new Error(
      "Young organization source observation requires a valid source timestamp",
    );
  }
  const eventIds = new Map<string, number>();
  const observed = builds.filter((build) =>
    ROLES.some((role) => build.organizationSources?.[role] !== undefined),
  );
  for (const batch of chunks(observed, 1000)) {
    const rows = await tx.youngEvent.findMany({
      where: { youngId: { in: batch.map((build) => build.youngId) } },
      select: { id: true, youngId: true },
    });
    for (const row of rows) eventIds.set(row.youngId, row.id);
    const scopes: SourceScope[] = [];
    const completeScopes: SourceScope[] = [];
    const sources: SourceRow[] = [];
    for (const build of batch) {
      const eventId = eventIds.get(build.youngId);
      if (eventId === undefined) {
        throw new Error(
          "Missing imported Young event for organization source observation",
        );
      }
      for (const role of ROLES) {
        const observation = build.organizationSources?.[role];
        if (observation === undefined) continue;
        const ids = [...new Set(observation.ids)];
        const key = { eventId, role };
        if (ids.length) scopes.push({ ...key, sourceId: { in: ids } });
        if (options.complete && observation.complete) {
          completeScopes.push(
            ids.length ? { ...key, sourceId: { notIn: ids } } : key,
          );
        }
        for (const sourceId of ids) {
          sources.push({
            ...key,
            sourceId,
            sourceObservedAt: options.sourceObservedAt,
          });
        }
      }
    }

    for (const data of chunks(sources, 500)) {
      await tx.youngEventOrganizationSource.createMany({
        data,
        skipDuplicates: true,
      });
    }
    for (const OR of chunks(scopes, 250)) {
      await tx.youngEventOrganizationSource.updateMany({
        where: { OR, sourceObservedAt: { not: options.sourceObservedAt } },
        data: { sourceObservedAt: options.sourceObservedAt },
      });
    }
    for (const OR of chunks(completeScopes, 250)) {
      await tx.youngEventOrganizationSource.deleteMany({ where: { OR } });
    }
  }
  return eventIds;
}
