import { Database } from "bun:sqlite";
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
  private readonly db: Database;
  private readonly rowsByTable = new Map<string, SnapshotRow[]>();
  private readonly rowsByParent = new Map<string, Map<number, SnapshotRow[]>>();

  constructor(path: string) {
    this.db = new Database(path, { readonly: true });
    this.db.run("PRAGMA temp_store = FILE");
  }

  close(): void {
    this.clearCachedRows();
    this.db.close();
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

  sameTables(previousPath: string, names: readonly string[]): boolean {
    let attached = false;
    try {
      this.db.query("ATTACH DATABASE ? AS previous").run(previousPath);
      attached = true;
      for (const name of names) {
        assertIdentifier(name, "table");
        const definition = (db: "main" | "previous") =>
          this.db
            .query(`SELECT type, sql FROM ${db}.sqlite_schema WHERE name=?`)
            .get(name) as { type: string; sql: string } | null;
        const schema = definition("main");
        if (JSON.stringify(schema) !== JSON.stringify(definition("previous")))
          return false;
        if (!schema) continue; // Optional source absent in both generations.
        if (
          schema.type !== "table" ||
          /COLLATE|WITHOUT ROWID|VIRTUAL TABLE|\b_rowid_\b/i.test(schema.sql)
        )
          return false;
        const now = `main."${name}"`,
          old = `previous."${name}"`;
        if (
          this.db
            .query(
              `SELECT 1 WHERE (SELECT count(*) FROM ${now}) <> (SELECT count(*) FROM ${old})`,
            )
            .get()
        )
          return false;
        const columns = this.db
          .query("SELECT name FROM pragma_table_info(?)")
          .all(name) as { name: string }[];
        const tuple = (alias: string) =>
          columns
            .map(({ name }) => alias + '."' + name.replaceAll('"', '""') + '"')
            .join(", ");
        // Equal counts, unique rowids, and null-safe equality of every column
        // rule out additions, deletions and edits without materializing JS rows.
        if (
          this.db
            .query(
              `SELECT 1 FROM ${now} n LEFT JOIN ${old} o ON o._rowid_=n._rowid_
            WHERE o._rowid_ IS NULL OR (${tuple("n")}) IS NOT (${tuple("o")}) LIMIT 1`,
            )
            .get()
        )
          return false;
      }
      return true;
    } catch {
      return false;
    } finally {
      if (attached) this.db.run("DETACH DATABASE previous");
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

  *iterateAll(tableName: string): Generator<SnapshotRow> {
    this.readTables.add(tableName);
    assertIdentifier(tableName, "table");
    yield* this.db
      .query(`SELECT * FROM "${tableName}"`)
      .iterate() as Iterable<SnapshotRow>;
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

  *iterateSchedulesByLesson(): Generator<SnapshotRow> {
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
    const sql = `SELECT s.*, ${hasColumn(room, "id") ? "r.id" : "NULL"} AS nestedRoomId
      FROM "${table}" s ${this.firstRoomChild(room, "r", "s")}
      ORDER BY CAST(s.lessonId AS INTEGER), CAST(s.semester_id AS INTEGER), s.store_id`;
    yield* this.db.query(sql).iterate() as Iterable<SnapshotRow>;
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
      const list = map.get(parentId) ?? [];
      list.push(row);
      map.set(parentId, list);
    }
    return map;
  }

  queryGrouped(
    tableName: string,
    parentColumn = "parent_store_id",
  ): Map<number, SnapshotRow[]> {
    this.readTables.add(tableName);
    const key = `${tableName}:${parentColumn}`;
    const cached = this.rowsByParent.get(key);
    if (cached != null) return cached;
    const rows = this.groupByParent(this.queryAll(tableName), parentColumn);
    this.rowsByParent.set(key, rows);
    return rows;
  }
}

function assertIdentifier(value: string, description: string): void {
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(value)) {
    throw new Error(`Invalid snapshot ${description}: ${value}`);
  }
}
