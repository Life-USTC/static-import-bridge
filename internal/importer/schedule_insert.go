package importer

import (
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"gorm.io/gorm"
)

// GORM expands a slice into scalar placeholders. Wrap the driver's array
// codec so each column is one parameter, including any null elements.
type boundColumn[T any] struct{ pgtype.FlatArray[T] }

func bindColumn[R, T any](rows []R, field func(*R) T) boundColumn[T] {
	values := make([]T, len(rows))
	for i := range rows {
		values[i] = field(&rows[i])
	}
	return boundColumn[T]{values}
}

// Use the same fixed columns as schedule updates. Insert in input order to
// preserve ID allocation, then match returned rows by their business keys.
var scheduleInsertFields = `"` + strings.Join(scheduleColumns, `","`) + `"`
var insertScheduleSQL = `INSERT INTO "Schedule" (` + scheduleInsertFields + `)
	SELECT ` + scheduleInsertFields + `
	FROM unnest(?::double precision[], ?::date[], ?::integer[], ?::integer[], ?::integer[],
	            ?::text[], ?::text[], ?::text[], ?::integer[], ?::boolean[],
	            ?::integer[], ?::integer[], ?::integer[], ?::integer[], ?::integer[])
	WITH ORDINALITY AS input(` + scheduleInsertFields + `, pos)
	ORDER BY pos
	RETURNING id, "sectionId", "scheduleGroupId", date, weekday, "startTime", "endTime",
	          "customPlace", "weekIndex", "roomId"`

func insertSchedules(tx *gorm.DB, rows []Schedule) error {
	pending := make(map[scheduleIdentity]*Schedule, min(len(rows), 1000))
	for batch := range slices.Chunk(rows, 1000) {
		clear(pending) // The single-row fallback leaves keys behind.
		for i := range batch {
			pending[batch[i].key()] = &batch[i]
		}
		if len(pending) != len(batch) {
			// Two original dates can normalize to the same stored day. A
			// single-row insert keeps each ID unambiguous in this rare case.
			if err := tx.CreateInBatches(&batch, 1).Error; err != nil {
				return err
			}
			continue
		}
		result, err := tx.Raw(insertScheduleSQL,
			bindColumn(batch, func(s *Schedule) float64 { return s.Periods }),
			bindColumn(batch, func(s *Schedule) *time.Time { return s.Date }),
			bindColumn(batch, func(s *Schedule) int64 { return s.Weekday }),
			bindColumn(batch, func(s *Schedule) int64 { return s.StartTime }),
			bindColumn(batch, func(s *Schedule) int64 { return s.EndTime }),
			bindColumn(batch, func(s *Schedule) *string { return s.Experiment }),
			bindColumn(batch, func(s *Schedule) *string { return s.CustomPlace }),
			bindColumn(batch, func(s *Schedule) *string { return s.LessonType }),
			bindColumn(batch, func(s *Schedule) int64 { return s.WeekIndex }),
			bindColumn(batch, func(s *Schedule) *bool { return s.ExerciseClass }),
			bindColumn(batch, func(s *Schedule) int64 { return s.StartUnit }),
			bindColumn(batch, func(s *Schedule) int64 { return s.EndUnit }),
			bindColumn(batch, func(s *Schedule) *int64 { return s.RoomID }),
			bindColumn(batch, func(s *Schedule) int64 { return s.SectionID }),
			bindColumn(batch, func(s *Schedule) int64 { return s.ScheduleGroupID }),
		).Rows()
		if err != nil {
			return err
		}
		if err := assignScheduleIDs(result, pending); err != nil {
			return err
		}
	}
	return nil
}

var (
	errUnexpectedSchedule = errors.New("unexpected schedule identity after insert")
	errMissingSchedule    = errors.New("schedule insert returned incomplete identities")
)

func assignScheduleIDs(result *sql.Rows, pending map[scheduleIdentity]*Schedule) error {
	defer result.Close()
	var row Schedule
	for result.Next() {
		if err := result.Scan(&row.ID, &row.SectionID, &row.ScheduleGroupID, &row.Date, &row.Weekday,
			&row.StartTime, &row.EndTime, &row.CustomPlace, &row.WeekIndex, &row.RoomID); err != nil {
			return err
		}
		key := row.key()
		target := pending[key]
		if row.ID <= 0 || target == nil {
			return errUnexpectedSchedule
		}
		target.ID = row.ID
		delete(pending, key)
	}
	if err := result.Err(); err != nil {
		return err
	}
	if len(pending) != 0 {
		return errMissingSchedule
	}
	return nil
}

func insertLinkBatch(tx *gorm.DB, rows []ScheduleTeacher) error {
	if len(rows) == 0 {
		return nil
	}
	result := tx.Exec(`INSERT INTO "_ScheduleTeachers" ("A","B",periods,"exerciseClass")
		SELECT * FROM unnest(?::integer[], ?::integer[], ?::double precision[], ?::boolean[])`,
		bindColumn(rows, func(r *ScheduleTeacher) int64 { return r.ScheduleID }),
		bindColumn(rows, func(r *ScheduleTeacher) int64 { return r.TeacherID }),
		bindColumn(rows, func(r *ScheduleTeacher) *float64 { return r.Periods }),
		bindColumn(rows, func(r *ScheduleTeacher) *bool { return r.ExerciseClass }),
	)
	if result.Error != nil {
		return result.Error
	}
	if result.RowsAffected != int64(len(rows)) {
		return errors.New("incomplete schedule teacher insert")
	}
	return nil
}
