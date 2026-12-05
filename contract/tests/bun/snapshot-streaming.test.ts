import { test } from "bun:test";
/// <reference path="../../src/static-loader/bun-sqlite.d.ts" />

import { Database } from "bun:sqlite";
import { deepStrictEqual } from "node:assert";
import { copyFileSync, mkdtempSync, rmSync } from "node:fs";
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

test("reuses unchanged input tables and detects edits with the same row count", () => {
  const dir = mkdtempSync(join(tmpdir(), "compare-snapshots-"));
  const oldPath = join(dir, "old.sqlite");
  const nextPath = join(dir, "next.sqlite");
  try {
    for (const path of [oldPath, nextPath]) {
      const db = new Database(path, { create: true });
      db.run("CREATE TABLE lessons (id INTEGER PRIMARY KEY, name TEXT)");
      db.run("INSERT INTO lessons VALUES (1, NULL), (2, 'a')");
      db.close();
    }
    const compare = () => {
      const next = new Snapshot(nextPath);
      try {
        const old = new Snapshot(oldPath);
        try {
          const inputs = ["lessons", "optional"];
          const digest = next.fingerprint(inputs);
          return digest !== undefined && old.fingerprint(inputs) === digest;
        } finally {
          old.close();
        }
      } finally {
        next.close();
      }
    };
    const edit = (sql: string) => {
      const db = new Database(nextPath);
      try {
        db.run(sql);
      } finally {
        db.close();
      }
    };
    edit("CREATE TABLE unrelated (value TEXT)");
    deepStrictEqual(compare(), true);
    edit("UPDATE lessons SET name='' WHERE id=1");
    deepStrictEqual(compare(), false);
    edit("UPDATE lessons SET name=NULL WHERE id=1");
    edit("UPDATE lessons SET id=3 WHERE id=2");
    deepStrictEqual(compare(), false);
    edit("UPDATE lessons SET id=2 WHERE id=3");
    edit("UPDATE lessons SET name=zeroblob(20000) WHERE id=1");
    copyFileSync(nextPath, oldPath);
    deepStrictEqual(compare(), true);
    edit("UPDATE lessons SET name=CAST(zeroblob(19999) || 'a' AS BLOB) WHERE id=1");
    deepStrictEqual(compare(), false);
    copyFileSync(oldPath, nextPath);
    edit("CREATE TABLE optional (id INTEGER PRIMARY KEY)");
    deepStrictEqual(compare(), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
