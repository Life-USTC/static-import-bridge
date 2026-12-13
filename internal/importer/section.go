package importer

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

type CatalogClassName struct {
	NameCN string  `json:"nameCn"`
	NameEN *string `json:"nameEn"`
}
type Section struct {
	ID                      int64              `gorm:"column:id;primaryKey"`
	JwID                    int64              `gorm:"column:jwId"`
	Code                    string             `gorm:"column:code"`
	BizTypeId               *int64             `gorm:"column:bizTypeId"`
	Period                  *int64             `gorm:"column:period"`
	RequiredWeeks           *int64             `gorm:"column:requiredWeeks"`
	TimesPerWeek            *int64             `gorm:"column:timesPerWeek"`
	StdCount                *int64             `gorm:"column:stdCount"`
	LimitCount              *int64             `gorm:"column:limitCount"`
	SelectedStdCount        *int64             `gorm:"column:selectedStdCount"`
	Credits                 *float64           `gorm:"column:credits"`
	PeriodsPerWeek          *float64           `gorm:"column:periodsPerWeek"`
	ActualPeriods           *float64           `gorm:"column:actualPeriods"`
	TheoryPeriods           *float64           `gorm:"column:theoryPeriods"`
	PracticePeriods         *float64           `gorm:"column:practicePeriods"`
	ExperimentPeriods       *float64           `gorm:"column:experimentPeriods"`
	MachinePeriods          *float64           `gorm:"column:machinePeriods"`
	DesignPeriods           *float64           `gorm:"column:designPeriods"`
	TestPeriods             *float64           `gorm:"column:testPeriods"`
	DateTimePlaceText       *string            `gorm:"column:dateTimePlaceText"`
	ScheduleState           *string            `gorm:"column:scheduleState"`
	SuggestScheduleWeekInfo *string            `gorm:"column:suggestScheduleWeekInfo"`
	Remark                  *string            `gorm:"column:remark"`
	ScheduleRemark          *string            `gorm:"column:scheduleRemark"`
	GraduateAndPostgraduate *bool              `gorm:"column:graduateAndPostgraduate"`
	CatalogAdminClasses     []CatalogClassName `gorm:"column:catalogAdminClasses;serializer:json"`
	DateTimePlacePersonText []string           `gorm:"column:dateTimePlacePersonText;serializer:json"`
	SuggestScheduleWeeks    []int64            `gorm:"column:suggestScheduleWeeks;serializer:json"`
	ScheduleJsonParams      []snapshot.Row     `gorm:"column:scheduleJsonParams;serializer:json"`
	CourseID                int64              `gorm:"column:courseId"`
	SemesterID              *int64             `gorm:"column:semesterId"`
	CampusID                *int64             `gorm:"column:campusId"`
	ExamModeID              *int64             `gorm:"column:examModeId"`
	OpenDepartmentID        *int64             `gorm:"column:openDepartmentId"`
	TeachLanguageID         *int64             `gorm:"column:teachLanguageId"`
	RoomTypeID              *int64             `gorm:"column:roomTypeId"`
}

func (Section) TableName() string { return "Section" }

type SectionBuild struct {
	Section
	CourseJwID, SemesterJwID                            int64
	CampusJwID, RoomTypeJwID                            *int64
	ExamModeName, OpenDepartmentCode, TeachLanguageName *string
}
type SectionTeacherPair struct{ SectionJwID, TeacherJwID int64 }

func floatPointer(value any) *float64 {
	var n float64
	switch v := value.(type) {
	case int64:
		n = float64(v)
	case float64:
		n = v
	case string:
		if strings.TrimSpace(v) == "" {
			return nil
		}
		parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return nil
		}
		n = parsed
	default:
		return nil
	}
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return nil
	}
	return &n
}
func MapSection(lesson, schedule, required snapshot.Row, weeks []int64, params, people []snapshot.Row, children map[string][]snapshot.Row) (*SectionBuild, error) {
	id, ok := integer(lesson["id"])
	code := text(lesson["code"])
	course, hasCourse := integer(firstRow(children["course"])["id"])
	semester, hasSemester := integer(lesson["semester_id"])
	if !ok || code == "" || !hasCourse || !hasSemester {
		return nil, nil
	}
	row := Section{JwID: id, Code: code, CatalogAdminClasses: []CatalogClassName{}}
	row.BizTypeId = intPointer(schedule["bizTypeId"])
	row.Credits = floatPointer(lesson["credits"])
	row.Period = intPointer(lesson["period"])
	row.RequiredWeeks = intPointer(required["weeks"])
	for _, class := range children["adminClasses"] {
		name := text(class["cn"])
		if name == "" {
			return nil, fmt.Errorf("catalog class for section %d has no name", id)
		}
		row.CatalogAdminClasses = append(row.CatalogAdminClasses, CatalogClassName{name, optionalText(class["en"])})
	}
	row.PeriodsPerWeek = floatPointer(lesson["periodsPerWeek"])
	if row.PeriodsPerWeek == nil {
		row.PeriodsPerWeek = floatPointer(required["periodsPerWeek"])
	}
	row.TimesPerWeek = intPointer(required["timesPerWeek"])
	counts := lesson
	if schedule != nil {
		counts = schedule
	}
	row.StdCount = intPointer(counts["stdCount"])
	row.LimitCount = intPointer(counts["limitCount"])
	row.GraduateAndPostgraduate = boolean(lesson["graduateAndPostgraduate"])
	row.DateTimePlaceText = optionalText(lesson["dateTimePlaceText"])
	if people != nil {
		row.DateTimePlacePersonText = []string{}
		for _, person := range people {
			if value := text(person["cn"]); value != "" {
				row.DateTimePlacePersonText = append(row.DateTimePlacePersonText, value)
			}
		}
	}
	row.ActualPeriods = floatPointer(schedule["actualPeriods"])
	if row.ActualPeriods == nil {
		row.ActualPeriods = floatPointer(required["total"])
	}
	if row.ActualPeriods == nil {
		if n := intPointer(lesson["period"]); n != nil {
			value := float64(*n)
			row.ActualPeriods = &value
		}
	}
	row.TheoryPeriods = floatPointer(required["theory"])
	row.PracticePeriods = floatPointer(required["practice"])
	row.ExperimentPeriods = floatPointer(required["experiment"])
	row.MachinePeriods = floatPointer(required["machine"])
	row.DesignPeriods = floatPointer(required["design"])
	row.TestPeriods = floatPointer(required["test"])
	row.ScheduleState = optionalText(schedule["scheduleState"])
	row.SuggestScheduleWeeks = weeks
	row.SuggestScheduleWeekInfo = optionalText(schedule["suggestScheduleWeekInfo"])
	if len(params) > 0 {
		row.ScheduleJsonParams = params
	}
	row.SelectedStdCount = intPointer(schedule["selectedStdCount"])
	row.Remark = optionalText(schedule["remark"])
	row.ScheduleRemark = optionalText(schedule["scheduleRemark"])
	return &SectionBuild{Section: row, CourseJwID: course, SemesterJwID: semester, CampusJwID: intPointer(schedule["campusId"]), RoomTypeJwID: intPointer(schedule["roomTypeId"]), ExamModeName: optionalText(firstRow(children["examMode"])["cn"]), OpenDepartmentCode: optionalText(firstRow(children["openDepartment"])["code"]), TeachLanguageName: optionalText(firstRow(children["teachLang"])["cn"])}, nil
}
func firstRow(rows []snapshot.Row) snapshot.Row {
	if len(rows) == 0 {
		return nil
	}
	return rows[0]
}

// Preserve missing lists as nil and present lists with no valid entries as
// empty arrays. Keep source order and repeated week indices.
func groupedWeeks(ctx context.Context, source *snapshot.Database, table string) (map[int64][]int64, error) {
	groups := map[int64][]int64{}
	err := source.EachChildValue(ctx, table, func(key, value any) {
		parent, ok := integer(key)
		if !ok {
			return
		}
		if week, ok := integer(value); ok {
			groups[parent] = append(groups[parent], week)
		} else if groups[parent] == nil {
			groups[parent] = []int64{}
		}
	})
	return groups, err
}

func groupedRows(ctx context.Context, source *snapshot.Database, table string) (map[int64][]snapshot.Row, error) {
	rows := map[int64][]snapshot.Row{}
	err := source.Each(ctx, table, func(row snapshot.Row) error {
		if parent, ok := integer(row["parent_store_id"]); ok {
			rows[parent] = append(rows[parent], row)
		}
		return nil
	})
	return rows, err
}
func LoadSections(ctx context.Context, source *snapshot.Database, minSemester int64, parentCourses map[int64]int64, teacherIDs map[TeacherNameKey]int64) ([]SectionBuild, []SectionTeacherPair, error) {
	const jw = "jw_ws_schedule_table_datum_result_lessonList"
	const catalog = "catalog_teach_lesson_list_for_teach"
	schedules := map[int64]snapshot.Row{}
	if err := source.Each(ctx, jw, func(row snapshot.Row) error {
		if id, ok := integer(row["id"]); ok {
			schedules[id] = row
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	weeks, err := groupedWeeks(ctx, source, jw+"_suggestScheduleWeeks")
	if err != nil {
		return nil, nil, err
	}
	groups := map[string]map[int64][]snapshot.Row{}
	for _, suffix := range []string{"requiredPeriodInfo", "scheduleJsonParams"} {
		rows, err := groupedRows(ctx, source, jw+"_"+suffix)
		if err != nil {
			return nil, nil, err
		}
		groups[suffix] = rows
	}
	for _, suffix := range []string{"course", "openDepartment", "examMode", "teachLang", "dateTimePlacePersonText", "adminClasses", "teacherAssignmentList"} {
		rows, err := groupedRows(ctx, source, catalog+"_"+suffix)
		if err != nil {
			return nil, nil, err
		}
		groups[suffix] = rows
	}
	result := []SectionBuild{}
	pairs := []SectionTeacherPair{}
	err = source.Each(ctx, catalog, func(lesson snapshot.Row) error {
		semester, ok := integer(lesson["semester_id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || semester < minSemester || !hasParent {
			return nil
		}
		if _, exists := parentCourses[parent]; !exists {
			return fmt.Errorf("course identity missing for lesson parent %d", parent)
		}
		id, ok := integer(lesson["id"])
		if !ok {
			id = -1
		}
		schedule := schedules[id]
		store, ok := integer(schedule["store_id"])
		if !ok {
			store = -1
		}
		children := map[string][]snapshot.Row{}
		for _, suffix := range []string{"course", "openDepartment", "examMode", "teachLang", "adminClasses"} {
			children[suffix] = groups[suffix][parent]
		}
		build, err := MapSection(lesson, schedule, firstRow(groups["requiredPeriodInfo"][store]), weeks[store], groups["scheduleJsonParams"][store], groups["dateTimePlacePersonText"][parent], children)
		if err != nil {
			return err
		}
		if build == nil {
			return nil
		}
		result = append(result, *build)
		for _, assignment := range groups["teacherAssignmentList"][parent] {
			if teacher, exists := teacherIDs[TeacherNameKey{build.JwID, text(assignment["cn"])}]; exists {
				pairs = append(pairs, SectionTeacherPair{build.JwID, teacher})
			}
		}
		return nil
	})
	return result, pairs, err
}

type SectionReferences struct {
	Semesters, Courses, Campuses, RoomTypes map[int64]int64
	Departments                             map[string]int64
	ExamModes, TeachLanguages               map[string]int64
}

func stringReference(ids map[string]int64, key *string, description string) (*int64, error) {
	if key == nil {
		return nil, nil
	}
	id, ok := ids[*key]
	if !ok {
		return nil, fmt.Errorf("unresolved %s %s", description, *key)
	}
	return &id, nil
}
func UpsertSections(tx *gorm.DB, builds []SectionBuild, refs SectionReferences) (map[int64]int64, error) {
	rows := make([]Section, 0, len(builds))
	for _, build := range builds {
		row := build.Section
		row.ID = 0
		var err error
		if row.CourseID, _ = refs.Courses[build.CourseJwID]; row.CourseID == 0 {
			return nil, fmt.Errorf("unresolved course for section %d", row.JwID)
		}
		semester, exists := refs.Semesters[build.SemesterJwID]
		if !exists {
			return nil, fmt.Errorf("unresolved semester for section %d", row.JwID)
		}
		row.SemesterID = &semester
		if row.CampusID, err = referenceID(refs.Campuses, build.CampusJwID, "campus"); err != nil {
			return nil, err
		}
		if row.RoomTypeID, err = referenceID(refs.RoomTypes, build.RoomTypeJwID, "room type"); err != nil {
			return nil, err
		}
		if row.ExamModeID, err = stringReference(refs.ExamModes, build.ExamModeName, "exam mode"); err != nil {
			return nil, err
		}
		if row.TeachLanguageID, err = stringReference(refs.TeachLanguages, build.TeachLanguageName, "teaching language"); err != nil {
			return nil, err
		}
		if row.OpenDepartmentID, err = stringReference(refs.Departments, build.OpenDepartmentCode, "department"); err != nil {
			return nil, err
		}
		rows = append(rows, row)
	}
	return upsertJWRows(tx, rows, "Section", []string{"code", "bizTypeId", "period", "requiredWeeks", "timesPerWeek", "stdCount", "limitCount", "selectedStdCount", "credits", "periodsPerWeek", "actualPeriods", "theoryPeriods", "practicePeriods", "experimentPeriods", "machinePeriods", "designPeriods", "testPeriods", "dateTimePlaceText", "scheduleState", "suggestScheduleWeekInfo", "remark", "scheduleRemark", "graduateAndPostgraduate", "catalogAdminClasses", "dateTimePlacePersonText", "suggestScheduleWeeks", "scheduleJsonParams", "courseId", "semesterId", "campusId", "examModeId", "openDepartmentId", "teachLanguageId", "roomTypeId"}, func(row Section) int64 { return row.JwID })
}
