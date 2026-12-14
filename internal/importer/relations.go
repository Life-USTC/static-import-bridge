package importer

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type TeacherAssignment struct {
	ID                  int64    `gorm:"column:id;primaryKey"`
	TeacherID           int64    `gorm:"column:teacherId"`
	SectionID           int64    `gorm:"column:sectionId"`
	Role                *string  `gorm:"column:role"`
	Period              *float64 `gorm:"column:period"`
	WeekIndices         []int64  `gorm:"column:weekIndices;serializer:json"`
	WeekIndicesMsg      *string  `gorm:"column:weekIndicesMsg"`
	TeacherLessonTypeID *int64   `gorm:"column:teacherLessonTypeId"`
	TeacherTitleID      *int64   `gorm:"column:teacherTitleId"`
}

func (TeacherAssignment) TableName() string { return "TeacherAssignment" }

type TeacherAssignmentBuild struct {
	TeacherAssignment
	SectionJwID, TeacherJwID     int64
	LessonTypeJwID, TitleJwID    *int64
	Code, NameCN, DepartmentCode *string
}
type AdminClassSectionPair struct{ AdminClassJwID, SectionJwID int64 }
type SectionTeacher struct {
	ID        int64      `gorm:"column:id;primaryKey"`
	SectionID int64      `gorm:"column:sectionId"`
	TeacherID int64      `gorm:"column:teacherId"`
	CreatedAt time.Time  `gorm:"column:createdAt"`
	UpdatedAt time.Time  `gorm:"column:updatedAt"`
	RetiredAt *time.Time `gorm:"column:retiredAt"`
}

func (SectionTeacher) TableName() string { return "SectionTeacher" }

type joinPair struct {
	A int64 `gorm:"column:A;primaryKey"`
	B int64 `gorm:"column:B;primaryKey"`
}

// Teacher identity and assignment history use the same parent and source
// columns. Validate the identity after selecting the relevant lesson scope.
type assignmentSource struct {
	store                          int64
	teacher, person, semester, age *int64
	name                           string
	code, department, role, weeks  *string
	period                         *float64
}

func mapAssignment(row snapshot.Row) assignmentSource {
	store, ok := integer(row["store_id"])
	if !ok {
		store = -1
	}
	return assignmentSource{
		store: store, teacher: intPointer(row["teacherId"]), person: intPointer(row["personId"]),
		semester: intPointer(row["semester_id"]), age: intPointer(row["age"]),
		name: text(row["name"]), code: optionalText(row["code"]), department: optionalText(row["departmentCode"]),
		role: optionalText(row["role"]), weeks: optionalText(row["weekIndicesMsg"]), period: floatPointer(row["period"]),
	}
}

func LoadTeacherAssignments(ctx context.Context, source *snapshot.Database, imported map[int64]bool) ([]TeacherAssignmentBuild, []AdminClassSectionPair, error) {
	const lessonTable = "jw_ws_schedule_table_datum_result_lessonList"
	const assignmentTable = lessonTable + "_teacherAssignmentList"
	assignments, err := groupedChildren(ctx, source, assignmentTable, mapAssignment)
	if err != nil {
		return nil, nil, err
	}
	types, err := firstChildValue(ctx, source, assignmentTable+"_teacherLessonType", "id", intPointer)
	if err != nil {
		return nil, nil, err
	}
	titles, err := firstChildValue(ctx, source, assignmentTable+"_title", "id", intPointer)
	if err != nil {
		return nil, nil, err
	}
	weeks, err := groupedIntegers(ctx, source, assignmentTable+"_weekIndices", "value")
	if err != nil {
		return nil, nil, err
	}
	classes, err := groupedIntegers(ctx, source, lessonTable+"_adminclasses", "id")
	if err != nil {
		return nil, nil, err
	}
	result := make([]TeacherAssignmentBuild, 0, len(assignments))
	pairs := []AdminClassSectionPair{}
	err = source.EachColumns(ctx, lessonTable, []string{"id", "store_id"}, func(lesson snapshot.Row) error {
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent || !imported[section] {
			return nil
		}
		for _, row := range assignments[parent] {
			if row.name == "" {
				continue
			}
			if row.teacher == nil {
				return fmt.Errorf("named teacher assignment has no upstream identity")
			}
			indices := weeks[row.store]
			if indices == nil {
				indices = []int64{}
			}
			name := row.name
			result = append(result, TeacherAssignmentBuild{
				TeacherAssignment: TeacherAssignment{
					Role: row.role, Period: row.period,
					WeekIndices: indices, WeekIndicesMsg: row.weeks,
				},
				SectionJwID: section, TeacherJwID: *row.teacher, LessonTypeJwID: types[row.store], TitleJwID: titles[row.store],
				Code: row.code, NameCN: &name, DepartmentCode: row.department,
			})
		}
		for _, id := range classes[parent] {
			pairs = append(pairs, AdminClassSectionPair{id, section})
		}
		return nil
	})
	return result, pairs, err
}

func mapValues(ids map[int64]int64) []int64 {
	result := make([]int64, 0, len(ids))
	for _, id := range ids {
		result = append(result, id)
	}
	return result
}

// WriteTeacherAssignments reconciles only the supplied sections. Multiple
// observations of the same teacher and section use the first one.
func WriteTeacherAssignments(tx *gorm.DB, builds []TeacherAssignmentBuild, sections, teachers, types, titles map[int64]int64) error {
	rows := make([]TeacherAssignment, 0, len(builds))
	wanted := make(map[[2]int64]int, len(builds))
	for _, build := range builds {
		row := build.TeacherAssignment
		row.ID = 0
		var ok bool
		row.SectionID, ok = sections[build.SectionJwID]
		if !ok {
			return fmt.Errorf("unresolved assignment section")
		}
		row.TeacherID, ok = teachers[build.TeacherJwID]
		if !ok {
			return fmt.Errorf("unresolved assignment teacher")
		}
		var err error
		row.TeacherLessonTypeID, err = referenceID(types, build.LessonTypeJwID, "teacher lesson type")
		if err != nil {
			return err
		}
		row.TeacherTitleID, err = referenceID(titles, build.TitleJwID, "teacher title")
		if err != nil {
			return err
		}
		key := [2]int64{row.SectionID, row.TeacherID}
		if _, exists := wanted[key]; exists {
			continue
		}
		wanted[key] = len(rows)
		rows = append(rows, row)
	}
	// Each section map describes the complete assignment scope. Keep stable IDs
	// and skip unchanged rows, including the distinction between NULL and [].
	for scope := range slices.Chunk(mapValues(sections), 1000) {
		var current []TeacherAssignment
		if err := tx.Where(`"sectionId" IN ?`, scope).Find(&current).Error; err != nil {
			return err
		}
		var stale []int64
		var changed []TeacherAssignment
		for _, old := range current {
			index, ok := wanted[[2]int64{old.SectionID, old.TeacherID}]
			if !ok {
				stale = append(stale, old.ID)
				continue
			}
			row := &rows[index]
			row.ID = old.ID
			if !reflect.DeepEqual(*row, old) {
				changed = append(changed, *row)
			}
		}
		for batch := range slices.Chunk(stale, 1000) {
			if err := tx.Where("id IN ?", batch).Delete(&TeacherAssignment{}).Error; err != nil {
				return err
			}
		}
		if len(changed) != 0 {
			update := clause.OnConflict{
				Columns: []clause.Column{{Name: "id"}},
				DoUpdates: clause.AssignmentColumns([]string{
					"role", "period", "weekIndices", "weekIndicesMsg",
					"teacherLessonTypeId", "teacherTitleId",
				}),
			}
			if err := tx.Clauses(update).CreateInBatches(&changed, 500).Error; err != nil {
				return err
			}
		}
	}
	// Preserve first source order for generated IDs. Existing rows already
	// carry their database ID, so only new records require sequence values.
	inserts := slices.DeleteFunc(rows, func(row TeacherAssignment) bool { return row.ID != 0 })
	if len(inserts) > 0 {
		return tx.CreateInBatches(&inserts, 500).Error
	}
	return nil
}

// Synchronize legacy join rows through ORM clauses, bounded by section scope.
func syncPairs(tx *gorm.DB, table, scopeColumn string, scope []int64, pairs []joinPair) error {
	desired := map[[2]int64]bool{}
	unique := []joinPair{}
	for _, pair := range pairs {
		key := [2]int64{pair.A, pair.B}
		if !desired[key] {
			desired[key] = true
			unique = append(unique, pair)
		}
	}
	for start := 0; start < len(scope); start += 1000 {
		var old []joinPair
		if err := tx.Table(table).Where(clause.IN{Column: clause.Column{Name: scopeColumn}, Values: intValues(scope[start:min(start+1000, len(scope))])}).Find(&old).Error; err != nil {
			return err
		}
		stale := []clause.Expression{}
		for _, pair := range old {
			if !desired[[2]int64{pair.A, pair.B}] {
				stale = append(stale, clause.And(clause.Eq{Column: "A", Value: pair.A}, clause.Eq{Column: "B", Value: pair.B}))
			}
		}
		for offset := 0; offset < len(stale); offset += 500 {
			if err := tx.Table(table).Where(clause.Or(stale[offset:min(offset+500, len(stale))]...)).Delete(&joinPair{}).Error; err != nil {
				return err
			}
		}
	}
	if len(unique) > 0 {
		return tx.Table(table).Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&unique, 500).Error
	}
	return nil
}
func intValues(ids []int64) []any {
	values := make([]any, len(ids))
	for i, id := range ids {
		values[i] = id
	}
	return values
}
func WriteAdminClassSections(tx *gorm.DB, pairs []AdminClassSectionPair, sections, classes map[int64]int64) error {
	resolved := make([]joinPair, 0, len(pairs))
	for _, pair := range pairs {
		class, ok := classes[pair.AdminClassJwID]
		if !ok {
			return fmt.Errorf("unresolved admin class relation")
		}
		section, ok := sections[pair.SectionJwID]
		if !ok {
			return fmt.Errorf("unresolved admin class section")
		}
		resolved = append(resolved, joinPair{class, section})
	}
	return syncPairs(tx, "_SectionAdminClasses", "B", mapValues(sections), resolved)
}
func WriteSectionTeachers(tx *gorm.DB, pairs []SectionTeacherPair, sections, teachers map[int64]int64, scope []int64) error {
	resolved := []joinPair{}
	desired := map[[2]int64]bool{}
	affected := map[int64]bool{}
	inScope := map[int64]bool{}
	for _, id := range scope {
		affected[id] = true
		inScope[id] = true
	}
	for _, pair := range pairs {
		section, ok := sections[pair.SectionJwID]
		if !ok {
			return fmt.Errorf("unresolved teacher section")
		}
		teacher, ok := teachers[pair.TeacherJwID]
		if !ok {
			return fmt.Errorf("unresolved section teacher")
		}
		key := [2]int64{section, teacher}
		if !desired[key] {
			desired[key] = true
			resolved = append(resolved, joinPair{section, teacher})
		}
		affected[section] = true
	}
	if err := syncPairs(tx, "_SectionTeachers", "A", scope, resolved); err != nil {
		return err
	}
	affectedIDs := []int64{}
	for id := range affected {
		affectedIDs = append(affectedIDs, id)
	}
	now := time.Now().UTC()
	retire, restore := []int64{}, []int64{}
	for start := 0; start < len(affectedIDs); start += 1000 {
		var old []SectionTeacher
		if err := tx.Where(`"sectionId" IN ?`, affectedIDs[start:min(start+1000, len(affectedIDs))]).Find(&old).Error; err != nil {
			return err
		}
		for _, row := range old {
			key := [2]int64{row.SectionID, row.TeacherID}
			wanted := desired[key]
			delete(desired, key)
			if wanted && row.RetiredAt != nil {
				restore = append(restore, row.ID)
			} else if !wanted && inScope[row.SectionID] && row.RetiredAt == nil {
				retire = append(retire, row.ID)
			}
		}
	}
	for _, action := range []struct {
		ids []int64
		at  *time.Time
	}{{restore, nil}, {retire, &now}} {
		for start := 0; start < len(action.ids); start += 1000 {
			if err := tx.Model(&SectionTeacher{}).Where("id IN ?", action.ids[start:min(start+1000, len(action.ids))]).Updates(map[string]any{"retiredAt": action.at, "updatedAt": now}).Error; err != nil {
				return err
			}
		}
	}
	// Existing links keep their original comment target. Trying to insert them
	// with ON CONFLICT would still consume sequence values on every replay.
	records := make([]SectionTeacher, 0, len(desired))
	for _, pair := range resolved {
		if desired[[2]int64{pair.A, pair.B}] {
			records = append(records, SectionTeacher{SectionID: pair.A, TeacherID: pair.B, CreatedAt: now, UpdatedAt: now})
		}
	}
	if len(records) > 0 {
		return tx.Clauses(clause.OnConflict{DoNothing: true}).CreateInBatches(&records, 500).Error
	}
	return nil
}
