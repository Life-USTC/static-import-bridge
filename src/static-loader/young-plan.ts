import type { Snapshot } from "./snapshot";
import { asFloat, asInt, asString, type SnapshotRow } from "./snapshot-values";

const ACTIVE_TABLE = "young_mobile_item_enrolment_list_result_records";
const ENDED_TABLE = "young_mobile_item_end_list_result_records";
const SERIES_ITEMS = "young_student_series_items";
const TITLE_HISTORY = "young_student_title_history";
const EVENT_PAYLOADS = "young_event_payloads";

// Only a known school code determines the display label. Preserve all other source text.
const MODULE_LABELS = new Map([
  ["d", "德育"],
  ["z", "智育"],
  ["t", "体育"],
  ["m", "美育"],
  ["l", "劳育"],
]);

/** Only successful Young fetches carry this timestamp; unrelated builders preserve it. */
export function youngSnapshotSyncedAt(snapshot: Snapshot): Date | undefined {
  const metadata = snapshot.metadata();
  const value = metadata.young_events_synced_at;
  if (
    metadata.young_events_mode !== "full" ||
    !snapshot.hasTable(ACTIVE_TABLE) ||
    !snapshot.hasTable(ENDED_TABLE) ||
    !value ||
    !/(Z|[+-]\d{2}:\d{2})$/.test(value)
  )
    return undefined;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? undefined : date;
}

export function isYoungEventsSnapshotComplete(snapshot: Snapshot): boolean {
  return youngSnapshotSyncedAt(snapshot) !== undefined;
}

// Internal bookkeeping columns added by the snapshot store, not upstream data.
const INTERNAL_COLUMNS = new Set([
  "store_id",
  "fetch_id",
  "parent_store_id",
  "position",
  "value",
  "list_type",
]);

// Upstream datetimes look like "2026-08-08 23:13:00" in Asia/Shanghai.
// Shanghai has observed a fixed UTC+08:00 offset since 1991 (no DST), so
// appending the offset is an exact parse.
function asShanghaiDateTime(value: unknown): Date | undefined {
  const str = asString(value);
  if (str == null) return undefined;
  const normalized = str.replace(" ", "T");
  if (!/^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}(:\d{2})?$/.test(normalized)) {
    return undefined;
  }
  const date = new Date(`${normalized}+08:00`);
  return Number.isNaN(date.getTime()) ? undefined : date;
}

function asBinaryFlag(value: unknown): boolean | undefined {
  if (typeof value === "boolean") return value;
  const text = asString(value);
  if (text === "1") return true;
  if (text === "0") return false;
  return undefined;
}

/** Identifiers stay in source order; duplicates and empty CSV entries are discarded. */
function commaValues(value: unknown): string[] {
  const text = asString(value);
  return text == null
    ? []
    : [
        ...new Set(
          text
            .split(",")
            .map((part) => part.trim())
            .filter(Boolean),
        ),
      ];
}

function attachmentTypes(value: unknown): string[] {
  return [
    ...new Set(
      commaValues(value)
        .map((part) => part.replace(/^\./, "").toLowerCase())
        .filter((part) => /^[a-z0-9]+$/.test(part)),
    ),
  ];
}

function externalSponsor(value: unknown): string | undefined {
  const text = asString(value);
  return text == null || ["无", "暂无"].includes(text) ? undefined : text;
}

/** One scheduled venue slot from the `itemPlaceDTO.places` subtable. */
export type YoungEventPlace = {
  placeInfo?: string;
  placeSt?: string;
  placeEt?: string;
};

type YoungPlaceSnapshot = {
  places: YoungEventPlace[];
  rawItemPlaceDTO: Record<string, unknown> | Record<string, unknown>[];
};

function upstreamColumns(row: SnapshotRow): Record<string, unknown> {
  return Object.fromEntries(
    Object.entries(row).filter(([key]) => !INTERNAL_COLUMNS.has(key)),
  );
}

export const YOUNG_ORGANIZATION_ROLES = [
  "sponsor",
  "organizer",
  "organizing_unit",
] as const;

export type YoungEventBuild = {
  /** Role-local ID tokens only; missing roles have unknown source membership. */
  organizationSources?: Partial<
    Record<
      (typeof YOUNG_ORGANIZATION_ROLES)[number],
      { ids: string[]; complete: boolean }
    >
  >;
  categoryCode?: string;
  moduleCode?: string;
  formCode?: string;
  activityLevelCode?: string;
  departmentId?: string;
  upstreamOrganizerIds?: string[];
  upstreamSponsorIds?: string[];
  tagIds?: string[];
  signupScopeCode?: string;
  signupDepartmentIds?: string[];
  requiresSignupInfo?: boolean;
  allowedAttachmentTypes?: string[];
  isOnline?: boolean;
  onlineMeetingInfo?: string;
  externalSponsor?: string;
  youngId: string;
  name: string;
  category?: string;
  department?: string;
  organizer?: string;
  status?: string;
  activityStatusCode?: string;
  signupStatusCode?: string;
  requiresSignup?: boolean;
  location?: string;
  imageUrl?: string;
  hours?: number;
  capacity?: number;
  appliedCount?: number;
  startAt?: Date;
  endAt?: Date;
  applyStartAt?: Date;
  applyEndAt?: Date;
  isActive: boolean;
  rawJson: string;
  /** Upstream rich text, stored verbatim; sanitized only on serialization. */
  description?: string;
  participationNotes?: string;
  activityLevel?: string;
  module?: string;
  form?: string;
  grades?: string;
  sponsor?: string;
  contactName?: string;
  contactTel?: string;
  duration?: number;
  serviceHour?: number;
  sumHours?: number;
  sumPersons?: number;
  partakeNum?: number;
  favCount?: number;
  limitNum?: number;
  createdAtUpstream?: Date;
  auditedAt?: Date;
  updatedAtUpstream?: Date;
  places?: YoungEventPlace[];
};

const ORGANIZER_SOURCE_FIELDS = [
  "organizer",
  "organizer_dictText",
  "sponsor",
  "sponsor_dictText",
] as const;

type OrganizerSourceField = (typeof ORGANIZER_SOURCE_FIELDS)[number];
type OrganizerSourceArrays = Partial<Record<OrganizerSourceField, string[]>>;

/** Restore only real string-array children; joined labels cannot recover members. */
function loadOrganizerSourceArrays(
  snapshot: Snapshot,
  recordsTable: string,
): Map<number, OrganizerSourceArrays> {
  const result = new Map<number, OrganizerSourceArrays>();
  for (const field of ORGANIZER_SOURCE_FIELDS) {
    const table = `${recordsTable}_${field}`;
    if (!snapshot.hasTable(table)) continue;
    for (const [parent, rows] of snapshot.queryGrouped(table)) {
      const positions = new Set<number>();
      const ordered = rows.map((row) => {
        const position = row.position;
        if (
          typeof position !== "number" ||
          !Number.isSafeInteger(position) ||
          position < 0 ||
          positions.has(position) ||
          typeof row.value !== "string"
        ) {
          throw new Error(
            `Invalid Young organizer string-array snapshot: ${table}`,
          );
        }
        positions.add(position);
        return { position, value: row.value };
      });
      if (ordered.length === 0) continue;
      const arrays = result.get(parent) ?? {};
      ordered.sort((a, b) => a.position - b.position);
      if (ordered.some((row, index) => row.position !== index)) {
        throw new Error(
          `Incomplete Young organizer string-array snapshot: ${table}`,
        );
      }
      arrays[field] = ordered.map((row) => row.value);
      result.set(parent, arrays);
    }
  }
  return result;
}

/** CSV alone uses the existing trim convention; array members retain opaque boundaries. */
function organizationSourceIds(
  value: unknown,
): { ids: string[]; complete: boolean } | undefined {
  if (typeof value === "string") {
    if (value === "") return { ids: [], complete: true };
    const parts = value.split(",").map((part) => part.trim());
    return {
      ids: [...new Set(parts.filter(Boolean))],
      complete: parts.every(Boolean),
    };
  }
  if (Array.isArray(value)) {
    const valid = (part: unknown): part is string =>
      typeof part === "string" && part.trim() !== "";
    return {
      ids: [...new Set(value.filter(valid))],
      complete: value.every(valid),
    };
  }
  return undefined;
}

function mapYoungEventRow(
  row: SnapshotRow,
  isActive: boolean,
  placeSnapshot?: YoungPlaceSnapshot,
  organizerSourceArrays?: OrganizerSourceArrays,
  originalJson?: string,
): YoungEventBuild | null {
  const youngId = asString(row.id);
  if (youngId == null) return null;

  const raw = upstreamColumns(row);
  for (const field of ORGANIZER_SOURCE_FIELDS) {
    const values = organizerSourceArrays?.[field];
    if (values == null) continue;
    // The store keeps a field either inline or in children, never both. A NULL
    // parent column can exist because another record introduced that SQL column.
    if (row[field] != null) {
      throw new Error(
        `Conflicting Young organizer snapshot representations: ${field}`,
      );
    }
    raw[field] = values;
  }
  if (placeSnapshot) raw.itemPlaceDTO = placeSnapshot.rawItemPlaceDTO;
  const unitId =
    typeof raw.businessDeptId === "string"
      ? raw.businessDeptId.trim()
      : undefined;
  const unitName = raw.businessDeptName ?? raw.bussinessDeptName;
  const moduleCode = asString(row.module);

  return {
    youngId,
    organizationSources: {
      sponsor: organizationSourceIds(raw.sponsor),
      organizer: organizationSourceIds(raw.organizer),
      organizing_unit: unitId
        ? { ids: [unitId], complete: true }
        : raw.businessDeptId === ""
          ? { ids: [], complete: true }
          : undefined,
    },
    categoryCode: asString(row.itemCategory),
    moduleCode,
    formCode: asString(row.form),
    activityLevelCode: asString(row.activityLevel),
    departmentId: asString(row.businessDeptId),
    upstreamOrganizerIds: commaValues(row.organizer),
    upstreamSponsorIds: commaValues(row.sponsor),
    tagIds: commaValues(row.itemLable),
    signupScopeCode: asString(row.applyRange),
    signupDepartmentIds: commaValues(row.rangeDeptIds),
    requiresSignupInfo: asBinaryFlag(row.needSignInfo),
    allowedAttachmentTypes: attachmentTypes(row.attaType),
    isOnline: asBinaryFlag(row.onlineStatus),
    onlineMeetingInfo: asString(row.onlineMeetingApp),
    externalSponsor: externalSponsor(row.ewSponsor),
    name: asString(row.itemName) ?? youngId,
    category: asString(row.itemCategory_dictText),
    department: typeof unitName === "string" ? unitName : undefined,
    organizer:
      asString(row.organizer_dictText) ?? asString(row.sponsor_dictText),
    status: asString(row.itemStatus_dictText),
    activityStatusCode: asString(row.itemStatus),
    signupStatusCode: asString(row.applyStatus),
    requiresSignup: asBinaryFlag(row.needApply),
    location: asString(row.placeInfo),
    imageUrl: asString(row.pic),
    hours: asFloat(row.validHour) ?? asFloat(row.hours),
    capacity: asInt(row.peopleNum),
    appliedCount: asInt(row.applyNum),
    startAt: asShanghaiDateTime(row.st),
    endAt: asShanghaiDateTime(row.et),
    applyStartAt: asShanghaiDateTime(row.applySt),
    applyEndAt: asShanghaiDateTime(row.applyEt),
    isActive,
    rawJson: originalJson ?? JSON.stringify(raw),
    description: asString(row.baseContent),
    participationNotes: asString(row.conceive),
    activityLevel: asString(row.activityLevel_dictText),
    module:
      MODULE_LABELS.get(moduleCode ?? "") ?? asString(row.module_dictText),
    form: asString(row.form_dictText),
    grades: asString(row.nj),
    sponsor: asString(row.sponsor_dictText),
    contactName: asString(row.linkMan),
    contactTel: asString(row.tel),
    duration: asFloat(row.duration),
    serviceHour: asFloat(row.serviceHour),
    sumHours: asFloat(row.sumHours),
    sumPersons: asInt(row.sumPersons),
    partakeNum: asInt(row.partakeNum),
    favCount: asInt(row.favCount),
    limitNum: asInt(row.itemLimitNum),
    createdAtUpstream: asShanghaiDateTime(row.createTime),
    auditedAt: asShanghaiDateTime(row.auditTime),
    updatedAtUpstream: asShanghaiDateTime(row.updateTime),
    places: placeSnapshot?.places,
  };
}

function eventPayloadKey(fetchId: unknown, youngId: unknown): string {
  if (
    typeof fetchId !== "number" ||
    !Number.isSafeInteger(fetchId) ||
    fetchId <= 0 ||
    typeof youngId !== "string" ||
    !youngId
  ) {
    throw new Error("Invalid Young source payload identity");
  }
  return `${fetchId}:${youngId}`;
}

function loadEventPayloads(
  snapshot: Snapshot,
): Map<string, string> | undefined {
  if (!snapshot.hasTable(EVENT_PAYLOADS)) return undefined;
  const payloads = new Map<string, string>();
  for (const row of snapshot.queryAll(EVENT_PAYLOADS)) {
    const key = eventPayloadKey(row.fetch_id, row.young_id);
    const json = row.payload_json;
    if (typeof json !== "string" || payloads.has(key)) {
      throw new Error("Invalid or duplicate Young source payload");
    }
    const data: unknown = JSON.parse(json);
    if (
      !data ||
      typeof data !== "object" ||
      !("id" in data) ||
      (typeof data.id !== "string" && typeof data.id !== "number") ||
      asString(data.id) !== row.young_id
    ) {
      throw new Error("Young source payload does not match its event");
    }
    payloads.set(key, json);
  }
  return payloads;
}

function asObject(value: unknown): SnapshotRow | undefined {
  return value != null && typeof value === "object" && !Array.isArray(value)
    ? (value as SnapshotRow)
    : undefined;
}

function youngEventPlace(row: SnapshotRow): YoungEventPlace | undefined {
  const place = {
    placeInfo: asString(row.placeInfo),
    placeSt: asString(row.placeSt),
    placeEt: asString(row.placeEt),
  };
  return place.placeInfo != null || place.placeSt != null ? place : undefined;
}

function mapObservedEvent(data: SnapshotRow, json: string, isActive: boolean) {
  const dto = asObject(data.itemPlaceDTO);
  const places = Array.isArray(dto?.places)
    ? dto.places.flatMap((value: unknown) => {
        const row = asObject(value);
        const place = row && youngEventPlace(row);
        return place ? [place] : [];
      })
    : [];
  const build = mapYoungEventRow(
    data,
    isActive,
    dto && { places, rawItemPlaceDTO: dto },
    undefined,
    json,
  );
  if (build == null) throw new Error("Missing observed Young activity ID");
  build.upstreamOrganizerIds = build.organizationSources?.organizer?.ids;
  build.upstreamSponsorIds = build.organizationSources?.sponsor?.ids;
  return build;
}

function addSeriesItems(
  snapshot: Snapshot,
  merged: Map<string, YoungEventBuild>,
  syncedAt: string | undefined,
) {
  if (!snapshot.hasTable(SERIES_ITEMS)) return;
  const observed = new Map<
    string,
    { observedAt: string; build: YoungEventBuild }
  >();
  for (const row of snapshot.queryAll(SERIES_ITEMS)) {
    const {
      parent_id: parentId,
      young_id: youngId,
      payload_json: json,
      observed_at: observedAt,
    } = row;
    if (
      typeof parentId !== "string" ||
      typeof youngId !== "string" ||
      typeof json !== "string" ||
      typeof observedAt !== "string"
    ) {
      throw new Error("Invalid Young series observation");
    }
    const data = asObject(JSON.parse(json));
    if (data?.id !== youngId || data.pid !== parentId || parentId === youngId) {
      throw new Error(
        "Young series observation does not match its activity IDs",
      );
    }
    if (
      merged.has(youngId) ||
      (observed.get(youngId)?.observedAt ?? "") >= observedAt
    )
      continue;

    const isActive =
      observedAt === syncedAt &&
      merged.get(parentId)?.isActive === true &&
      asString(data.itemStatus) === "26" &&
      asString(data.applyStatus) === "26";
    observed.set(youngId, {
      observedAt,
      build: mapObservedEvent(data, json, isActive),
    });
  }
  for (const [id, { build }] of observed) merged.set(id, build);
}

function addTitleHistory(
  snapshot: Snapshot,
  merged: Map<string, YoungEventBuild>,
) {
  if (!snapshot.hasTable(TITLE_HISTORY)) return;
  for (const row of snapshot.queryAll(TITLE_HISTORY)) {
    const { young_id: youngId, payload_json: json } = row;
    if (typeof youngId !== "string" || typeof json !== "string") {
      throw new Error("Invalid Young title-history observation");
    }
    const data = asObject(JSON.parse(json));
    if (data?.id !== youngId) {
      throw new Error(
        "Young title-history observation does not match its activity ID",
      );
    }
    if (!merged.has(youngId)) {
      merged.set(youngId, mapObservedEvent(data, json, false));
    }
  }
}

/**
 * The upstream `itemPlaceDTO.places` array lands in the snapshot as two nested
 * subtables. Walk record store_id -> itemPlaceDTO.store_id -> places rows so
 * per-slot venues survive the import instead of being dropped.
 */
function loadPlacesByRecordStoreId(
  snapshot: Snapshot,
  recordsTable: string,
): Map<number, YoungPlaceSnapshot> {
  const dtoTable = `${recordsTable}_itemPlaceDTO`;
  const placesTable = `${dtoTable}_places`;
  const result = new Map<number, YoungPlaceSnapshot>();
  if (!snapshot.hasTable(dtoTable) || !snapshot.hasTable(placesTable)) {
    return result;
  }

  const dtosByRecord = snapshot.queryGrouped(dtoTable);
  const placesByDto = snapshot.queryGrouped(placesTable);
  for (const [recordStoreId, dtos] of dtosByRecord) {
    const places: YoungEventPlace[] = [];
    const rawDtos: Record<string, unknown>[] = [];
    for (const dto of dtos) {
      const dtoStoreId = asInt(dto.store_id);
      if (dtoStoreId == null) continue;
      const rows = [...(placesByDto.get(dtoStoreId) ?? [])].sort(
        (a, b) => (asInt(a.position) ?? 0) - (asInt(b.position) ?? 0),
      );
      rawDtos.push({
        ...upstreamColumns(dto),
        places: rows.map(upstreamColumns),
      });
      for (const row of rows) {
        const place = youngEventPlace(row);
        if (place) places.push(place);
      }
    }
    if (rawDtos.length > 0) {
      result.set(recordStoreId, {
        places,
        rawItemPlaceDTO: rawDtos.length === 1 ? rawDtos[0] : rawDtos,
      });
    }
  }
  return result;
}

/**
 * Load Young signup events from the static snapshot. Returns null when the
 * snapshot predates the young builder (tables absent), so callers can skip
 * the import without wiping previously imported rows.
 */
export function loadYoungEvents(snapshot: Snapshot): YoungEventBuild[] | null {
  const metadata = snapshot.metadata();
  if (metadata.young_events_mode == null) return null;

  const merged = new Map<string, YoungEventBuild>();
  const payloads = loadEventPayloads(snapshot);
  // Ended first so active rows win on a youngId conflict.
  for (const [table, isActive] of [
    [ENDED_TABLE, false],
    [ACTIVE_TABLE, true],
  ] as const) {
    if (!snapshot.hasTable(table)) continue;
    const placesByRecord = loadPlacesByRecordStoreId(snapshot, table);
    const organizerArraysByRecord = loadOrganizerSourceArrays(snapshot, table);
    for (const row of snapshot.queryAll(table)) {
      const storeId = asInt(row.store_id);
      let originalJson: string | undefined;
      if (payloads != null) {
        const key = eventPayloadKey(row.fetch_id, asString(row.id));
        originalJson = payloads.get(key);
        if (originalJson == null)
          throw new Error("Missing Young source payload");
        payloads.delete(key);
      }
      const build = mapYoungEventRow(
        row,
        isActive,
        storeId == null ? undefined : placesByRecord.get(storeId),
        storeId == null ? undefined : organizerArraysByRecord.get(storeId),
        originalJson,
      );
      if (build != null) merged.set(build.youngId, build);
    }
  }
  if (payloads?.size)
    throw new Error("Young source payload has no matching record");
  addSeriesItems(snapshot, merged, metadata.young_events_synced_at);
  addTitleHistory(snapshot, merged);
  return [...merged.values()];
}
