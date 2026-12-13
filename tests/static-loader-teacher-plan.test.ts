import { describe, expect, it } from "bun:test";
import { Database } from "bun:sqlite";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { Snapshot } from "../src/static-loader/snapshot";
import { loadTeachers } from "../src/static-loader/teacher-plan";

describe("static teacher plan", () => {
  it("imports and deduplicates teachers found only in schedule rows", () => {
    const dir = mkdtempSync(join(tmpdir(), "schedule-teachers-"));
    const path = join(dir, "snapshot.sqlite");
    const table = "jw_ws_schedule_table_datum_result_scheduleList";
    const db = new Database(path, { create: true });
    try {
      db.exec(
        readFileSync(
          new URL("./fixtures/static-loader-snapshot.sql", import.meta.url),
          "utf8",
        ),
      );
      db.exec(`
          DELETE FROM jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList;
          DELETE FROM "${table}";
          INSERT INTO "${table}" (store_id, lessonId, semester_id, teacherId, personId, personName)
          VALUES (1, 167345, 401, 10915, 210065, '黄大弘'),
                 (2, 167345, 401, 10915, 210065, 'Alternate name');
          CREATE INDEX teacher_names ON "${table}"(personName, teacherId, lessonId, personId, semester_id);
        `);
      const read = () => {
        const snapshot = new Snapshot(path);
        try {
          return loadTeachers(snapshot).teachers;
        } finally {
          snapshot.close();
        }
      };
      expect(read()).toEqual([
        { jwId: 10915, personId: 210065, nameCn: "黄大弘" },
      ]);

      db.exec(
        `DROP INDEX teacher_names; ALTER TABLE "${table}" DROP COLUMN personId;`,
      );
      expect(read()).toEqual([{ jwId: 10915, nameCn: "黄大弘" }]);
      db.exec(`ALTER TABLE "${table}" DROP COLUMN teacherId;`);
      expect(read).toThrow("section jwId 167345 is missing teacherId");
    } finally {
      db.close();
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
