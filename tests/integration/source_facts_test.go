package integration

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"testing"
	"time"
)

// These expectations come from the sanitized records, independently of the
// production mappings. Query both sides of the bridge to catch incorrect joins.
type row = map[string]any
type facts struct {
	Section   row
	Schedules []row
	ExamRooms []row
	Session   row
}

func sourceFacts(t *testing.T) facts {
	t.Helper()
	data, err := os.ReadFile("../fixtures/static-loader-source.json")
	must(t, err)
	var source struct {
		Lesson struct {
			ID           int
			Code         string
			SemesterID   int
			SemesterCode string
			Course       struct {
				ID       int
				Code, CN string
			}
		}
		Assignment row
		Schedules  []row
		Exam       struct {
			ID                 int
			Lesson             struct{ ID int }
			ExamDate           string
			StartTime, EndTime int
			ExamRooms          []row
		}
		Session row
	}
	must(t, json.Unmarshal(data, &source))
	l, e := source.Lesson, source.Exam
	section := row{"lessonId": l.ID, "section": l.Code, "semesterId": l.SemesterID, "semesterCode": l.SemesterCode,
		"courseId": l.Course.ID, "course": l.Course.Code, "title": l.Course.CN}
	maps.Copy(section, source.Assignment)
	for _, r := range e.ExamRooms {
		maps.Copy(r, row{"examId": e.ID, "lessonId": e.Lesson.ID, "examDate": e.ExamDate, "startTime": e.StartTime, "endTime": e.EndTime})
	}
	return facts{section, source.Schedules, e.ExamRooms, source.Session}
}

func checkRows(t *testing.T, db *sql.DB, query string, want []row) {
	t.Helper()
	rows, err := db.QueryContext(t.Context(), query)
	must(t, err)
	defer rows.Close()
	names, err := rows.Columns()
	must(t, err)
	var got []row
	for rows.Next() {
		fields := make([]any, len(names))
		targets := make([]any, len(names))
		for i := range fields {
			targets[i] = &fields[i]
		}
		must(t, rows.Scan(targets...))
		result := row{}
		for i, name := range names {
			value := fields[i]
			// pgx returns JSON and JSONB as bytes. Preserve JSON number
			// precision by comparing the large identifier as a text projection.
			if payload, ok := value.([]byte); ok {
				must(t, json.Unmarshal(payload, &value))
			}
			if stamp, ok := value.(time.Time); ok {
				value = stamp.UTC()
			}
			result[name] = value
		}
		got = append(got, result)
	}
	must(t, rows.Err())
	actual, err := json.Marshal(got)
	must(t, err)
	expected, err := json.Marshal(want)
	must(t, err)
	if !bytes.Equal(actual, expected) {
		t.Fatalf("%s\ngot %s\nwant %s", query, actual, expected)
	}
}

func (f facts) checkSnapshot(t *testing.T, db *sql.DB, payload string) {
	t.Helper()
	checkRows(t, db, `
    SELECT l.id AS lessonId, l.code AS section, l.semester_id AS semesterId, term.code AS semesterCode,
           c.id AS courseId, c.code AS course, c.cn AS title,
           a.teacherId, a.name, a.period
    FROM catalog_teach_lesson_list_for_teach l
    JOIN catalog_teach_semester_list term ON term.id=l.semester_id
    JOIN catalog_teach_lesson_list_for_teach_course c ON c.parent_store_id=l.store_id
    JOIN jw_ws_schedule_table_datum_result_lessonList j ON j.id=l.id AND j.semester_id=l.semester_id
    JOIN jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList a
      ON a.parent_store_id=j.store_id`, []row{f.Section})
	checkRows(t, db, `
    SELECT s.lessonId, s.scheduleGroupId, s.teacherId, s.date,
           s.startTime, s.endTime, s.periods, r.code AS room
    FROM jw_ws_schedule_table_datum_result_scheduleList s
    LEFT JOIN jw_ws_schedule_table_datum_result_scheduleList_room r
      ON r.parent_store_id=s.store_id
    ORDER BY s.date`, f.Schedules)
	checkRows(t, db, `
    SELECT e.id AS examId, l.id AS lessonId, e.examDate, e.startTime, e.endTime, r.room, r.count
    FROM catalog_teach_exam_list e
    JOIN catalog_teach_exam_list_lesson l ON l.parent_store_id=e.store_id
    LEFT JOIN catalog_teach_exam_list_examRooms r ON r.parent_store_id=e.store_id`, f.ExamRooms)
	checkRows(t, db, `SELECT parent_id,young_id,payload_json FROM young_student_series_items WHERE young_id='fixture-session'`,
		[]row{{"parent_id": f.Session["pid"], "young_id": f.Session["id"], "payload_json": payload}})
}

func (f facts) checkImported(t *testing.T, db *sql.DB) {
	t.Helper()
	checkRows(t, db, `
    SELECT (SELECT count(*)::int FROM "Course") AS courses,
           (SELECT count(*)::int FROM "Section") AS sections,
           (SELECT count(*)::int FROM "Teacher") AS teachers,
           (SELECT count(*)::int FROM "TeacherAssignment") AS assignments,
           (SELECT count(*)::int FROM "YoungEvent") AS activities,
           (SELECT count(*)::int FROM "YoungEventOrganizationSource") AS roles`, []row{{"courses": 8001, "sections": 8001, "teachers": 1, "assignments": 1, "activities": 4, "roles": 4}})
	checkRows(t, db, `
    SELECT s."jwId" AS "lessonId", s.code AS section, term."jwId" AS "semesterId",
           term.code AS "semesterCode", c."jwId" AS "courseId", c.code AS course, c."nameCn" AS title,
           t."jwId" AS "teacherId", t."nameCn" AS name, a.period
    FROM "SectionTeacher" st
    JOIN "Section" s ON s.id=st."sectionId"
    JOIN "Course" c ON c.id=s."courseId"
    JOIN "Semester" term ON term.id=s."semesterId"
    JOIN "Teacher" t ON t.id=st."teacherId"
    LEFT JOIN "TeacherAssignment" a ON a."sectionId"=s.id AND a."teacherId"=t.id
    WHERE st."retiredAt" IS NULL`, []row{f.Section})
	checkRows(t, db, `
    SELECT s."jwId" AS "lessonId", g."jwId" AS "scheduleGroupId", t."jwId" AS "teacherId",
           p.date::text, p."startTime", p."endTime", p.periods, r.code AS room
    FROM "Schedule" p
    JOIN "Section" s ON s.id=p."sectionId"
    LEFT JOIN "ScheduleGroup" g ON g.id=p."scheduleGroupId" AND g."sectionId"=s.id
    LEFT JOIN "_ScheduleTeachers" link ON link."A"=p.id
    LEFT JOIN "Teacher" t ON t.id=link."B"
    LEFT JOIN "Room" r ON r.id=p."roomId"
    ORDER BY p.date`, f.Schedules)
	checkRows(t, db, `
    SELECT e."jwId" AS "examId", s."jwId" AS "lessonId", e."examDate"::text,
           e."startTime", e."endTime", r.room, r.count
    FROM "Exam" e JOIN "Section" s ON s.id=e."sectionId"
    LEFT JOIN "ExamRoom" r ON r."examId"=e.id`, f.ExamRooms)
	s := f.Session
	checkRows(t, db, `
    SELECT e."youngId", e.name, e."isActive", e."moduleCode", e.module, e."activityStatusCode",
           e."signupStatusCode", e."rawJson"
    FROM "YoungEvent" e WHERE e."youngId"='fixture-session'`, []row{{"youngId": s["id"], "name": s["itemName"], "isActive": false,
		"moduleCode": s["module"], "module": "美育", "activityStatusCode": fmt.Sprint(s["itemStatus"]),
		"signupStatusCode": fmt.Sprint(s["applyStatus"]), "rawJson": s}})
	checkRows(t, db, `
    SELECT e."youngId", m.role, src."sourceId" AS id, o.name
    FROM "YoungEventOrganizationMember" m
    JOIN "YoungEvent" e ON e.id=m."eventId"
    JOIN "YoungOrganization" o ON o."sourceId"=m."organizationSourceId"
    LEFT JOIN "YoungEventOrganizationSource" src ON src."eventId"=m."eventId"
      AND src.role=m.role AND src."sourceId"=m."organizationSourceId"
    ORDER BY m.role, o."sourceId"`, []row{
		{"youngId": s["id"], "role": "organizer", "id": "club", "name": nil},
		{"youngId": s["id"], "role": "organizing_unit", "id": "college", "name": s["businessDeptName"]},
		{"youngId": s["id"], "role": "sponsor", "id": "club", "name": nil},
		{"youngId": s["id"], "role": "sponsor", "id": "college", "name": s["businessDeptName"]},
	})
}

func (f facts) checkObservations(t *testing.T, db *sql.DB, sourceTime, activeTime time.Time, bigID string) {
	t.Helper()
	checkRows(t, db, `
      SELECT "isActive", "limitNum", "rawJson"->'canSubmitWork' AS "canSubmitWork",
             "moduleCode", module, "rawJson"->>'module_dictText' AS "rawModuleLabel",
             "rawJson"->'itemLimitNum' AS "rawLimit",
             "rawJson"->'nested' AS nested,
             "rawJson"->>'bigIdentifier' AS "bigIdentifier"
      FROM "YoungEvent" WHERE "youngId"='fixture-young'`, []row{{"isActive": true, "moduleCode": "d", "module": "德育", "rawModuleLabel": "德",
		"limitNum": 8, "canSubmitWork": false, "rawLimit": 8, "nested": row{"values": []any{}}, "bigIdentifier": bigID}})
	checkRows(t, db, `
      SELECT name, "isActive", "moduleCode", module FROM "YoungEvent"
      WHERE "youngId"='fixture-title-history'`, []row{{"name": "Title search only", "isActive": false, "moduleCode": "z", "module": "智育"}})
	checkRows(t, db, `
      SELECT observation.source, event."youngId", observation."sourceEndpoint",
             observation."observedAt", observation.payload->>'bigIdentifier' AS "bigIdentifier",
             observation.payload->>'module' AS "sourceModule"
      FROM "YoungEventObservation" observation JOIN "YoungEvent" event ON event.id=observation."eventId"
      ORDER BY observation.source`, []row{
		{"source": "active", "youngId": "fixture-young", "sourceEndpoint": youngURL + "/mobile/item/enrolmentList",
			"observedAt": activeTime, "bigIdentifier": bigID, "sourceModule": "d"},
		{"source": "ended", "youngId": "fixture-young", "sourceEndpoint": youngURL + "/mobile/item/endList",
			"observedAt": sourceTime, "bigIdentifier": nil, "sourceModule": "l"},
		{"source": "series", "youngId": "fixture-session", "sourceEndpoint": youngURL + "/item/scItem/selectSignChirdItem",
			"observedAt": sourceTime, "bigIdentifier": nil, "sourceModule": f.Session["module"]},
		{"source": "title-search", "youngId": "fixture-title-history", "sourceEndpoint": youngURL + "/mobile/item/endList",
			"observedAt": sourceTime, "bigIdentifier": nil, "sourceModule": "z"},
	})
}
