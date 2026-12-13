package importer

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Schedule struct {
	ID              int64      `gorm:"column:id;primaryKey"`
	Periods         float64    `gorm:"column:periods"`
	Date            *time.Time `gorm:"column:date"`
	Weekday         int64      `gorm:"column:weekday"`
	StartTime       int64      `gorm:"column:startTime"`
	EndTime         int64      `gorm:"column:endTime"`
	Experiment      *string    `gorm:"column:experiment"`
	CustomPlace     *string    `gorm:"column:customPlace"`
	LessonType      *string    `gorm:"column:lessonType"`
	WeekIndex       int64      `gorm:"column:weekIndex"`
	ExerciseClass   *bool      `gorm:"column:exerciseClass"`
	StartUnit       int64      `gorm:"column:startUnit"`
	EndUnit         int64      `gorm:"column:endUnit"`
	RoomID          *int64     `gorm:"column:roomId"`
	SectionID       int64      `gorm:"column:sectionId"`
	ScheduleGroupID int64      `gorm:"column:scheduleGroupId"`
}

func (Schedule) TableName() string { return "Schedule" }

type ScheduleTeacher struct {
	ScheduleID    int64    `gorm:"column:A;primaryKey"`
	TeacherID     int64    `gorm:"column:B;primaryKey"`
	Periods       *float64 `gorm:"column:periods"`
	ExerciseClass *bool    `gorm:"column:exerciseClass"`
}

func (ScheduleTeacher) TableName() string { return "_ScheduleTeachers" }

type TeacherParticipation struct {
	TeacherJwID   int64
	Periods       *float64
	ExerciseClass *bool
}
type ScheduleBuild struct {
	Schedule
	SourcePeriods          *float64
	DateText               string
	SectionJwID, GroupJwID int64
	RoomJwID               *int64
	ExerciseConflict       bool
	Teachers               []TeacherParticipation
}

var periodStarts = []int64{750, 840, 945, 1035, 1125, 1400, 1450, 1555, 1645, 1735, 1930, 2020, 2110}
var periodEnds = []int64{835, 925, 1030, 1120, 1210, 1445, 1535, 1640, 1730, 1820, 2015, 2105, 2155}

func scheduleUnits(start, end int64) (int64, int64) {
	a, b := slices.Index(periodStarts, start), slices.Index(periodEnds, end)
	if a < 0 || b < 0 || a > b {
		return 0, 0
	}
	return int64(a + 1), int64(b + 1)
}

// This key stays in memory. Persisted semester digests use DigestLine.
type scheduleIdentity struct {
	section, group, weekday, start, end, week, room int64
	date, place                                     string
	hasRoom                                         bool
}

func scheduleKey(section, group int64, date string, weekday, start, end int64, place *string, week int64, room *int64) scheduleIdentity {
	key := scheduleIdentity{section: section, group: group, date: date, weekday: weekday, start: start, end: end, week: week}
	if place != nil {
		key.place = *place
	}
	if room != nil {
		key.room, key.hasRoom = *room, true
	}
	return key
}
func (b ScheduleBuild) key() scheduleIdentity {
	return scheduleKey(b.SectionJwID, b.GroupJwID, b.DateText, b.Weekday, b.StartTime, b.EndTime, b.CustomPlace, b.WeekIndex, b.RoomJwID)
}
func MapSchedule(row snapshot.Row, teacher, room *int64) ScheduleBuild {
	start, _ := integer(row["startTime"])
	end, _ := integer(row["endTime"])
	week, _ := integer(row["weekIndex"])
	weekday, _ := integer(row["weekday"])
	section, _ := integer(row["lessonId"])
	group, _ := integer(row["scheduleGroupId"])
	a, b := scheduleUnits(start, end)
	periods := floatPointer(row["periods"])
	count := 0.0
	if periods != nil {
		count = *periods
	}
	var experiment *string
	if row["experiment"] != nil {
		s := fmt.Sprint(row["experiment"])
		experiment = &s
	}
	item := ScheduleBuild{Schedule: Schedule{Periods: count, Date: date(row["date"]), Weekday: weekday, StartTime: start, EndTime: end, Experiment: experiment, CustomPlace: optionalText(row["customPlace"]), LessonType: optionalText(row["lessonType"]), WeekIndex: week, ExerciseClass: boolean(row["exerciseClass"]), StartUnit: a, EndUnit: b}, SourcePeriods: periods, DateText: text(row["date"]), SectionJwID: section, GroupJwID: group, RoomJwID: room, Teachers: []TeacherParticipation{}}
	if item.Date != nil {
		*item.Date = item.Date.UTC()
	}
	if teacher != nil {
		item.Teachers = append(item.Teachers, TeacherParticipation{*teacher, periods, item.ExerciseClass})
	}
	return item
}
func mergeValue[T comparable](old, incoming *T, field string) (*T, error) {
	if old == nil {
		return incoming, nil
	}
	if incoming == nil || *old == *incoming {
		return old, nil
	}
	return nil, fmt.Errorf("conflicting schedule %s", field)
}
func MergeSchedule(old *ScheduleBuild, incoming ScheduleBuild) error {
	if old.key() != incoming.key() {
		return fmt.Errorf("cannot merge distinct schedules")
	}
	if incoming.SourcePeriods != nil && (old.SourcePeriods == nil || *incoming.SourcePeriods > *old.SourcePeriods) {
		old.SourcePeriods = incoming.SourcePeriods
		old.Periods = *incoming.SourcePeriods
	}
	var err error
	if old.Experiment, err = mergeValue(old.Experiment, incoming.Experiment, "experiment"); err != nil {
		return err
	}
	if old.LessonType, err = mergeValue(old.LessonType, incoming.LessonType, "lesson type"); err != nil {
		return err
	}
	if old.ExerciseConflict || (old.ExerciseClass != nil && incoming.ExerciseClass != nil && *old.ExerciseClass != *incoming.ExerciseClass) {
		old.ExerciseConflict = true
		old.ExerciseClass = nil
	} else if old.ExerciseClass == nil {
		old.ExerciseClass = incoming.ExerciseClass
	}
	for _, participant := range incoming.Teachers {
		found := false
		for i := range old.Teachers {
			current := &old.Teachers[i]
			if current.TeacherJwID != participant.TeacherJwID {
				continue
			}
			found = true
			if current.Periods, err = mergeValue(current.Periods, participant.Periods, "teacher periods"); err != nil {
				return err
			}
			if current.ExerciseClass, err = mergeValue(current.ExerciseClass, participant.ExerciseClass, "teacher exercise class"); err != nil {
				return err
			}
			break
		}
		if !found {
			old.Teachers = append(old.Teachers, participant)
		}
	}
	slices.SortFunc(old.Teachers, func(a, b TeacherParticipation) int {
		if a.TeacherJwID < b.TeacherJwID {
			return -1
		}
		if a.TeacherJwID > b.TeacherJwID {
			return 1
		}
		return 0
	})
	return nil
}
func LoadSchedules(ctx context.Context, source *snapshot.Database, imported map[int64]bool) ([]ScheduleBuild, []SectionTeacherPair, error) {
	return readSchedules(ctx, source, imported, snapshot.ScheduleScan{}, nil)
}

const scheduleBatchSections = 500

// The digest pass visits one semester at a time. Writes visit section
// batches in the same order as the original importer, including new IDs
// used by calendar UIDs. Callers must not retain the borrowed rows.
func readSchedules(ctx context.Context, source *snapshot.Database, imported map[int64]bool, scan snapshot.ScheduleScan, visit func(int64, []ScheduleBuild) error) ([]ScheduleBuild, []SectionTeacherPair, error) {
	const lessonTable = "jw_ws_schedule_table_datum_result_lessonList"
	// The digest and reconciliation passes need only teacher identity. A
	// named assignment with no ID is an error only for an imported lesson.
	type assignedTeacher struct {
		teacher, person       int64
		hasTeacher, hasPerson bool
	}
	assignments := map[int64][]assignedTeacher{}
	err := source.EachBorrowed(ctx, lessonTable+"_teacherAssignmentList", func(row snapshot.Row) error {
		parent, ok := integer(row["parent_store_id"])
		if !ok {
			return nil
		}
		teacher, hasTeacher := integer(row["teacherId"])
		if !hasTeacher && text(row["name"]) == "" {
			return nil
		}
		person, hasPerson := integer(row["personId"])
		assignments[parent] = append(assignments[parent], assignedTeacher{teacher, person, hasTeacher, hasPerson})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	type personKey struct{ section, person int64 }
	people := map[personKey]int64{}
	pairs := []SectionTeacherPair{}
	pairSeen := map[SectionTeacherPair]bool{}
	addPair := func(section, teacher int64) {
		pair := SectionTeacherPair{section, teacher}
		if !pairSeen[pair] {
			pairSeen[pair] = true
			pairs = append(pairs, pair)
		}
	}
	var totalLessons, importedLessons int64
	var assignmentPairs []SectionTeacherPair
	err = source.EachBorrowed(ctx, lessonTable, func(lesson snapshot.Row) error {
		totalLessons++
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent || !imported[section] {
			return nil
		}
		importedLessons++
		for _, row := range assignments[parent] {
			if !row.hasTeacher {
				return fmt.Errorf("named assignment has no teacher identity")
			}
			teacher := row.teacher
			assignmentPairs = append(assignmentPairs, SectionTeacherPair{section, teacher})
			if !row.hasPerson {
				continue
			}
			key := personKey{section, row.person}
			if old, exists := people[key]; exists && old != teacher {
				return fmt.Errorf("person maps to multiple teachers in section %d", section)
			}
			people[key] = teacher
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	// Estimate initial capacity from the imported share of lessons. Multiple
	// teachers can share one slot, and lesson sizes vary.
	count, err := source.RowCount(ctx, snapshot.ScheduleTable)
	if err != nil {
		return nil, nil, err
	}
	capacity := count / max(totalLessons, 1) * importedLessons
	if visit != nil {
		capacity = min(capacity, 32768)
	}
	var group int64
	byKey := make(map[scheduleIdentity]int, capacity)
	result := make([]ScheduleBuild, 0, capacity)
	err = source.EachScheduleIn(ctx, scan, func(row snapshot.Row) error {
		section, ok := integer(row["lessonId"])
		if !ok || !imported[section] {
			return nil
		}
		if visit != nil {
			next, _ := integer(row["semester_id"])
			if len(scan.SectionOrder) > 0 {
				ordinal, ok := integer(row["sectionOrdinal"])
				if !ok || ordinal < 0 || ordinal >= int64(len(scan.SectionOrder)) || scan.SectionOrder[ordinal] != section {
					return fmt.Errorf("unresolved schedule section order")
				}
				next = ordinal / scheduleBatchSections
			}
			if len(result) > 0 && next != group {
				if err := visit(group, result); err != nil {
					return err
				}
				clear(byKey)
				clear(result)
				result = result[:0]
			}
			group = next
		}
		if _, ok := integer(row["scheduleGroupId"]); !ok {
			return fmt.Errorf("schedule has no group identity")
		}
		room := intPointer(row["nestedRoomId"])
		if room == nil {
			room = intPointer(row["roomId"])
		}
		teacher := intPointer(row["teacherId"])
		person := intPointer(row["personId"])
		if teacher == nil && person != nil {
			if id, exists := people[personKey{section, *person}]; exists {
				teacher = &id
			}
		}
		if person != nil && teacher == nil {
			return fmt.Errorf("schedule person did not resolve to teacher")
		}
		if teacher != nil {
			addPair(section, *teacher)
		}
		item := MapSchedule(row, teacher, room)
		key := item.key()
		if i, exists := byKey[key]; exists {
			return MergeSchedule(&result[i], item)
		}
		byKey[key] = len(result)
		result = append(result, item)
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if visit != nil && len(result) > 0 {
		if err := visit(group, result); err != nil {
			return nil, nil, err
		}
		result = nil
	}
	// The original source visits lessons in ascending ID order. Preserve the
	// first appearance of each teacher within a lesson for SectionTeacher IDs
	// used as comment targets. Assignment-only teachers follow participants.
	slices.SortStableFunc(pairs, func(a, b SectionTeacherPair) int {
		return cmp.Compare(a.SectionJwID, b.SectionJwID)
	})
	for _, pair := range assignmentPairs {
		addPair(pair.SectionJwID, pair.TeacherJwID)
	}
	return result, pairs, nil
}

var scheduleColumns = []string{"periods", "date", "weekday", "startTime", "endTime", "experiment", "customPlace", "lessonType", "weekIndex", "exerciseClass", "startUnit", "endUnit", "roomId", "sectionId", "scheduleGroupId"}

func (s Schedule) key() scheduleIdentity {
	day := ""
	if s.Date != nil {
		day = s.Date.UTC().Format("2006-01-02")
	}
	return scheduleKey(s.SectionID, s.ScheduleGroupID, day, s.Weekday, s.StartTime, s.EndTime, s.CustomPlace, s.WeekIndex, s.RoomID)
}

// WriteSchedules reconciles complete section scopes and retains IDs for
// unchanged logical slots. Keep only indexes into the merged plan here.
func WriteSchedules(tx *gorm.DB, builds []ScheduleBuild, sections, groups, rooms, teachers map[int64]int64, scope []int64) error {
	return scheduleWriter{tx: tx, sections: sections, groups: groups, rooms: rooms, teachers: teachers}.write(builds, scope)
}

type scheduleWriter struct {
	tx                                *gorm.DB
	sections, groups, rooms, teachers map[int64]int64
	emptyAtStart                      bool
}

func (w scheduleWriter) write(builds []ScheduleBuild, scope []int64) error {
	bySection := make(map[int64][]int, len(scope))
	for i := range builds {
		id, ok := w.sections[builds[i].SectionJwID]
		if !ok {
			return fmt.Errorf("unresolved schedule section")
		}
		bySection[id] = append(bySection[id], i)
	}
	for ids := range slices.Chunk(scope, scheduleBatchSections) {
		if err := w.writeScope(builds, bySection, ids); err != nil {
			return err
		}
	}
	return nil
}

type scheduleLinks struct {
	scheduleID int64
	teachers   []TeacherParticipation
}

func (w scheduleWriter) writeScope(builds []ScheduleBuild, bySection map[int64][]int, ids []int64) error {
	tx := w.tx
	var existing []Schedule
	if !w.emptyAtStart {
		if err := tx.Where(`"sectionId" IN ?`, ids).Find(&existing).Error; err != nil {
			return err
		}
	}
	oldByKey := make(map[scheduleIdentity]*Schedule, len(existing))
	var stale []int64
	for i := range existing {
		row := &existing[i]
		key := row.key()
		if _, found := oldByKey[key]; found {
			stale = append(stale, row.ID)
		} else {
			oldByKey[key] = row
		}
	}
	var expected int
	if w.emptyAtStart {
		for _, id := range ids {
			expected += len(bySection[id])
		}
	}
	inserts := make([]Schedule, 0, expected)
	newLinks := make([]scheduleLinks, 0, expected)
	var updates []Schedule
	currentLinks := make([]scheduleLinks, 0, len(existing))
	for _, sectionID := range ids {
		for _, i := range bySection[sectionID] {
			build := &builds[i]
			row := build.Schedule
			row.ID = 0
			row.SectionID = sectionID
			group, ok := w.groups[build.GroupJwID]
			if !ok {
				return fmt.Errorf("unresolved schedule group")
			}
			row.ScheduleGroupID = group
			var err error
			row.RoomID, err = referenceID(w.rooms, build.RoomJwID, "room")
			if err != nil {
				return err
			}
			key := scheduleKey(sectionID, group, build.DateText, row.Weekday, row.StartTime, row.EndTime, row.CustomPlace, row.WeekIndex, row.RoomID)
			old := oldByKey[key]
			if old == nil {
				inserts = append(inserts, row)
				newLinks = append(newLinks, scheduleLinks{teachers: build.Teachers})
				continue
			}
			delete(oldByKey, key)
			row.ID = old.ID
			currentLinks = append(currentLinks, scheduleLinks{scheduleID: row.ID, teachers: build.Teachers})
			if !reflect.DeepEqual(row, *old) {
				updates = append(updates, row)
			}
		}
	}
	for _, row := range oldByKey {
		stale = append(stale, row.ID)
	}
	for batch := range slices.Chunk(stale, 1000) {
		if err := tx.Where("id IN ?", batch).Delete(&Schedule{}).Error; err != nil {
			return err
		}
	}
	if len(updates) > 0 {
		update := clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns(scheduleColumns)}
		if err := tx.Clauses(update).CreateInBatches(&updates, 500).Error; err != nil {
			return err
		}
	}
	if len(inserts) > 0 {
		// GORM populates generated IDs on the inserted slice. Bind the new
		// links directly instead of fetching and rematching every schedule.
		if err := tx.CreateInBatches(&inserts, 1000).Error; err != nil {
			return err
		}
		for i := range inserts {
			if inserts[i].ID == 0 {
				return fmt.Errorf("schedule insert returned no ID")
			}
			newLinks[i].scheduleID = inserts[i].ID
		}
		if err := insertScheduleLinks(tx, newLinks, w.teachers); err != nil {
			return err
		}
	}
	return reconcileScheduleLinks(tx, currentLinks, w.teachers)
}

func (p TeacherParticipation) link(scheduleID int64, teachers map[int64]int64) (ScheduleTeacher, error) {
	id, ok := teachers[p.TeacherJwID]
	if !ok {
		return ScheduleTeacher{}, fmt.Errorf("unresolved schedule teacher")
	}
	return ScheduleTeacher{scheduleID, id, p.Periods, p.ExerciseClass}, nil
}

// New slots need no read or conflict handling. Fill each insert by link
// count, even when one slot has several teachers and the next has none.
func insertScheduleLinks(tx *gorm.DB, links []scheduleLinks, teachers map[int64]int64) error {
	const batchSize = 1500
	rows := make([]ScheduleTeacher, 0, min(len(links), batchSize))
	for _, slot := range links {
		for _, participant := range slot.teachers {
			row, err := participant.link(slot.scheduleID, teachers)
			if err != nil {
				return err
			}
			rows = append(rows, row)
			if len(rows) == batchSize {
				if err := tx.Create(&rows).Error; err != nil {
					return err
				}
				rows = rows[:0]
			}
		}
	}
	if len(rows) > 0 {
		return tx.Create(&rows).Error
	}
	return nil
}

// Retained slots are reconciled by complete slot, including all of their old
// participants. Compare both nullable values before sending an update.
func reconcileScheduleLinks(tx *gorm.DB, links []scheduleLinks, teachers map[int64]int64) error {
	type pair struct{ scheduleID, teacherID int64 }
	for batch := range slices.Chunk(links, 1000) {
		ids := make([]int64, len(batch))
		consecutive := true
		for i, slot := range batch {
			ids[i] = slot.scheduleID
			if i > 0 && (ids[i] <= ids[i-1] || ids[i] != ids[i-1]+1) {
				consecutive = false
			}
		}
		// A bounded index range avoids a table scan for long IN lists just
		// after bulk loading. A gap must never expose another slot to deletion.
		var query *gorm.DB
		if consecutive {
			query = tx.Where(`"A" BETWEEN ? AND ?`, ids[0], ids[len(ids)-1])
		} else {
			query = tx.Where(`"A" IN ?`, ids)
		}
		var rows []ScheduleTeacher
		if err := query.Find(&rows).Error; err != nil {
			return err
		}
		previous := make(map[pair]ScheduleTeacher, len(rows))
		for _, row := range rows {
			previous[pair{row.ScheduleID, row.TeacherID}] = row
		}
		var records []ScheduleTeacher
		for _, slot := range batch {
			for _, participant := range slot.teachers {
				row, err := participant.link(slot.scheduleID, teachers)
				if err != nil {
					return err
				}
				key := pair{row.ScheduleID, row.TeacherID}
				old, found := previous[key]
				delete(previous, key)
				if !found || !reflect.DeepEqual(old, row) {
					records = append(records, row)
				}
			}
		}
		var stale []ScheduleTeacher
		for _, row := range previous {
			stale = append(stale, row)
		}
		for rows := range slices.Chunk(stale, 500) {
			if err := tx.Delete(&rows).Error; err != nil {
				return err
			}
		}
		if len(records) > 0 {
			update := clause.OnConflict{
				Columns:   []clause.Column{{Name: "A"}, {Name: "B"}},
				DoUpdates: clause.AssignmentColumns([]string{"periods", "exerciseClass"}),
			}
			if err := tx.Clauses(update).CreateInBatches(&records, 500).Error; err != nil {
				return err
			}
		}
	}
	return nil
}
