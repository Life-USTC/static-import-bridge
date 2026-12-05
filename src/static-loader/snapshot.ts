import { createHash } from "node:crypto";
import { closeSync, existsSync, openSync, readSync } from "node:fs";
import { Database } from "bun:sqlite";
import { ProfileStore } from "./compact-profile";
import { asInt, type SnapshotRow } from "./snapshot-values";

export {
  asBoolean,
  asDate,
  asFloat,
  asInt,
  asString,
  type SnapshotRow,
} from "./snapshot-values";

export class Snapshot {
  readonly readTables = new Set<string>();
  private readonly tableFingerprints = new Map<string, string>();
  private readonly db: Database;
  private readonly rowsByTable = new Map<string, SnapshotRow[]>();
  private readonly rowsByParent = new Map<string, Map<number, SnapshotRow[]>>();
  private readonly profileStores: ProfileStore[] = [];
  private readonly columnsByTable = new Map<string, Set<string>>();

  constructor(private readonly path: string) {
    this.db = new Database(path, { readonly: true });
    this.db.run("PRAGMA temp_store = FILE");
  }

  close(): void {
    this.clearCachedRows();
    for (const store of this.profileStores) store.close();
    this.db.close();
  }

  createProfileStore(): ProfileStore {
    const store = new ProfileStore();
    this.profileStores.push(store);
    return store;
  }

  clearCachedRows(tableNames?: readonly string[]): void {
    if (tableNames == null) {
      this.rowsByTable.clear();
      this.rowsByParent.clear();
      return;
    }
    const tables = new Set(tableNames);
    for (const tableName of tables) this.rowsByTable.delete(tableName);
    for (const key of this.rowsByParent.keys()) {
      if (tables.has(key.slice(0, key.indexOf(":")))) {
        this.rowsByParent.delete(key);
      }
    }
  }

  /** Hash the authenticated snapshot's table pages in physical order. A repack
   * can cause an extra import. Equality requires matching schema, page numbers
   * and every byte, including overflow pages containing large documents. */
  fingerprint(names: readonly string[]): string | undefined {
    const file = openSync(this.path, "r");
    try {
      const hash = createHash("sha256");
      const schema = this.db.query(
        "SELECT type, rootpage, sql FROM sqlite_schema WHERE name=?",
      );
      const { page_size: pageSize } = this.db
        .query("PRAGMA page_size")
        .get() as { page_size: number };
      hash.update(
        JSON.stringify([pageSize, this.db.query("PRAGMA encoding").get()]),
      );
      const tables = [...new Set(names)].sort();
      const pending = new Map<string, ReturnType<typeof createHash>>();
      for (const name of tables) {
        if (this.tableFingerprints.has(name)) continue;
        const row = schema.get(name) as {
          type: string;
          rootpage: number;
          sql: string;
        } | null;
        if (row && (row.type !== "table" || !row.rootpage)) return;
        pending.set(
          name,
          createHash("sha256").update(JSON.stringify([name, row])),
        );
      }
      if (pending.size) {
        const pages = this.db.query(
          `SELECT name, pageno FROM main.dbstat('main') WHERE name IN (${[...pending].map(() => "?").join(",")}) ORDER BY pageno`,
        );
        const buffer = Buffer.allocUnsafe(1024 * 1024);
        let loadedAt = -1,
          loaded = 0,
          first = 0,
          last = 0;
        let current: ReturnType<typeof createHash> | undefined;
        const flush = () => {
          if (!current || !first) return;
          current.update(JSON.stringify([first, last]));
          let offset = (first - 1) * pageSize;
          const end = last * pageSize;
          while (offset < end) {
            if (offset < loadedAt || offset >= loadedAt + loaded) {
              loadedAt = offset;
              loaded = readSync(file, buffer, 0, buffer.length, loadedAt);
              if (!loaded) throw new Error("Incomplete SQLite page");
            }
            const size = Math.min(end - offset, loadedAt + loaded - offset);
            current.update(
              buffer.subarray(offset - loadedAt, offset - loadedAt + size),
            );
            offset += size;
          }
        };
        for (const { name, pageno } of pages.iterate(
          ...pending.keys(),
        ) as Iterable<{ name: string; pageno: number }>) {
          const next = pending.get(name)!;
          if (next !== current || pageno !== last + 1 || !first) {
            flush();
            current = next;
            first = pageno;
          }
          last = pageno;
        }
        flush();
        for (const [name, digest] of pending)
          this.tableFingerprints.set(name, digest.digest("hex"));
      }
      for (const name of tables)
        hash.update(JSON.stringify([name, this.tableFingerprints.get(name)]));
      return hash.digest("hex");
    } catch {
      // Unsupported SQLite builds and layouts take the normal mapping path.
      return undefined;
    } finally {
      closeSync(file);
    }
  }

  metadata(): Record<string, string> {
    this.readTables.add("metadata");
    const rows = this.db
      .query("SELECT key, value FROM metadata")
      .all() as Array<{ key: string; value: string }>;
    const result: Record<string, string> = {};
    for (const row of rows) {
      result[row.key] = row.value;
    }
    return result;
  }

  queryAll(tableName: string): SnapshotRow[] {
    this.readTables.add(tableName);
    assertIdentifier(tableName, "table");
    const cached = this.rowsByTable.get(tableName);
    if (cached != null) return cached;
    const rows = this.db
      .query(`SELECT * FROM "${tableName}"`)
      .all() as SnapshotRow[];
    this.rowsByTable.set(tableName, rows);
    return rows;
  }

  *iterateAll(
    tableName: string,
    columns?: readonly string[],
  ): Generator<SnapshotRow> {
    this.readTables.add(tableName);
    assertIdentifier(tableName, "table");
    for (const column of columns ?? []) assertIdentifier(column, "column");
    yield* this.db
      .query(
        `SELECT ${columns ? this.projection(tableName, columns) : "*"} FROM "${tableName}"`,
      )
      .iterate() as Iterable<SnapshotRow>;
  }

  private projection(table: string, fields: readonly string[]): string {
    let columns = this.columnsByTable.get(table);
    if (!columns) {
      const rows = this.db
        .query("SELECT name FROM pragma_table_info(?)")
        .all(table) as { name: string }[];
      columns = new Set(rows.map((row) => row.name));
      this.columnsByTable.set(table, columns);
    }
    return fields
      .map((field) =>
        columns!.has(field) ? `"${field}"` : `NULL AS "${field}"`,
      )
      .join(",");
  }

  /** Identity validation needs three JSON fields, not the document graph. */
  *iterateProfileIdentities(tableName: string): Generator<SnapshotRow> {
    this.readTables.add(tableName);
    assertIdentifier(tableName, "table");
    const fields = this.projection(tableName, [
      "id",
      "code",
      "courseId",
      "semester_id",
    ]);
    yield* this.db
      .query(
        `SELECT ${fields},
      CASE WHEN json_valid(payload_json) THEN
        json_object('id', json(payload_json -> '$.id'),
          'code', json(payload_json -> '$.code'),
          'courseId', json(payload_json -> '$.courseId'))
      END AS payload_json FROM "${tableName}"`,
      )
      .iterate() as Iterable<SnapshotRow>;
  }

  /** A schedule-only edit can reuse verified history when every teacher
   * observation is unchanged. Compare inside SQLite to avoid a second JS graph. */
  changedScheduleLessons(previousPath: string): Set<number> | undefined {
    const table = "jw_ws_schedule_table_datum_result_scheduleList";
    const quote = (name: string) => `"${name}"`;
    if (!existsSync(previousPath)) return;
    try {
      this.db.query("ATTACH DATABASE ? AS previous").run(previousPath);
      const schema = (db: string) =>
        this.db
          .query(`SELECT sql FROM ${db}.sqlite_schema WHERE name = ?`)
          .get(table);
      if (JSON.stringify(schema("main")) !== JSON.stringify(schema("previous")))
        return;
      const columns = (
        this.db.query("SELECT name FROM pragma_table_info(?)").all(table) as {
          name: string;
        }[]
      ).map((c) => c.name);
      const required = [
        "store_id",
        "lessonId",
        "teacherId",
        "personId",
        "personName",
        "semester_id",
      ];
      if (!required.every((c) => columns.includes(c))) return;
      const different = (fields: string[]) =>
        fields.map((c) => `s.${quote(c)} IS NOT p.${quote(c)}`).join(" OR ");
      const teacherFields = required.filter((c) => c !== "store_id");
      const changes = new Set<number>();
      for (const [from, to] of [
        ["main", "previous"],
        ["previous", "main"],
      ]) {
        const query = `SELECT DISTINCT s.lessonId,
          (p.store_id IS NULL OR ${different(teacherFields)}) AS teacherChanged
          FROM ${from}.${quote(table)} s LEFT JOIN ${to}.${quote(table)} p USING (store_id)
          WHERE p.store_id IS NULL OR ${different(columns)}`;
        for (const row of this.db.query(query).iterate() as Iterable<{
          lessonId: number;
          teacherChanged: number;
        }>) {
          if (row.teacherChanged) return;
          const id = asInt(row.lessonId);
          if (id != null) changes.add(id);
        }
      }
      return changes;
    } catch {
      return undefined;
    } finally {
      try {
        this.db.run("DETACH DATABASE previous");
      } catch {
        /* Normal mapping handles missing or incompatible cached snapshots. */
      }
    }
  }

  rowCount(tableName: string): number {
    this.readTables.add(tableName);
    assertIdentifier(tableName, "table");
    const row = this.db
      .query(`SELECT COUNT(*) AS count FROM "${tableName}"`)
      .get() as { count: number };
    return row.count;
  }

  /** Object children often use their parent's primary key. Verify this on
   * each snapshot before using the direct lookup. Older layouts can contain
   * multiple children, where the lowest store_id wins within the semester. */
  private firstRoomChild(table: string, alias: string, parent: string) {
    this.readTables.add(table);
    const sameTerm = `COALESCE(CAST(${alias}.semester_id AS INTEGER), 0) =
      COALESCE(CAST(${parent}.semester_id AS INTEGER), 0)`;
    const differentKey = this.db
      .query(
        `SELECT 1 FROM "${table}" WHERE store_id IS NOT parent_store_id LIMIT 1`,
      )
      .get();
    if (!differentKey)
      return `LEFT JOIN "${table}" ${alias} ON ${alias}.store_id = ${parent}.store_id AND ${sameTerm}`;
    return `LEFT JOIN (
        SELECT parent_store_id, COALESCE(CAST(semester_id AS INTEGER), 0) AS term, MIN(store_id) AS id
        FROM "${table}" GROUP BY parent_store_id, COALESCE(CAST(semester_id AS INTEGER), 0)
      ) k${alias} ON k${alias}.parent_store_id = ${parent}.store_id
        AND k${alias}.term = COALESCE(CAST(${parent}.semester_id AS INTEGER), 0)
      LEFT JOIN "${table}" ${alias} ON ${alias}.store_id = k${alias}.id`;
  }

  *iterateRoomHierarchy() {
    const base = "jw_ws_schedule_table_datum_result_scheduleList_room";
    this.readTables.add(base);
    // Snapshot v6 can omit optional upstream fields. Keep the projected
    // business fields and discard fetch IDs and positions before DISTINCT.
    const groups = [
      [
        "r",
        base,
        [
          "id",
          "nameZh",
          "nameEn",
          "code",
          "floor",
          "virtual",
          "seatsForLesson",
          "remark",
          "seats",
        ],
      ],
      ["b", base + "_building", ["id", "nameZh", "nameEn", "code"]],
      ["c", base + "_building_campus", ["id", "nameZh", "nameEn", "code"]],
      ["t", base + "_roomType", ["id", "nameZh", "nameEn", "code"]],
    ] as const;
    const projected = groups
      .map(([alias, table, fields]) => {
        const columns = this.db
          .query("SELECT name FROM pragma_table_info(?)")
          .all(table) as { name: string }[];
        return fields
          .filter((field) => columns.some((c) => c.name === field))
          .map((field) => `${alias}."${field}" AS "${alias}_${field}"`);
      })
      .flat();
    const sql = `SELECT DISTINCT ${["COALESCE(CAST(r.semester_id AS INTEGER), 0) AS semester", ...projected].join(", ")}
      FROM "${base}" r
      ${this.firstRoomChild(base + "_building", "b", "r")}
      ${this.firstRoomChild(base + "_building_campus", "c", "b")}
      ${this.firstRoomChild(base + "_roomType", "t", "r")}
      WHERE r.store_id IS NOT NULL`;
    for (const row of this.db.query(sql).iterate() as Iterable<SnapshotRow>) {
      const [room, building, campus, roomType] = groups.map(
        ([alias, , fields]) =>
          Object.fromEntries(
            fields.map((field) => [field, row[alias + "_" + field]]),
          ),
      );
      yield {
        semester: Number(row.semester),
        room,
        building,
        campus,
        roomType,
      };
    }
  }

  *iterateSchedulesByLesson(
    lessonIds?: ReadonlySet<number>,
  ): Generator<SnapshotRow> {
    const table = "jw_ws_schedule_table_datum_result_scheduleList";
    const room = table + "_room";
    this.readTables.add(table);
    this.readTables.add(room);
    const hasColumn = (name: string, field: string) =>
      this.db
        .query("SELECT 1 FROM pragma_table_info(?) WHERE name = ?")
        .get(name, field);
    if (!hasColumn(table, "lessonId")) return;
    // Preserve the historical source order within each lesson, including
    // duplicates delivered under different semester contexts.
    const ids =
      lessonIds && lessonIds.size <= 10000 ? [...lessonIds] : undefined;
    if (ids?.length === 0) return;
    const where = ids
      ? `WHERE CAST(s.lessonId AS INTEGER) IN (${ids.map(() => "?").join(",")})`
      : "";
    const sql = `SELECT s.*, ${hasColumn(room, "id") ? "r.id" : "NULL"} AS nestedRoomId
      FROM "${table}" s ${this.firstRoomChild(room, "r", "s")}
      ${where}
      ORDER BY CAST(s.lessonId AS INTEGER), CAST(s.semester_id AS INTEGER), s.store_id`;
    yield* this.db.query(sql).iterate(...(ids ?? [])) as Iterable<SnapshotRow>;
  }

  hasTable(tableName: string): boolean {
    this.readTables.add(tableName);
    assertIdentifier(tableName, "table");
    const row = this.db
      .query(
        `SELECT 1 AS present FROM sqlite_master WHERE type = 'table' AND name = ? LIMIT 1`,
      )
      .get(tableName);
    return row != null;
  }

  groupByParent(
    rows: SnapshotRow[],
    parentColumn = "parent_store_id",
  ): Map<number, SnapshotRow[]> {
    assertIdentifier(parentColumn, "parent column");
    const map = new Map<number, SnapshotRow[]>();
    for (const row of rows) {
      const parentId = asInt(row[parentColumn]);
      if (parentId == null) continue;
      const list = map.get(parentId);
      if (list) list.push(row);
      else map.set(parentId, [row]);
    }
    return map;
  }

  queryGrouped(
    tableName: string,
    parentColumn = "parent_store_id",
    columns?: readonly string[],
    parents?: ReadonlySet<number>,
  ): Map<number, SnapshotRow[]> {
    this.readTables.add(tableName);
    const key = `${tableName}:${parentColumn}:${columns?.join(",") ?? "*"}`;
    const cached = parents ? undefined : this.rowsByParent.get(key);
    if (cached != null) return cached;
    let rows: Map<number, SnapshotRow[]>;
    if (columns || parents) {
      assertIdentifier(tableName, "table");
      for (const column of [parentColumn, ...(columns ?? [])])
        assertIdentifier(column, "column");
      rows = new Map();
      const ids = parents && parents.size <= 10000 ? [...parents] : undefined;
      if (ids?.length === 0) return rows;
      const fields = columns
        ? this.projection(tableName, [parentColumn, ...columns])
        : "*";
      const where = ids
        ? ` WHERE "${parentColumn}" IN (${ids.map(() => "?").join(",")})`
        : "";
      // Week lists repeat a small set of primitive values millions of times.
      // Their parent IDs already live in the index, so share immutable cells.
      const values =
        columns?.length === 1 && columns[0] === "value"
          ? new Map<unknown, SnapshotRow>()
          : undefined;
      for (const row of this.db
        .query(`SELECT ${fields} FROM "${tableName}"${where}`)
        .iterate(...(ids ?? [])) as Iterable<SnapshotRow>) {
        const id = asInt(row[parentColumn]);
        if (id == null) continue;
        let item = row;
        if (values) {
          item = values.get(row.value) ?? Object.freeze({ value: row.value });
          values.set(row.value, item);
        }
        const group = rows.get(id);
        if (group) group.push(item);
        else rows.set(id, [item]);
      }
    } else {
      rows = this.groupByParent(this.queryAll(tableName), parentColumn);
    }
    if (!parents) this.rowsByParent.set(key, rows);
    return rows;
  }
}

function assertIdentifier(value: string, description: string): void {
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(value)) {
    throw new Error(`Invalid snapshot ${description}: ${value}`);
  }
}
