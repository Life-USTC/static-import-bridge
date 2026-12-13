package snapshot

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
)

// ScheduleTable holds all schedule history across semesters.
const ScheduleTable = "jw_ws_schedule_table_datum_result_scheduleList"
const scheduleRooms = ScheduleTable + "_room"

// EachSchedule visits the same semester and store order as EachSemester
// without rescanning both unindexed history tables for every semester.
// The lowest room store ID wins within a parent and normalized semester.
// The callback borrows its row until it returns.
func (d *Database) EachSchedule(ctx context.Context, visit func(Row) error) error {
	return d.EachScheduleIn(ctx, ScheduleScan{}, visit)
}

type ScheduleScan struct {
	Terms []int64
	// SectionOrder requests the write order and a zero-based sectionOrdinal.
	// Leave empty for the semester order used by persisted digests.
	SectionOrder []int64
}

// EachScheduleIn filters the read side as well as the write scope for small
// incremental changes. Empty terms request the complete verified history.
// The callback must copy any row it needs after returning.
func (d *Database) EachScheduleIn(ctx context.Context, scan ScheduleScan, visit func(Row) error) error {
	db := d.db.WithContext(ctx)
	fields, err := d.Fields(ctx, scheduleRooms)
	if err != nil {
		return err
	}
	columns, err := d.Fields(ctx, ScheduleTable)
	if err != nil {
		return err
	}
	// Keep unneeded names, fetch metadata and source period-unit columns
	// out of SQLite's sort and the driver. Archives may omit optional fields.
	var selected []string
	for _, name := range []string{
		"store_id", "semester_id", "lessonId", "scheduleGroupId", "periods", "date", "weekday",
		"startTime", "endTime", "teacherId", "personId", "experiment", "customPlace", "lessonType",
		"weekIndex", "exerciseClass", "roomId",
	} {
		if slices.Contains(columns, name) {
			selected = append(selected, "slot."+name)
		}
	}
	projection := strings.Join(selected, ",")
	reuse := make(Row, len(selected)+2)
	const term = "COALESCE(CAST(slot.semester_id AS INTEGER), 0)"
	slots := db.Table(ScheduleTable + " AS slot")
	if len(scan.SectionOrder) > 0 {
		// Group the bound IDs into one lookup per lesson. SQLite can index
		// this relation for the join instead of rescanning it for every slot.
		order, err := json.Marshal(scan.SectionOrder)
		if err != nil {
			return err
		}
		slots = slots.Joins(`LEFT JOIN (
			SELECT MIN(key) AS ordinal, CAST(value AS INTEGER) AS lesson
			FROM json_each(?) GROUP BY lesson
		) AS position ON position.lesson = CAST(CAST(slot.lessonId AS NUMERIC) AS INTEGER)`, string(order)).
			Order("position.ordinal")
		projection += ", position.ordinal AS sectionOrdinal"
	} else {
		slots = slots.Order(term)
	}
	slots = slots.Order("slot.store_id")
	terms := scan.Terms
	if len(terms) > 0 {
		slots = slots.Where(term+" IN ?", terms)
	}
	if !slices.Contains(fields, "id") {
		return scanQuery(ctx, slots.Select(projection), reuse, visit)
	}
	const roomTerm = "COALESCE(CAST(semester_id AS INTEGER), 0)"
	first := db.Table(scheduleRooms).
		Select("parent_store_id, " + roomTerm + " AS term, MIN(store_id) AS first_id").
		Group("parent_store_id, " + roomTerm)
	if len(terms) > 0 {
		first = first.Where(roomTerm+" IN ?", terms)
	}
	slots = slots.Select(projection+", room.id AS nestedRoomId").
		Joins("LEFT JOIN (?) AS chosen ON chosen.parent_store_id=slot.store_id AND chosen.term="+term, first).
		Joins("LEFT JOIN " + scheduleRooms + ` AS room ON room.store_id=chosen.first_id
            AND room.parent_store_id=slot.store_id
            AND COALESCE(CAST(room.semester_id AS INTEGER), 0)=chosen.term`)
	return scanQuery(ctx, slots, reuse, visit)
}

// EachScheduleTeacher excludes unrelated slot payloads and removes exact
// repeats before they cross the SQLite driver. A teacher can still have
// multiple identities, names or semesters to resolve in the mapper.
// The callback borrows its row until it returns.
func (d *Database) EachScheduleTeacher(ctx context.Context, visit func(Row) error) error {
	columns, err := d.Fields(ctx, ScheduleTable)
	if err != nil {
		return err
	}
	fields := []string{}
	for _, column := range []string{"lessonId", "teacherId", "personName", "semester_id", "personId"} {
		if slices.Contains(columns, column) {
			fields = append(fields, column)
		}
	}
	if len(fields) == 0 {
		return nil
	}
	projection := strings.Join(fields, ",")
	query := d.db.WithContext(ctx).Table(ScheduleTable).Select(projection)
	// Legacy archives need not expose rowid. Their mapper already de-duplicates
	// occurrences in input order, so there is no need to invent a sort key.
	if slices.Contains(columns, "store_id") {
		query = query.Group(projection).Order("MIN(store_id)")
	}
	return scanQuery(ctx, query, make(Row, len(fields)), visit)
}
