import { test } from "bun:test";

import { Database } from "bun:sqlite";
import { deepStrictEqual } from "node:assert";
import { copyFileSync, mkdtempSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Snapshot } from "../src/static-loader/snapshot";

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
          next.fingerprint(["lessons"]);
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
    edit(
      "UPDATE lessons SET name=CAST(zeroblob(19999) || 'a' AS BLOB) WHERE id=1",
    );
    deepStrictEqual(compare(), false);
    copyFileSync(oldPath, nextPath);
    edit("CREATE TABLE optional (id INTEGER PRIMARY KEY)");
    deepStrictEqual(compare(), false);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("compares schedule edits without reusing changed teachers or missing snapshots", () => {
  const dir = mkdtempSync(join(tmpdir(), "schedule-changes-"));
  const oldPath = join(dir, "old.sqlite");
  const nextPath = join(dir, "next.sqlite");
  try {
    const db = new Database(oldPath, { create: true });
    db.run(
      "CREATE TABLE jw_ws_schedule_table_datum_result_scheduleList (store_id INTEGER PRIMARY KEY, lessonId INTEGER, teacherId INTEGER, personId INTEGER, personName TEXT, semester_id TEXT, periods REAL)",
    );
    db.run(
      "INSERT INTO jw_ws_schedule_table_datum_result_scheduleList VALUES (1,10,20,30,'Teacher','461',2)",
    );
    db.close();
    copyFileSync(oldPath, nextPath);
    const next = new Snapshot(nextPath);
    try {
      deepStrictEqual(next.changedScheduleLessons(oldPath), new Set());
      const edit = new Database(nextPath);
      edit.run(
        "UPDATE jw_ws_schedule_table_datum_result_scheduleList SET periods=4",
      );
      deepStrictEqual(next.changedScheduleLessons(oldPath), new Set([10]));
      edit.run(
        "UPDATE jw_ws_schedule_table_datum_result_scheduleList SET personName='New name'",
      );
      deepStrictEqual(next.changedScheduleLessons(oldPath), undefined);
      edit.run(
        "UPDATE jw_ws_schedule_table_datum_result_scheduleList SET personName='Teacher'",
      );
      edit.run("DELETE FROM jw_ws_schedule_table_datum_result_scheduleList");
      deepStrictEqual(next.changedScheduleLessons(oldPath), undefined);
      edit.close();
      deepStrictEqual(
        next.changedScheduleLessons(join(dir, "missing.sqlite")),
        undefined,
      );
    } finally {
      next.close();
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
