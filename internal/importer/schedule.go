package importer

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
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
func scheduleKey(section, group int64, date string, weekday, start, end int64, place *string, week int64, room *int64) string {
	fields := []string{strconv.FormatInt(section, 10), strconv.FormatInt(group, 10), date, strconv.FormatInt(weekday, 10), strconv.FormatInt(start, 10), strconv.FormatInt(end, 10), "", strconv.FormatInt(week, 10), ""}
	if place != nil {
		fields[6] = *place
	}
	if room != nil {
		fields[8] = strconv.FormatInt(*room, 10)
	}
	return strings.Join(fields, "|")
}
func (b ScheduleBuild) key() string {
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
		utc := item.Date.UTC()
		item.Date = &utc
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
	const lessonTable = "jw_ws_schedule_table_datum_result_lessonList"
	assignments, err := groupedRows(ctx, source, lessonTable+"_teacherAssignmentList")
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
	err = source.Each(ctx, lessonTable, func(lesson snapshot.Row) error {
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent || !imported[section] {
			return nil
		}
		for _, row := range assignments[parent] {
			teacher, hasTeacher := integer(row["teacherId"])
			if text(row["name"]) != "" && !hasTeacher {
				return fmt.Errorf("named assignment has no teacher identity")
			}
			person, hasPerson := integer(row["personId"])
			if !hasTeacher || !hasPerson {
				continue
			}
			key := personKey{section, person}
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
	const table = "jw_ws_schedule_table_datum_result_scheduleList"
	semesters, err := source.Semesters(ctx, table)
	if err != nil {
		return nil, nil, err
	}
	roomSemesters, err := source.Semesters(ctx, table+"_room")
	if err != nil {
		return nil, nil, err
	}
	semesters = append(semesters, roomSemesters...)
	slices.Sort(semesters)
	semesters = slices.Compact(semesters)
	byKey := map[string]*ScheduleBuild{}
	order := []string{}
	for _, semester := range semesters {
		rooms := map[int64]snapshot.Row{}
		if err = source.EachSemester(ctx, table+"_room", semester, func(row snapshot.Row) error {
			if parent, ok := integer(row["parent_store_id"]); ok {
				if _, exists := rooms[parent]; !exists {
					rooms[parent] = row
				}
			}
			return nil
		}); err != nil {
			return nil, nil, err
		}
		err = source.EachSemester(ctx, table, semester, func(row snapshot.Row) error {
			section, ok := integer(row["lessonId"])
			if !ok || !imported[section] {
				return nil
			}
			if intPointer(row["scheduleGroupId"]) == nil {
				return fmt.Errorf("schedule has no group identity")
			}
			store, ok := integer(row["store_id"])
			if !ok {
				store = -1
			}
			room := intPointer(rooms[store]["id"])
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
			if old := byKey[key]; old != nil {
				return MergeSchedule(old, item)
			}
			byKey[key] = &item
			order = append(order, key)
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	err = source.Each(ctx, lessonTable, func(lesson snapshot.Row) error {
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent || !imported[section] {
			return nil
		}
		for _, row := range assignments[parent] {
			if teacher, ok := integer(row["teacherId"]); ok {
				addPair(section, teacher)
			}
		}
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	result := make([]ScheduleBuild, 0, len(order))
	for _, key := range order {
		result = append(result, *byKey[key])
	}
	return result, pairs, nil
}

var scheduleColumns = []string{"periods", "date", "weekday", "startTime", "endTime", "experiment", "customPlace", "lessonType", "weekIndex", "exerciseClass", "startUnit", "endUnit", "roomId", "sectionId", "scheduleGroupId"}

func (s Schedule) key() string {
	day := ""
	if s.Date != nil {
		day = s.Date.UTC().Format("2006-01-02")
	}
	return scheduleKey(s.SectionID, s.ScheduleGroupID, day, s.Weekday, s.StartTime, s.EndTime, s.CustomPlace, s.WeekIndex, s.RoomID)
}

// Reconcile complete section scopes and retain IDs for unchanged logical slots.
func WriteSchedules(tx *gorm.DB, builds []ScheduleBuild, sections, groups, rooms, teachers map[int64]int64, scope []int64) error {
	bySection := map[int64][]ScheduleBuild{}
	for _, build := range builds {
		id, ok := sections[build.SectionJwID]
		if !ok {
			return fmt.Errorf("unresolved schedule section")
		}
		bySection[id] = append(bySection[id], build)
	}
	for start := 0; start < len(scope); start += 500 {
		ids := scope[start:min(start+500, len(scope))]
		var existing []Schedule
		if err := tx.Where(`"sectionId" IN ?`, ids).Find(&existing).Error; err != nil {
			return err
		}
		oldByKey := map[string]Schedule{}
		stale := []int64{}
		for _, row := range existing {
			key := row.key()
			if _, exists := oldByKey[key]; exists {
				stale = append(stale, row.ID)
			} else {
				oldByKey[key] = row
			}
		}
		desired := map[string]bool{}
		rows := []Schedule{}
		participants := map[string][]TeacherParticipation{}
		for _, id := range ids {
			for _, build := range bySection[id] {
				row := build.Schedule
				row.ID = 0
				row.SectionID = id
				group, ok := groups[build.GroupJwID]
				if !ok {
					return fmt.Errorf("unresolved schedule group")
				}
				row.ScheduleGroupID = group
				var err error
				row.RoomID, err = referenceID(rooms, build.RoomJwID, "room")
				if err != nil {
					return err
				}
				key := scheduleKey(id, group, build.DateText, row.Weekday, row.StartTime, row.EndTime, row.CustomPlace, row.WeekIndex, row.RoomID)
				desired[key] = true
				participants[key] = build.Teachers
				if old, exists := oldByKey[key]; exists {
					row.ID = old.ID
					if reflect.DeepEqual(row, old) {
						continue
					}
				}
				rows = append(rows, row)
			}
		}
		for key, row := range oldByKey {
			if !desired[key] {
				stale = append(stale, row.ID)
			}
		}
		for offset := 0; offset < len(stale); offset += 1000 {
			if err := tx.Where("id IN ?", stale[offset:min(offset+1000, len(stale))]).Delete(&Schedule{}).Error; err != nil {
				return err
			}
		}
		// Separate inserts from updates so generated IDs and explicit IDs stay valid.
		inserts, updates := []Schedule{}, []Schedule{}
		for _, row := range rows {
			if row.ID == 0 {
				inserts = append(inserts, row)
			} else {
				updates = append(updates, row)
			}
		}
		if len(updates) > 0 {
			if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "id"}}, DoUpdates: clause.AssignmentColumns(scheduleColumns)}).CreateInBatches(&updates, 500).Error; err != nil {
				return err
			}
		}
		if len(inserts) > 0 {
			if err := tx.CreateInBatches(&inserts, 500).Error; err != nil {
				return err
			}
		}
		var current []Schedule
		if err := tx.Where(`"sectionId" IN ?`, ids).Find(&current).Error; err != nil {
			return err
		}

		for offset := 0; offset < len(current); offset += 1000 {
			scopeIDs := []int64{}
			records := []ScheduleTeacher{}
			desiredPairs := map[[2]int64]bool{}
			for _, row := range current[offset:min(offset+1000, len(current))] {
				wanted, exists := participants[row.key()]
				if !exists {
					continue
				}
				scopeIDs = append(scopeIDs, row.ID)
				for _, participant := range wanted {
					id, ok := teachers[participant.TeacherJwID]
					if !ok {
						return fmt.Errorf("unresolved schedule teacher")
					}
					records = append(records, ScheduleTeacher{row.ID, id, participant.Periods, participant.ExerciseClass})
					desiredPairs[[2]int64{row.ID, id}] = true
				}
			}
			if len(scopeIDs) == 0 {
				continue
			}
			var previous []ScheduleTeacher
			if err := tx.Where(`"A" IN ?`, scopeIDs).Find(&previous).Error; err != nil {
				return err
			}
			stalePairs := []clause.Expression{}
			for _, pair := range previous {
				if !desiredPairs[[2]int64{pair.ScheduleID, pair.TeacherID}] {
					stalePairs = append(stalePairs, clause.And(clause.Eq{Column: "A", Value: pair.ScheduleID}, clause.Eq{Column: "B", Value: pair.TeacherID}))
				}
			}
			for start := 0; start < len(stalePairs); start += 500 {
				if err := tx.Where(clause.Or(stalePairs[start:min(start+500, len(stalePairs))]...)).Delete(&ScheduleTeacher{}).Error; err != nil {
					return err
				}
			}
			if len(records) > 0 {
				if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "A"}, {Name: "B"}}, DoUpdates: clause.AssignmentColumns([]string{"periods", "exerciseClass"}), Where: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: `ROW("_ScheduleTeachers"."periods", "_ScheduleTeachers"."exerciseClass") IS DISTINCT FROM ROW(EXCLUDED."periods", EXCLUDED."exerciseClass")`}}}}).CreateInBatches(&records, 500).Error; err != nil {
					return err
				}
			}
		}

	}
	return nil
}
