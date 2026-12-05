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
): Promise<void> {
  const roles = builds.flatMap((build) =>
    ROLES.flatMap((role) => {
      const source = build.organizationSources?.[role];
      return source?.complete
        ? [{ youngId: build.youngId, role, ids: source.ids }]
        : [];
    }),
  );
  if (builds.length > 0) {
    // Project the authoritative observations, including edges recorded by an
    // older worker during the schema rollout.
    await tx.$executeRaw`
      INSERT INTO "YoungOrganization" ("sourceId")
      SELECT DISTINCT "sourceId" FROM "YoungEventOrganizationSource"
      ON CONFLICT DO NOTHING
    `;
    await tx.$executeRaw`
      INSERT INTO "YoungEventOrganizationMember" ("eventId", "role", "organizationSourceId")
      SELECT "eventId", "role", "sourceId" FROM "YoungEventOrganizationSource"
      ON CONFLICT DO NOTHING
    `;
  }

  for (const batch of chunks(roles, 500)) {
    await tx.$executeRaw`
      DELETE FROM "YoungEventOrganizationMember" AS member
      USING jsonb_to_recordset(${JSON.stringify(batch)}::jsonb)
        AS desired("youngId" text, role text, ids jsonb),
        "YoungEvent" AS e
      WHERE e."youngId" = desired."youngId"
        AND member."eventId" = e.id AND member.role = desired.role
        AND NOT (desired.ids ? member."organizationSourceId")
    `;
  }

  for (const batch of chunks(names, 500)) {
    await tx.$executeRaw`
      UPDATE "YoungOrganization" AS organization
      SET name = source.name, "nameObservedAt" = source."observedAt" AT TIME ZONE 'UTC',
          "nameSourceSha256" = source.sha256
      FROM jsonb_to_recordset(${JSON.stringify(batch)}::jsonb)
        AS source("sourceId" text, name text, "observedAt" timestamptz, sha256 text)
      WHERE organization."sourceId" = source."sourceId"
        AND (organization."nameObservedAt" IS NULL
          OR organization."nameObservedAt" < (source."observedAt" AT TIME ZONE 'UTC'))
    `;
  }
}
