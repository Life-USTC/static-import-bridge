import type { Prisma } from "../generated/prisma-node/client";
import { chunks } from "./database-writes";
import { type YoungEventBuild, YOUNG_ORGANIZATION_ROLES } from "./young-plan";

const ROLES = YOUNG_ORGANIZATION_ROLES;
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
    const existing = await tx.youngEventOrganizationSource.findMany({
      where: { eventId: { in: rows.map((row) => row.id) } },
      select: {
        eventId: true,
        role: true,
        sourceId: true,
        sourceObservedAt: true,
      },
    });
    const previous = new Map(existing.map((row) => [sourceKey(row), row]));
    const completeRoles = new Set<string>();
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
        if (options.complete && observation.complete) {
          completeRoles.add(`${eventId}:${role}`);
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

    const missing: SourceRow[] = [];
    const refresh: Prisma.YoungEventOrganizationSourceWhereInput[] = [];
    for (const source of sources) {
      const row = previous.get(sourceKey(source));
      if (!row) missing.push(source);
      else {
        previous.delete(sourceKey(source));
        if (
          row.sourceObservedAt.getTime() !== options.sourceObservedAt.getTime()
        ) {
          refresh.push({
            eventId: row.eventId,
            role: row.role,
            sourceId: row.sourceId,
          });
        }
      }
    }
    const stale = [...previous.values()]
      .filter((row) => completeRoles.has(`${row.eventId}:${row.role}`))
      .map(({ eventId, role, sourceId }) => ({ eventId, role, sourceId }));
    for (const OR of chunks(stale, 250)) {
      await tx.youngEventOrganizationSource.deleteMany({ where: { OR } });
    }
    for (const data of chunks(missing, 500)) {
      await tx.youngEventOrganizationSource.createMany({
        data,
        skipDuplicates: true,
      });
    }
    for (const OR of chunks(refresh, 250)) {
      await tx.youngEventOrganizationSource.updateMany({
        where: { OR },
        data: { sourceObservedAt: options.sourceObservedAt },
      });
    }
  }
  return eventIds;
}

function sourceKey(row: { eventId: number; role: string; sourceId: string }) {
  return `${row.eventId}:${row.role}:${row.sourceId}`;
}
