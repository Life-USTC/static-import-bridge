package importer

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"

	"gorm.io/gorm"
)

// Cross the insert and link batch boundaries in a single section. Each slot
// has a distinct teaching load so an ID shifted between rows cannot pass.
func TestPostgresScheduleLinkReplay(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	rollback := errors.New("roll back schedule fixture")
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		courses, err := UpsertCourses(tx, []CourseBuild{{JwID: 39001, Code: "LINK", NameCN: "schedule fixture"}}, nil, false)
		if err != nil {
			return err
		}
		section := Section{JwID: 39002, Code: "LINK-1", CourseID: courses[39001]}
		if err := tx.Create(&section).Error; err != nil {
			return err
		}
		sections := map[int64]int64{section.JwID: section.ID}
		teachers, err := UpsertTeachers(tx, []Teacher{{JwID: 39003, NameCN: "first"}, {JwID: 39004, NameCN: "second"}}, nil)
		if err != nil {
			return err
		}
		groups, err := UpsertScheduleGroups(tx, []ScheduleGroup{{JwID: 39005, No: 1, SectionJwID: section.JwID}}, sections)
		if err != nil {
			return err
		}
		checkInsertedSchedules(t, tx, section.ID, groups[39005])
		builds := make([]ScheduleBuild, 1004)
		for i := range builds {
			place := fmt.Sprintf("room-%04d", i)
			period := float64(i) + 0.5
			exercise := i%2 == 0
			builds[i] = ScheduleBuild{
				Schedule:    Schedule{Weekday: 2, WeekIndex: 1, StartTime: 750, EndTime: 835, StartUnit: 1, EndUnit: 1, CustomPlace: &place},
				SectionJwID: section.JwID, GroupJwID: 39005,
				Teachers: []TeacherParticipation{{TeacherJwID: 39003, Periods: &period, ExerciseClass: &exercise}, {TeacherJwID: 39004}},
			}
		}
		// Put the insert boundary between two teachers of the same slot.
		builds[700].Teachers = builds[700].Teachers[:1]
		write := func(db *gorm.DB, rows []ScheduleBuild) error {
			return WriteSchedules(db, rows, sections, groups, nil, teachers, []int64{section.ID})
		}
		type version struct {
			ID              int64
			Place           string
			Teacher         int64
			Periods         *float64
			ExerciseClass   *bool
			ScheduleVersion string
			LinkVersion     string
		}
		type key struct {
			place   string
			teacher int64
		}
		type versions map[key]version
		read := func() versions {
			t.Helper()
			var rows []version
			err := tx.Raw(`SELECT s.id, s."customPlace" AS place, t."B" AS teacher, t.periods, t."exerciseClass" AS exercise_class,
       s.ctid::text AS schedule_version, t.ctid::text AS link_version
       FROM "Schedule" s JOIN "_ScheduleTeachers" t ON t."A"=s.id
       WHERE s."sectionId"=?`, section.ID).Scan(&rows).Error
			if err != nil {
				t.Fatal(err)
			}
			indexed := make(versions, len(rows))
			for _, row := range rows {
				indexed[key{row.Place, row.Teacher}] = row
			}
			if len(indexed) != len(rows) {
				t.Fatal("duplicate schedule membership")
			}
			return indexed
		}
		verify := func(slots []ScheduleBuild) versions {
			t.Helper()
			rows := read()
			want := 0
			for _, slot := range slots {
				for _, teacher := range slot.Teachers {
					k := key{*slot.CustomPlace, teachers[teacher.TeacherJwID]}
					got, ok := rows[k]
					if !ok || !reflect.DeepEqual(got.Periods, teacher.Periods) || !reflect.DeepEqual(got.ExerciseClass, teacher.ExerciseClass) {
						t.Fatalf("incorrect participation for %+v", k)
					}
					want++
				}
			}
			if len(rows) != want {
				t.Fatalf("got %d participants, want %d", len(rows), want)
			}
			return rows
		}
		if err := write(tx, builds[:1003]); err != nil {
			return err
		}
		before := verify(builds[:1003])
		// A range spanning a gap would delete both participants of slot 1.
		// A backwards range would miss the old rows and rewrite them.
		for _, order := range [][]int{{0, 2}, {2, 0}, {2, 1, 0}, {0, 1, 2}} {
			var links []scheduleLinks
			for _, i := range order {
				slot := builds[i]
				id := before[key{*slot.CustomPlace, teachers[39003]}].ID
				links = append(links, scheduleLinks{scheduleID: id, teachers: slot.Teachers})
			}
			if err := reconcileScheduleLinks(tx, links, teachers); err != nil {
				return err
			}
			if !reflect.DeepEqual(before, read()) {
				t.Fatalf("changed schedule or teacher link in replay order %v", order)
			}
		}
		if err := write(tx, builds[:1003]); err != nil {
			return err
		}
		if !reflect.DeepEqual(before, read()) {
			t.Fatal("unchanged schedule or teacher link was rewritten")
		}

		// Remove opposite halves of two pairs, then clear a whole link batch.
		// Keep the other pairs, update one nullable value and add one new slot.
		builds[0].Teachers = builds[0].Teachers[1:]
		builds[1].Teachers = builds[1].Teachers[:1]
		for i := 2; i < 503; i++ {
			builds[i].Teachers = nil
		}
		builds[503].Teachers[0].Periods = nil
		if err := write(tx, builds); err != nil {
			return err
		}
		after := verify(builds)
		for k, row := range after {
			old, found := before[k]
			if !found {
				continue
			}
			if old.ID != row.ID || old.ScheduleVersion != row.ScheduleVersion {
				t.Fatalf("slot changed during teacher update: %+v", k)
			}
			if reflect.DeepEqual(old.Periods, row.Periods) != (old.LinkVersion == row.LinkVersion) {
				t.Fatalf("unexpected link rewrite for %+v", k)
			}
		}

		// Fail after a batch of fresh links has reached PostgreSQL. Rolling
		// back must restore even the old slots removed by the replacement.
		replacement := make([]ScheduleBuild, len(builds))
		for i, slot := range builds {
			place := fmt.Sprintf("replacement-%04d", i)
			slot.CustomPlace = &place
			slot.Teachers = []TeacherParticipation{{TeacherJwID: 39003}, {TeacherJwID: 39004}}
			replacement[i] = slot
		}
		replacement[len(replacement)-1].Teachers[1].TeacherJwID = 999999
		var written int64
		err = tx.Transaction(func(inner *gorm.DB) error {
			failure := write(inner, replacement)
			if err := inner.Table(`"_ScheduleTeachers" AS t`).Joins(`JOIN "Schedule" AS s ON s.id=t."A"`).
				Where(`s."sectionId" = ? AND s."customPlace" LIKE 'replacement-%'`, section.ID).
				Count(&written).Error; err != nil {
				return err
			}
			return failure
		})
		if err == nil || written == 0 {
			t.Fatalf("expected a missing teacher after a completed insert, wrote %d links: %v", written, err)
		}
		var count int64
		if err := tx.Model(&Schedule{}).Where(`"sectionId" = ?`, section.ID).Count(&count).Error; err != nil {
			return err
		}
		if count != int64(len(builds)) || !reflect.DeepEqual(read(), after) {
			t.Fatal("failed import changed schedule membership")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
}
