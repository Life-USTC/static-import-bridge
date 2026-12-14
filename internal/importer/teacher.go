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
	type owner struct {
		id        int64
		ambiguous bool
	}
	names := make(map[TeacherNameKey]owner)
	groups := make(map[int64][]*TeacherOccurrence)
	for i := range schedule {
		item := &schedule[i]
		id := item.Teacher.JwID
		key := TeacherNameKey{item.Section, item.Teacher.NameCN}
		prior, seen := names[key]
		names[key] = owner{id: id, ambiguous: prior.ambiguous || seen && prior.id != id}
		groups[id] = append(groups[id], item)
	}
	supplemental := make(map[int64][]*CatalogTeacherOccurrence)
	for i := range catalog {
		item := &catalog[i]
		key := TeacherNameKey{item.Section, item.Name}
		person, known := names[key]
		if !known || person.ambiguous {
			continue
		}
		plan.CatalogIDs[key] = person.id
		supplemental[person.id] = append(supplemental[person.id], item)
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
						v := reflect.ValueOf(&item.Teacher).Elem().FieldByName(field)
						if !v.IsZero() {
							values = append(values, v)
						}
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
					values = append(values, reflect.ValueOf(item).Elem().FieldByName(field))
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

type teacherContact struct {
	email, telephone, mobile, address, postcode, qq, wechat *string
}

func mapTeacherContact(row snapshot.Row) teacherContact {
	return teacherContact{
		email: optionalText(row["email"]), telephone: optionalText(row["telephone"]),
		mobile: optionalText(row["mobile"]), address: optionalText(row["address"]),
		postcode: optionalText(row["postcode"]), qq: optionalText(row["qq"]), wechat: optionalText(row["wechat"]),
	}
}

func LoadTeachers(ctx context.Context, source *snapshot.Database) (TeacherPlan, error) {
	const assignmentsTable = "jw_ws_schedule_table_datum_result_lessonList_teacherAssignmentList"
	assignments, err := groupedChildren(ctx, source, assignmentsTable, mapAssignment)
	if err != nil {
		return TeacherPlan{}, err
	}
	contacts, err := firstChildRow(ctx, source, assignmentsTable+"_contactInfo", mapTeacherContact)
	if err != nil {
		return TeacherPlan{}, err
	}
	type catalogAssignment struct {
		semester            *int64
		name                string
		english, department *string
	}
	catalogAssignments, err := groupedChildren(ctx, source, "catalog_teach_lesson_list_for_teach_teacherAssignmentList", func(row snapshot.Row) catalogAssignment {
		return catalogAssignment{intPointer(row["semester_id"]), text(row["cn"]), optionalText(row["en"]), optionalText(row["departmentCode"])}
	})
	if err != nil {
		return TeacherPlan{}, err
	}
	count := 0
	for _, group := range assignments {
		count += len(group)
	}
	occurrences := make([]TeacherOccurrence, 0, 2*count)
	seen := map[[3]int64]bool{}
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
		key := [3]int64{section, id, semester}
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
	lessonFields := []string{"id", "store_id", "semester_id"}
	err = source.EachColumns(ctx, "jw_ws_schedule_table_datum_result_lessonList", lessonFields, func(lesson snapshot.Row) error {
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent {
			return nil
		}
		for _, row := range assignments[parent] {
			if row.name == "" {
				continue
			}
			if row.teacher == nil {
				return errors.New("teacher assignment is missing teacherId")
			}
			semester, _ := integer(lesson["semester_id"])
			if row.semester != nil {
				semester = *row.semester
			}
			contact := contacts[row.store]
			occurrences = append(occurrences, TeacherOccurrence{section, semester, Teacher{
				JwID: *row.teacher, NameCN: row.name, PersonID: row.person, Code: row.code,
				Age: row.age, DepartmentCode: row.department,
				Email: contact.email, Telephone: contact.telephone, Mobile: contact.mobile, Address: contact.address,
				Postcode: contact.postcode, QQ: contact.qq, Wechat: contact.wechat,
			}})
		}
		return nil
	})
	if err != nil {
		return TeacherPlan{}, err
	}
	catalog := make([]CatalogTeacherOccurrence, 0, len(catalogAssignments))
	err = source.EachColumns(ctx, "catalog_teach_lesson_list_for_teach", lessonFields, func(lesson snapshot.Row) error {
		section, ok := integer(lesson["id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || !hasParent {
			return nil
		}
		for _, row := range catalogAssignments[parent] {
			if row.name == "" {
				continue
			}
			semester, _ := integer(lesson["semester_id"])
			if row.semester != nil {
				semester = *row.semester
			}
			catalog = append(catalog, CatalogTeacherOccurrence{section, semester, row.name, row.english, row.department})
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
