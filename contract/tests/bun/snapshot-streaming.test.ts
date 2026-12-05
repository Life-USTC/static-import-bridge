import { test } from "bun:test";
/// <reference path="../../src/static-loader/bun-sqlite.d.ts" />

import { Database } from "bun:sqlite";
import { deepStrictEqual } from "node:assert";
import { mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Snapshot } from "../../src/static-loader/snapshot";

test("joins the first child in the matching semester and collapses repeated room metadata", () => {
  const dir = mkdtempSync(join(tmpdir(), "room-snapshot-"));
  const path = join(dir, "fixture.sqlite");
  const rooms = "jw_ws_schedule_table_datum_result_scheduleList_room";
  try {
    const db = new Database(path, { create: true });
    try {
      for (const suffix of ["", "_building", "_building_campus", "_roomType"])
        db.run(
          `CREATE TABLE ${rooms}${suffix} (store_id INTEGER PRIMARY KEY, parent_store_id INTEGER, semester_id TEXT, id INTEGER)`,
        );
      db.run(
        `INSERT INTO ${rooms} VALUES (1, 101, '2', 30), (2, 102, '2', 30)`,
      );
      db.run(
        `INSERT INTO ${rooms}_building VALUES (7, 1, '3', 99), (8, 1, '2', 50), (9, 1, '2', 51), (10, 2, '2', 50)`,
      );
      db.run(
        `INSERT INTO ${rooms}_building_campus VALUES (8, 8, '2', 6), (10, 10, '2', 6)`,
      );
    } finally {
      db.close();
    }
    const snapshot = new Snapshot(path);
    try {
      deepStrictEqual(
        Array.from(snapshot.iterateRoomHierarchy(), (row) => [
          row.semester,
          row.room.id,
          row.building.id,
          row.campus.id,
          row.roomType.id,
        ]),
        [[2, 30, 50, 6, null]],
      );
    } finally {
      snapshot.close();
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
