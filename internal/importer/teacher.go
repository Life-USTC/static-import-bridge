package importer

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"golang.org/x/text/collate"
	"golang.org/x/text/language"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

type Teacher struct {
	// Property order follows the first semester in which each field is observed.
	// Later updates change the value but keep its original digest position.
	digestOrder    []int
	ID             int64   `gorm:"column:id;primaryKey"`
	JwID           int64   `gorm:"column:jwId"`
	PersonID       *int64  `gorm:"column:personId"`
	Code           *string `gorm:"column:code"`
	NameCN         string  `gorm:"column:nameCn"`
	NameEN         *string `gorm:"column:nameEn"`
	Age            *int64  `gorm:"column:age"`
	Email          *string `gorm:"column:email"`
	Telephone      *string `gorm:"column:telephone"`
	Mobile         *string `gorm:"column:mobile"`
	Address        *string `gorm:"column:address"`
	Postcode       *string `gorm:"column:postcode"`
	QQ             *string `gorm:"column:qq"`
	Wechat         *string `gorm:"column:wechat"`
	DepartmentID   *int64  `gorm:"column:departmentId"`
	DepartmentCode *string `gorm:"-"`
}

func (Teacher) TableName() string { return "Teacher" }

type TeacherOccurrence struct {
	Section, Semester int64
	Teacher           Teacher
}
type TeacherNameKey struct {
	Section int64
	Name    string
}
type CatalogTeacherOccurrence struct {
	Section, Semester      int64
	Name                   string
	NameEN, DepartmentCode *string
}
type TeacherPlan struct {
	Teachers   []Teacher
	CatalogIDs map[TeacherNameKey]int64
}

func intPointer(value any) *int64 {
	n, ok := integer(value)
	if !ok {
		return nil
	}
	return &n
}

var teacherFields = []string{"PersonID", "Code", "NameCN", "NameEN", "Age", "Email", "Telephone", "Mobile", "Address", "Postcode", "QQ", "Wechat", "DepartmentCode"}

// Choose the most frequent present value, with English collation for ties,
// matching the current producer's default localeCompare ordering.
func canonical(values []reflect.Value) reflect.Value {
	type counted struct {
		value reflect.Value
		count int
		label string
	}
	counts := map[any]*counted{}
	order := []any{}
	for _, v := range values {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				continue
			}
			v = v.Elem()
		}
		if v.Kind() == reflect.String && v.String() == "" {
			continue
		}
		key := v.Interface()
		item := counts[key]
		if item == nil {
			label := fmt.Sprint(key)
			item = &counted{value: v, label: label}
			counts[key] = item
			order = append(order, key)
		}
		item.count++
	}
	if len(order) == 0 {
		return reflect.Value{}
	}
	best := counts[order[0]]
	if len(order) == 1 {
		return best.value
	}
	comparer := collate.New(language.English)
	for _, key := range order[1:] {
		item := counts[key]
		if item.count > best.count || (item.count == best.count && comparer.CompareString(item.label, best.label) < 0) {
			best = item
		}
	}
	return best.value
}
func PlanTeachers(schedule []TeacherOccurrence, catalog []CatalogTeacherOccurrence) (TeacherPlan, error) {
	plan := TeacherPlan{CatalogIDs: map[TeacherNameKey]int64{}}
	names := map[TeacherNameKey]map[int64]bool{}
	groups := map[int64][]TeacherOccurrence{}
	for _, item := range schedule {
		key := TeacherNameKey{item.Section, item.Teacher.NameCN}
		if names[key] == nil {
			names[key] = map[int64]bool{}
		}
		names[key][item.Teacher.JwID] = true
		groups[item.Teacher.JwID] = append(groups[item.Teacher.JwID], item)
	}
	supplemental := map[int64][]CatalogTeacherOccurrence{}
	for _, item := range catalog {
		key := TeacherNameKey{item.Section, item.Name}
		ids := names[key]
		if len(ids) != 1 {
			continue
		}
		for id := range ids {
			plan.CatalogIDs[key] = id
			supplemental[id] = append(supplemental[id], item)
		}
	}
	ids := make([]int64, 0, len(groups))
	for id := range groups {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		occurrences := groups[id]
		semesters := []int64{}
		for _, item := range occurrences {
			semesters = append(semesters, item.Semester)
		}
		slices.Sort(semesters)
		semesters = slices.Compact(semesters)
		merged := Teacher{JwID: id}
		target := reflect.ValueOf(&merged).Elem()
		for _, semester := range semesters {
			for index, field := range teacherFields {
				values := []reflect.Value{}
				for _, item := range occurrences {
					if item.Semester == semester {
						values = append(values, reflect.ValueOf(item.Teacher).FieldByName(field))
					}
				}
				value := canonical(values)
				if !value.IsValid() {
					continue
				}
				dest := target.FieldByName(field)
				if dest.IsZero() {
					merged.digestOrder = append(merged.digestOrder, index)
				}
				if dest.Kind() == reflect.Pointer {
					p := reflect.New(dest.Type().Elem())
					p.Elem().Set(value)
					dest.Set(p)
				} else {
					dest.Set(value)
				}
			}
		}
		latest := semesters[len(semesters)-1]
		for _, field := range []string{"NameEN", "DepartmentCode"} {
			values := []reflect.Value{}
			for _, item := range supplemental[id] {
				if item.Semester == latest {
					values = append(values, reflect.ValueOf(item).FieldByName(field))
				}
			}
			value := canonical(values)
			if value.IsValid() {
				p := reflect.New(value.Type())
				p.Elem().Set(value)
				if target.FieldByName(field).IsZero() {
					merged.digestOrder = append(merged.digestOrder, slices.Index(teacherFields, field))
				}
				target.FieldByName(field).Set(p)
			}
		}
		if merged.NameCN == "" {
			return plan, fmt.Errorf("teacher %d has no name", id)
		}
		plan.Teachers = append(plan.Teachers, merged)
	}
	return plan, nil
}
func LoadTeachers(ctx context.Context, source *snapshot.Database) (TeacherPlan, error) {
	const assignmentsTable = "jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList"
	grouped := func(table string) (map[int64][]snapshot.Row, error) {
		result := map[int64][]snapshot.Row{}
		err := source.Each(ctx, table, func(row snapshot.Row) error {
			if id, ok := integer(row["parent_store_id"]); ok {
				result[id] = append(result[id], row)
			}
			return nil
		})
		return result, err
	}
	assignments, err := grouped(assignmentsTable)
	if err != nil {
		return TeacherPlan{}, err
	}
	contacts, err := grouped(assignmentsTable + "_contactInfo")
	if err != nil {
		return TeacherPlan{}, err
	}
	catalogAssignments, err := grouped("catalog_teach_lesson_list_for_teach_teacherAssignmentList")
	if err != nil {
		return TeacherPlan{}, err
	}
	occurrences := []TeacherOccurrence{}
	seen := map[string]bool{}
	err = source.EachScheduleTeacher(ctx, func(row snapshot.Row) error {
		section, ok := integer(row["lessonId"])
		if !ok {
			return nil
		}
		name := text(row["personName"])
		id, hasID := integer(row["teacherId"])
		if name != "" && !hasID {
			return errors.New("schedule teacher is missing teacherId")
		}
		if name == "" || !hasID {
			return nil
		}
		semester, _ := integer(row["semester_id"])
		key := fmt.Sprintf("%d:%d:%d", section, id, semester)
		if seen[key] {
			return nil
		}
		seen[key] = true
		occurrences = append(occurrences, TeacherOccurrence{section, semester, Teacher{JwID: id, NameCN: name, PersonID: intPointer(row["personId"])}})
		return nil
	})
	if err != nil {
		return TeacherPlan{}, err
	}
	err = source.Each(ctx, "jw_ws_schedule_table_datum_result_lessonList", func(lesson snapshot.Row) error {
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent {
			return nil
		}
		for _, row := range assignments[parent] {
			name := text(row["name"])
			id, hasID := integer(row["teacherId"])
			if name != "" && !hasID {
				return errors.New("teacher assignment is missing teacherId")
			}
			if name == "" || !hasID {
				continue
			}
			semester, ok := integer(row["semester_id"])
			if !ok {
				semester, _ = integer(lesson["semester_id"])
			}
			contact := snapshot.Row{}
			store, ok := integer(row["store_id"])
			if !ok {
				store = -1
			}
			if rows := contacts[store]; len(rows) > 0 {
				contact = rows[0]
			}
			occurrences = append(occurrences, TeacherOccurrence{section, semester, Teacher{JwID: id, NameCN: name, PersonID: intPointer(row["personId"]), Code: optionalText(row["code"]), Age: intPointer(row["age"]), DepartmentCode: optionalText(row["departmentCode"]), Email: optionalText(contact["email"]), Telephone: optionalText(contact["telephone"]), Mobile: optionalText(contact["mobile"]), Address: optionalText(contact["address"]), Postcode: optionalText(contact["postcode"]), QQ: optionalText(contact["qq"]), Wechat: optionalText(contact["wechat"])}})
		}
		return nil
	})
	if err != nil {
		return TeacherPlan{}, err
	}
	catalog := []CatalogTeacherOccurrence{}
	err = source.Each(ctx, "catalog_teach_lesson_list_for_teach", func(lesson snapshot.Row) error {
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent {
			return nil
		}
		for _, row := range catalogAssignments[parent] {
			name := text(row["cn"])
			if name == "" {
				continue
			}
			semester, ok := integer(row["semester_id"])
			if !ok {
				semester, _ = integer(lesson["semester_id"])
			}
			catalog = append(catalog, CatalogTeacherOccurrence{section, semester, name, optionalText(row["en"]), optionalText(row["departmentCode"])})
		}
		return nil
	})
	if err != nil {
		return TeacherPlan{}, err
	}
	return PlanTeachers(occurrences, catalog)
}
func UpsertTeachers(tx *gorm.DB, builds []Teacher, departments map[string]int64) (map[int64]int64, error) {
	columns := []string{"personId", "code", "nameCn", "nameEn", "age", "email", "telephone", "mobile", "address", "postcode", "qq", "wechat", "departmentId"}
	ids := map[int64]int64{}
	for start := 0; start < len(builds); start += 500 {
		batch := append([]Teacher(nil), builds[start:min(start+500, len(builds))]...)
		keys := []int64{}
		for i := range batch {
			row := &batch[i]
			row.ID = 0
			row.DepartmentID = nil
			if row.DepartmentCode != nil {
				department, exists := departments[*row.DepartmentCode]
				if !exists {
					return nil, fmt.Errorf("unresolved department for teacher %s", strconv.FormatInt(row.JwID, 10))
				}
				row.DepartmentID = &department
			}
			keys = append(keys, row.JwID)
		}
		current, incoming := []string{}, []string{}
		for _, column := range columns {
			current = append(current, `"Teacher"."`+column+`"`)
			incoming = append(incoming, `EXCLUDED."`+column+`"`)
		}
		changed := "ROW(" + strings.Join(current, ",") + ") IS DISTINCT FROM ROW(" + strings.Join(incoming, ",") + ")"
		if err := tx.Clauses(clause.OnConflict{Columns: []clause.Column{{Name: "jwId"}}, DoUpdates: clause.AssignmentColumns(columns), Where: clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: changed}}}}).Create(&batch).Error; err != nil {
			return nil, err
		}
		var rows []Teacher
		if err := tx.Select("id", "jwId").Where(`"jwId" IN ?`, keys).Find(&rows).Error; err != nil {
			return nil, err
		}
		for _, row := range rows {
			ids[row.JwID] = row.ID
		}
	}
	return ids, nil
}
