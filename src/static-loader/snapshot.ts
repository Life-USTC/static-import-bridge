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

  metadata(): Record<string, string> {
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
    assertIdentifier(tableName, "table");
    yield* this.db
      .query(`SELECT * FROM "${tableName}"`)
      .iterate() as Iterable<SnapshotRow>;
  }

  rowCount(tableName: string): number {
    assertIdentifier(tableName, "table");
    const row = this.db
      .query(`SELECT COUNT(*) AS count FROM "${tableName}"`)
      .get() as { count: number };
    return row.count;
  }

  /** Keep large normalized tables bounded to one semester while joining children. */
  *iterateSemesterTables(
    tableNames: readonly string[],
  ): Generator<Map<string, SnapshotRow[]>> {
    const cursors = tableNames.map((tableName) => {
      assertIdentifier(tableName, "table");
      const iterator = this.db
        .query(
          `SELECT * FROM "${tableName}" ORDER BY CAST(semester_id AS INTEGER), store_id`,
        )
        .iterate() as IterableIterator<SnapshotRow>;
      return { tableName, iterator, next: iterator.next() };
    });
    try {
      while (cursors.some((cursor) => !cursor.next.done)) {
        const semester = Math.min(
          ...cursors
            .filter((cursor) => !cursor.next.done)
            .map((cursor) => asInt(cursor.next.value?.semester_id) ?? 0),
        );
        const tables = new Map<string, SnapshotRow[]>();
        for (const cursor of cursors) {
          const rows: SnapshotRow[] = [];
          while (
            !cursor.next.done &&
            (asInt(cursor.next.value.semester_id) ?? 0) === semester
          ) {
            rows.push(cursor.next.value);
            cursor.next = cursor.iterator.next();
          }
          tables.set(cursor.tableName, rows);
        }
        yield tables;
      }
    } finally {
      for (const cursor of cursors) cursor.iterator.return?.();
    }
  }

  *iterateSchedulesByLesson(): Generator<SnapshotRow> {
    // A grouped subquery keeps the first room per parent, as firstChild did.
    // Ordering by lesson bounds the mapper to one section, even when a lesson
    // appears in several semester chunks. Preserve source order within it.
    const table = "jw_ws_schedule_table_datum_result_scheduleList";
    const room = table + "_room";
    const hasRoomId = this.db.query(`SELECT 1 FROM pragma_table_info(?) WHERE name='id'`).get(room);
    const sql = `SELECT s.*, r.roomId AS nestedRoomId FROM "${table}" s
      LEFT JOIN (
        SELECT parent_store_id, CAST(semester_id AS INTEGER) AS term,
               ${hasRoomId ? "id" : "NULL"} AS roomId, MIN(store_id) AS firstStoreId
        FROM "${room}" GROUP BY parent_store_id, CAST(semester_id AS INTEGER)
      ) r ON r.parent_store_id = s.store_id AND r.term = CAST(s.semester_id AS INTEGER)
      ORDER BY CAST(s.lessonId AS INTEGER), CAST(s.semester_id AS INTEGER), s.store_id`;
    yield* this.db.query(sql).iterate() as Iterable<SnapshotRow>;
  }

  hasTable(tableName: string): boolean {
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
