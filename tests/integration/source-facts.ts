import type { Database } from "bun:sqlite";
import { expect } from "bun:test";
import type { Pool } from "pg";
import source from "../fixtures/static-loader-source.json";

// These are independent readings of the same sanitized school records. Keep
// them separate from the importer mappers so a bad join cannot pass by replay.
const { lesson, assignment, schedules, exam, session } = source;
const section = {
  lessonId: lesson.id,
  section: lesson.code,
  semesterId: lesson.semesterId,
  semesterCode: lesson.semesterCode,
  courseId: lesson.course.id,
  course: lesson.course.code,
  title: lesson.course.cn,
  ...assignment,
};
const examRooms = exam.examRooms.map((room) => ({
  examId: exam.id,
  lessonId: exam.lesson.id,
  examDate: exam.examDate,
  startTime: exam.startTime,
  endTime: exam.endTime,
  ...room,
}));

export function checkSnapshotFacts(db: Database) {
  const rows = (sql: string) => db.query(sql).all();
  expect(
    rows(`
    SELECT l.id AS lessonId, l.code AS section, l.semester_id AS semesterId, term.code AS semesterCode,
           c.id AS courseId, c.code AS course, c.cn AS title,
           a.teacherId, a.name, a.period
    FROM catalog_teach_lesson_list_for_teach l
    JOIN catalog_teach_semester_list term ON term.id=l.semester_id
    JOIN catalog_teach_lesson_list_for_teach_course c ON c.parent_store_id=l.store_id
    JOIN jw_ws_schedule_table_datum_result_lessonList j ON j.id=l.id AND j.semester_id=l.semester_id
    JOIN jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList a
      ON a.parent_store_id=j.store_id
  `),
  ).toEqual([section]);
  expect(
    rows(`
    SELECT s.lessonId, s.scheduleGroupId, s.teacherId, s.date,
           s.startTime, s.endTime, s.periods, r.code AS room
    FROM jw_ws_schedule_table_datum_result_scheduleList s
    LEFT JOIN jw_ws_schedule_table_datum_result_scheduleList_room r
      ON r.parent_store_id=s.store_id
    ORDER BY s.date
  `),
  ).toEqual(schedules);
  expect(
    rows(`
    SELECT e.id AS examId, l.id AS lessonId, e.examDate, e.startTime, e.endTime, r.room, r.count
    FROM catalog_teach_exam_list e
    JOIN catalog_teach_exam_list_lesson l ON l.parent_store_id=e.store_id
    LEFT JOIN catalog_teach_exam_list_examRooms r ON r.parent_store_id=e.store_id
  `),
  ).toEqual(examRooms);
  const sessions = db
    .query(
      "SELECT parent_id, young_id, payload_json FROM young_student_series_items WHERE young_id=?",
    )
    .all(session.id);
  expect(sessions).toEqual([
    {
      parent_id: session.pid,
      young_id: session.id,
      payload_json: JSON.stringify(session),
    },
  ]);
}

export async function checkImportedFacts(pool: Pool) {
  const rows = async (sql: string) => (await pool.query(sql)).rows;
  // The pipeline adds 8,000 unrelated sections to exercise the batch path.
  expect(
    await rows(`
    SELECT (SELECT count(*)::int FROM "Course") AS courses,
           (SELECT count(*)::int FROM "Section") AS sections,
           (SELECT count(*)::int FROM "Teacher") AS teachers,
           (SELECT count(*)::int FROM "TeacherAssignment") AS assignments,
           (SELECT count(*)::int FROM "YoungEvent") AS activities,
           (SELECT count(*)::int FROM "YoungEventOrganizationSource") AS roles
  `),
  ).toEqual([
    {
      courses: 8001,
      sections: 8001,
      teachers: 1,
      assignments: 1,
      activities: 4,
      roles: 4,
    },
  ]);
  expect(
    await rows(`
    SELECT s."jwId" AS "lessonId", s.code AS section, term."jwId" AS "semesterId",
           term.code AS "semesterCode", c."jwId" AS "courseId", c.code AS course, c."nameCn" AS title,
           t."jwId" AS "teacherId", t."nameCn" AS name, a.period
    FROM "SectionTeacher" st
    JOIN "Section" s ON s.id=st."sectionId"
    JOIN "Course" c ON c.id=s."courseId"
    JOIN "Semester" term ON term.id=s."semesterId"
    JOIN "Teacher" t ON t.id=st."teacherId"
    LEFT JOIN "TeacherAssignment" a ON a."sectionId"=s.id AND a."teacherId"=t.id
    WHERE st."retiredAt" IS NULL
  `),
  ).toEqual([section]);
  expect(
    await rows(`
    SELECT s."jwId" AS "lessonId", g."jwId" AS "scheduleGroupId", t."jwId" AS "teacherId",
           p.date::text, p."startTime", p."endTime", p.periods, r.code AS room
    FROM "Schedule" p
    JOIN "Section" s ON s.id=p."sectionId"
    LEFT JOIN "ScheduleGroup" g ON g.id=p."scheduleGroupId" AND g."sectionId"=s.id
    LEFT JOIN "_ScheduleTeachers" link ON link."A"=p.id
    LEFT JOIN "Teacher" t ON t.id=link."B"
    LEFT JOIN "Room" r ON r.id=p."roomId"
    ORDER BY p.date
  `),
  ).toEqual(schedules);
  expect(
    await rows(`
    SELECT e."jwId" AS "examId", s."jwId" AS "lessonId", e."examDate"::text,
           e."startTime", e."endTime", r.room, r.count
    FROM "Exam" e JOIN "Section" s ON s.id=e."sectionId"
    LEFT JOIN "ExamRoom" r ON r."examId"=e.id
  `),
  ).toEqual(examRooms);
  expect(
    await rows(`
    SELECT e."youngId", e.name, e."isActive", e."moduleCode", e.module, e."activityStatusCode",
           e."signupStatusCode", e."rawJson"
    FROM "YoungEvent" e WHERE e."youngId"='fixture-session'
  `),
  ).toEqual([
    {
      youngId: session.id,
      name: session.itemName,
      isActive: false,
      moduleCode: session.module,
      module: "美育",
      activityStatusCode: String(session.itemStatus),
      signupStatusCode: String(session.applyStatus),
      rawJson: session,
    },
  ]);
  const memberships = await rows(`
    SELECT e."youngId", m.role, src."sourceId" AS id, o.name
    FROM "YoungEventOrganizationMember" m
    JOIN "YoungEvent" e ON e.id=m."eventId"
    JOIN "YoungOrganization" o ON o."sourceId"=m."organizationSourceId"
    LEFT JOIN "YoungEventOrganizationSource" src ON src."eventId"=m."eventId"
      AND src.role=m.role AND src."sourceId"=m."organizationSourceId"
    ORDER BY m.role, o."sourceId"
  `);
  expect(memberships).toEqual([
    { youngId: session.id, role: "organizer", id: "club", name: null },
    {
      youngId: session.id,
      role: "organizing_unit",
      id: "college",
      name: session.businessDeptName,
    },
    { youngId: session.id, role: "sponsor", id: "club", name: null },
    {
      youngId: session.id,
      role: "sponsor",
      id: "college",
      name: session.businessDeptName,
    },
  ]);
}
