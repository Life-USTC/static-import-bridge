import { Prisma } from "../generated/prisma-node/client";
import { chunks } from "./database-writes";
import type { Snapshot } from "./snapshot";
import type { SnapshotRow } from "./snapshot-values";

const YOUNG_ORIGIN = "https://young.ustc.edu.cn";
const YOUNG_API = "/login/wisdom-group-learning-bg";
const SOURCES = new Map([
  [
    "young_mobile_item_enrolment_list",
    ["active", "/mobile/item/enrolmentList"],
  ],
  ["young_mobile_item_end_list", ["ended", "/mobile/item/endList"]],
  [
    "young_student_series_items",
    ["series", "/item/scItem/selectSignChirdItem"],
  ],
  ["young_student_title_history", ["title-search", "/mobile/item/endList"]],
] as const);

export type YoungObservation = {
  youngId: string;
  source: "active" | "ended" | "series" | "title-search";
  sourceEndpoint: string;
  observedAt: Date;
  payload: string;
};

type Provenance = Pick<
  YoungObservation,
  "source" | "sourceEndpoint" | "observedAt"
>;

function readProvenance(
  fetch: SnapshotRow,
  expectedSources: readonly string[],
): Provenance {
  const sourceKey = [...SOURCES.keys()].find(
    (key) => key === fetch.source && expectedSources.includes(key),
  );
  const source = sourceKey && SOURCES.get(sourceKey);
  const url = typeof fetch.url === "string" ? URL.parse(fetch.url) : null;
  const fetchedAt =
    typeof fetch.fetched_at === "string" ? fetch.fetched_at : "";
  const observedAt = new Date(fetchedAt);
  if (
    !source ||
    fetch.ok !== 1 ||
    !url ||
    url.origin !== YOUNG_ORIGIN ||
    url.username ||
    url.password ||
    url.pathname !== YOUNG_API + source[1] ||
    !/(Z|[+-]\d{2}:\d{2})$/.test(fetchedAt) ||
    !Number.isFinite(observedAt.getTime())
  ) {
    throw new Error("Invalid Young observation provenance");
  }
  return {
    source: source[0],
    sourceEndpoint: url.origin + url.pathname,
    observedAt,
  };
}

/** Consume original event objects already validated by loadYoungEvents. */
export function loadYoungObservations(snapshot: Snapshot): YoungObservation[] {
  if (!snapshot.hasTable("upstream_fetches")) return [];
  const fetches = new Map(
    snapshot.queryAll("upstream_fetches").map((fetch) => [fetch.id, fetch]),
  );
  const latest = new Map<string, YoungObservation>();
  for (const [table, expectedSources] of [
    [
      "young_event_payloads",
      ["young_mobile_item_enrolment_list", "young_mobile_item_end_list"],
    ],
    ["young_student_series_items", ["young_student_series_items"]],
    ["young_student_title_history", ["young_student_title_history"]],
  ] as const) {
    if (!snapshot.hasTable(table)) continue;
    const provenance = new Map<unknown, Provenance>();
    for (const row of snapshot.queryAll(table)) {
      const fetch = fetches.get(row.fetch_id);
      // Compatibility snapshots can carry event values without a fetch receipt.
      if (!fetch) continue;
      let receipt = provenance.get(row.fetch_id);
      if (!receipt) {
        receipt = readProvenance(fetch, expectedSources);
        provenance.set(row.fetch_id, receipt);
      }
      if (
        typeof row.young_id !== "string" ||
        typeof row.payload_json !== "string"
      )
        throw new Error("Invalid Young observation payload");
      const key = `${receipt.source}:${row.young_id}`;
      const previous = latest.get(key);
      if (previous && previous.observedAt >= receipt.observedAt) continue;
      latest.set(key, {
        ...receipt,
        youngId: row.young_id,
        payload: row.payload_json,
      });
    }
  }
  return [...latest.values()];
}

export async function syncYoungObservations(
  tx: Prisma.TransactionClient,
  observations: YoungObservation[],
): Promise<void> {
  for (const batch of chunks(observations, 500)) {
    const values = batch.map(
      ({ youngId, source, sourceEndpoint, observedAt, payload }) =>
        Prisma.sql`(${youngId}::text, ${source}::text, ${sourceEndpoint}::text, ${observedAt}::timestamptz, ${payload}::jsonb)`,
    );
    // Reuse the stored JSON value when only the source observation time changes.
    await tx.$executeRaw`
      INSERT INTO public."YoungEventObservation" AS current
        ("eventId", "source", "sourceEndpoint", "observedAt", "payload")
      SELECT event.id, incoming.source, incoming.endpoint, incoming.observed_at, incoming.payload
      FROM (VALUES ${Prisma.join(values)}) AS incoming(young_id, source, endpoint, observed_at, payload)
      LEFT JOIN public."YoungEvent" AS event ON event."youngId" = incoming.young_id
      WHERE incoming.observed_at >= statement_timestamp() - interval '720 hours'
      ON CONFLICT ("eventId", "source") DO UPDATE SET
        "sourceEndpoint" = EXCLUDED."sourceEndpoint",
        "observedAt" = EXCLUDED."observedAt",
        "payload" = CASE WHEN current."payload" = EXCLUDED."payload"
          THEN current."payload" ELSE EXCLUDED."payload" END
      WHERE current."observedAt" < EXCLUDED."observedAt"
    `;
  }
}
