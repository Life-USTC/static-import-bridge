package importer

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"gorm.io/gorm"
)

// Run inside the restricted schedule replay fixture. Each failed identity
// check rolls back a savepoint so the next case starts with an empty section.
func checkInsertedSchedules(t *testing.T, tx *gorm.DB, section, group int64) {
	t.Helper()
	if err := insertSchedules(tx, nil); err != nil {
		t.Fatal(err)
	}
	if err := insertLinkBatch(tx, nil); err != nil {
		t.Fatal(err)
	}
	for _, zone := range []string{"Pacific/Kiritimati", "America/St_Johns"} {
		err := tx.Transaction(func(db *gorm.DB) error {
			if err := db.Exec("SELECT set_config('TimeZone', ?, true)", zone).Error; err != nil {
				return err
			}
			day := time.Date(2024, time.February, 29, 0, 0, 0, 0, time.UTC)
			experiment, place, lesson := "实验", `{东区, "A"\B}`, "NULL"
			exercise := false
			rows := []Schedule{
				{SectionID: section, ScheduleGroupID: group, Periods: 1.5, Weekday: 4, WeekIndex: 2,
					StartTime: 750, EndTime: 835, StartUnit: 1, EndUnit: 1, Date: &day, Experiment: &experiment,
					CustomPlace: &place, LessonType: &lesson, ExerciseClass: &exercise},
				{SectionID: section, ScheduleGroupID: group, WeekIndex: 3},
			}
			if err := insertSchedules(db, rows); err != nil {
				return err
			}
			// Distinct raw records can have the same stored key. Keep their
			// assigned IDs separate even when the teacher lists differ.
			repeated := []Schedule{rows[1], rows[1]}
			repeated[0].ID, repeated[1].ID = 0, 0
			repeated[0].Periods, repeated[1].Periods = 2, 3
			if err := insertSchedules(db, repeated); err != nil {
				return err
			}
			var stored []Schedule
			if err := db.Where(`"sectionId" = ?`, section).Order("id").Find(&stored).Error; err != nil {
				return err
			}
			if !reflect.DeepEqual(stored, append(rows, repeated...)) {
				t.Fatalf("%s changed the inserted schedule fields or ID order", zone)
			}

			// Deliver the returned identities in reverse, then introduce an
			// unexpected row and require the entire write to roll back.
			first, second := rows[0], rows[1]
			match := func(ids ...int64) error {
				first.ID, second.ID = 0, 0
				result, err := db.Raw(`SELECT id, "sectionId", "scheduleGroupId", date, weekday,
					"startTime", "endTime", "customPlace", "weekIndex", "roomId"
					FROM "Schedule" WHERE id IN ? ORDER BY id DESC`, ids).Rows()
				if err != nil {
					return err
				}
				return assignScheduleIDs(result, map[scheduleIdentity]*Schedule{
					first.key(): &first, second.key(): &second,
				})
			}
			if err := match(rows[0].ID, rows[1].ID); err != nil {
				return err
			}
			if first.ID != rows[0].ID || second.ID != rows[1].ID {
				t.Fatal("assigned schedule IDs by result order")
			}
			if err := match(rows[0].ID); !errors.Is(err, errMissingSchedule) {
				t.Fatalf("expected a missing schedule, got %v", err)
			}
			if err := match(rows[1].ID, repeated[0].ID); !errors.Is(err, errUnexpectedSchedule) {
				t.Fatalf("expected a duplicate schedule, got %v", err)
			}
			first.WeekIndex++
			return match(rows[0].ID, rows[1].ID)
		})
		if !errors.Is(err, errUnexpectedSchedule) {
			t.Fatalf("expected an identity mismatch, got %v", err)
		}
		var remaining int64
		if err := tx.Model(&Schedule{}).Where(`"sectionId" = ?`, section).Count(&remaining).Error; err != nil || remaining != 0 {
			t.Fatalf("identity mismatch left %d schedules (%v)", remaining, err)
		}
	}
}
