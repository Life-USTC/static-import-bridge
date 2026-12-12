import { createHash } from "node:crypto";
import { closeSync, openSync, readSync } from "node:fs";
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

const scheduleTable = "jw_ws_schedule_table_datum_result_scheduleList";

export class Snapshot {
  readonly readTables = new Set<string>();
  private readonly db: Database;
  private readonly rowsByTable = new Map<string, SnapshotRow[]>();
  private readonly rowsByParent = new Map<string, Map<number, SnapshotRow[]>>();

  constructor(private readonly path: string) {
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
      const tables = [...new Set(names)].sort();
      for (const name of tables) {
        const row = schema.get(name) as {
          type: string;
          rootpage: number;
          sql: string;
        } | null;
        if (row && (row.type !== "table" || !row.rootpage)) return;
        hash.update(JSON.stringify([name, row]));
      }
      const { page_size: pageSize } = this.db
        .query("PRAGMA page_size")
        .get() as { page_size: number };
      hash.update(
        JSON.stringify([pageSize, this.db.query("PRAGMA encoding").get()]),
      );
      const pages = this.db.query(
        `SELECT pageno FROM main.dbstat('main') WHERE name IN (${tables.map(() => "?").join(",")}) ORDER BY pageno`,
      );
      const buffer = Buffer.allocUnsafe(1024 * 1024);
      let loadedAt = -1,
        loaded = 0,
        first = 0,
        last = 0;
      const flush = () => {
        if (!first) return;
        hash.update(JSON.stringify([first, last]));
        let offset = (first - 1) * pageSize;
        const end = last * pageSize;
        while (offset < end) {
          if (offset < loadedAt || offset >= loadedAt + loaded) {
            loadedAt = offset;
            loaded = readSync(file, buffer, 0, buffer.length, loadedAt);
            if (!loaded) throw new Error("Incomplete SQLite page");
          }
          const size = Math.min(end - offset, loadedAt + loaded - offset);
          hash.update(
            buffer.subarray(offset - loadedAt, offset - loadedAt + size),
          );
          offset += size;
        }
      };
      for (const { pageno } of pages.iterate(...tables) as Iterable<{
        pageno: number;
      }>) {
        if (pageno !== last + 1 || !first) {
          flush();
          first = pageno;
        }
        last = pageno;
      }
      flush();
      return hash.digest("hex");
    } catch {
      // An unsupported SQLite build or layout takes the normal mapping path.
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

  private tableColumns(table: string) {
    const rows = this.db
      .query("SELECT name FROM pragma_table_info(?)")
      .all(table) as { name: string }[];
    return new Set(rows.map((row) => row.name));
  }

  *iterateScheduleTeachers(): Generator<SnapshotRow> {
    this.readTables.add(scheduleTable);
    const columns = this.tableColumns(scheduleTable);
    const fields = [
      "lessonId",
      "teacherId",
      "personId",
      "personName",
      "semester_id",
    ];
    // Sparse snapshots omit optional upstream fields. Preserve the first
    // observation for each section, teacher and semester even with an index.
    const projection = fields.map((field) =>
      columns.has(field) ? `"${field}"` : `NULL AS "${field}"`,
    );
    const order = columns.has("store_id") ? 'ORDER BY "store_id"' : "";
    yield* this.db
      .query(`SELECT ${projection.join(", ")} FROM "${scheduleTable}" ${order}`)
      .iterate() as Iterable<SnapshotRow>;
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
    const base = scheduleTable + "_room";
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
        const columns = this.tableColumns(table);
        return fields
          .filter((field) => columns.has(field))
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
    const table = scheduleTable;
    const room = table + "_room";
    this.readTables.add(table);
    this.readTables.add(room);
    if (!this.tableColumns(table).has("lessonId")) return;
    // Preserve the historical source order within each lesson, including
    // duplicates delivered under different semester contexts.
    const sql = `SELECT s.*, ${this.tableColumns(room).has("id") ? "r.id" : "NULL"} AS nestedRoomId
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
