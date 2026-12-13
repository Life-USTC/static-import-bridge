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

type sectionCatalog struct {
	course                         int64
	classes                        []CatalogClassName
	people                         []string
	examMode, department, language *string
}

type sectionPeriods struct {
	weeks, timesPerWeek                                                 *int64
	perWeek, total, theory, practice, experiment, machine, design, test *float64
}

func mapRequiredPeriods(row snapshot.Row) sectionPeriods {
	return sectionPeriods{
		weeks: intPointer(row["weeks"]), timesPerWeek: intPointer(row["timesPerWeek"]),
		perWeek: floatPointer(row["periodsPerWeek"]), total: floatPointer(row["total"]),
		theory: floatPointer(row["theory"]), practice: floatPointer(row["practice"]),
		experiment: floatPointer(row["experiment"]), machine: floatPointer(row["machine"]),
		design: floatPointer(row["design"]), test: floatPointer(row["test"]),
	}
}

type scheduleLesson struct {
	store int64
	build SectionBuild
}

func mapScheduleLesson(row snapshot.Row) *scheduleLesson {
	store, ok := integer(row["store_id"])
	if !ok {
		store = -1
	}
	return &scheduleLesson{store: store, build: SectionBuild{
		Section: Section{
			BizTypeId: intPointer(row["bizTypeId"]), ActualPeriods: floatPointer(row["actualPeriods"]),
			StdCount: intPointer(row["stdCount"]), LimitCount: intPointer(row["limitCount"]),
			SelectedStdCount: intPointer(row["selectedStdCount"]), ScheduleState: optionalText(row["scheduleState"]),
			SuggestScheduleWeekInfo: optionalText(row["suggestScheduleWeekInfo"]),
			Remark:                  optionalText(row["remark"]), ScheduleRemark: optionalText(row["scheduleRemark"]),
		},
		CampusJwID: intPointer(row["campusId"]), RoomTypeJwID: intPointer(row["roomTypeId"]),
	}}
}

func mapSection(lesson snapshot.Row, schedule *scheduleLesson, required sectionPeriods, weeks []int64, params []snapshot.Row, catalog sectionCatalog) (*SectionBuild, error) {
	id, ok := integer(lesson["id"])
	code := text(lesson["code"])

	semester, hasSemester := integer(lesson["semester_id"])
	if !ok || code == "" || !hasSemester {
		return nil, nil
	}
	var build SectionBuild
	if schedule != nil {
		build = schedule.build
	} else {
		// A present lesson can deliberately omit either count.
		build.StdCount = intPointer(lesson["stdCount"])
		build.LimitCount = intPointer(lesson["limitCount"])
	}
	row := &build.Section
	row.JwID, row.Code = id, code
	row.Credits = floatPointer(lesson["credits"])
	row.Period = intPointer(lesson["period"])
	row.RequiredWeeks = required.weeks
	for _, class := range catalog.classes {
		if class.NameCN == "" {
			return nil, fmt.Errorf("catalog class for section %d has no name", id)
		}
	}
	row.CatalogAdminClasses = catalog.classes
	if row.CatalogAdminClasses == nil {
		row.CatalogAdminClasses = []CatalogClassName{}
	}
	row.PeriodsPerWeek = floatPointer(lesson["periodsPerWeek"])
	if row.PeriodsPerWeek == nil {
		row.PeriodsPerWeek = required.perWeek
	}
	row.TimesPerWeek = required.timesPerWeek
	row.GraduateAndPostgraduate = boolean(lesson["graduateAndPostgraduate"])
	row.DateTimePlaceText = optionalText(lesson["dateTimePlaceText"])
	if catalog.people != nil {
		row.DateTimePlacePersonText = []string{}
		for _, value := range catalog.people {
			if value != "" {
				row.DateTimePlacePersonText = append(row.DateTimePlacePersonText, value)
			}
		}
	}
	if row.ActualPeriods == nil {
		row.ActualPeriods = required.total
	}
	if row.ActualPeriods == nil {
		if n := intPointer(lesson["period"]); n != nil {
			value := float64(*n)
			row.ActualPeriods = &value
		}
	}
	row.TheoryPeriods = required.theory
	row.PracticePeriods = required.practice
	row.ExperimentPeriods = required.experiment
	row.MachinePeriods = required.machine
	row.DesignPeriods = required.design
	row.TestPeriods = required.test
	row.SuggestScheduleWeeks = weeks
	if len(params) > 0 {
		row.ScheduleJsonParams = params
	}
	build.CourseJwID, build.SemesterJwID = catalog.course, semester
	build.ExamModeName, build.OpenDepartmentCode, build.TeachLanguageName = catalog.examMode, catalog.department, catalog.language
	return &build, nil
}

func LoadSections(ctx context.Context, source *snapshot.Database, minSemester int64, parentCourses map[int64]int64, teacherIDs map[TeacherNameKey]int64) ([]SectionBuild, []SectionTeacherPair, error) {
	const jw = "jw_ws_schedule_table_datum_result_lessonList"
	const catalog = "catalog_teach_lesson_list_for_teach"
	schedules := map[int64]*scheduleLesson{}
	if err := source.EachBorrowed(ctx, jw, func(row snapshot.Row) error {
		if id, ok := integer(row["id"]); ok {
			schedules[id] = mapScheduleLesson(row)
		}
		return nil
	}); err != nil {
		return nil, nil, err
	}
	weeks, err := groupedIntegers(ctx, source, jw+"_suggestScheduleWeeks", "value")
	if err != nil {
		return nil, nil, err
	}
	required, err := firstChildRow(ctx, source, jw+"_requiredPeriodInfo", mapRequiredPeriods)
	if err != nil {
		return nil, nil, err
	}
	params, err := groupedRows(ctx, source, jw+"_scheduleJsonParams")
	if err != nil {
		return nil, nil, err
	}
	classes, err := groupedChildren(ctx, source, catalog+"_adminClasses", func(row snapshot.Row) CatalogClassName {
		return CatalogClassName{NameCN: text(row["cn"]), NameEN: optionalText(row["en"])}
	})
	if err != nil {
		return nil, nil, err
	}
	departments, err := firstChildValue(ctx, source, catalog+"_openDepartment", "code", optionalText)
	if err != nil {
		return nil, nil, err
	}
	exams, err := firstChildValue(ctx, source, catalog+"_examMode", "cn", optionalText)
	if err != nil {
		return nil, nil, err
	}
	languages, err := firstChildValue(ctx, source, catalog+"_teachLang", "cn", optionalText)
	if err != nil {
		return nil, nil, err
	}
	people, err := groupedNames(ctx, source, catalog+"_dateTimePlacePersonText")
	if err != nil {
		return nil, nil, err
	}
	teachers, err := groupedNames(ctx, source, catalog+"_teacherAssignmentList")
	if err != nil {
		return nil, nil, err
	}
	result := make([]SectionBuild, 0, len(parentCourses))
	pairs := []SectionTeacherPair{}
	err = source.EachBorrowed(ctx, catalog, func(lesson snapshot.Row) error {
		semester, ok := integer(lesson["semester_id"])
		parent, hasParent := integer(lesson["store_id"])
		if !ok || semester < minSemester || !hasParent {
			return nil
		}
		course, exists := parentCourses[parent]
		if !exists {
			return fmt.Errorf("course identity missing for lesson parent %d", parent)
		}
		id, ok := integer(lesson["id"])
		if !ok {
			id = -1
		}
		schedule := schedules[id]
		store := int64(-1)
		if schedule != nil {
			store = schedule.store
		}
		// LoadCourses already resolved the first course child for this parent.
		details := sectionCatalog{
			course: course, classes: classes[parent], people: people[parent],
			examMode: exams[parent], department: departments[parent], language: languages[parent],
		}
		build, err := mapSection(lesson, schedule, required[store], weeks[store], params[store], details)
		if err != nil {
			return err
		}
		if build == nil {
			return nil
		}
		result = append(result, *build)
		for _, name := range teachers[parent] {
			if teacher, exists := teacherIDs[TeacherNameKey{build.JwID, name}]; exists {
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
	return upsertSections(tx, builds, refs, nil)
}

// A complete, unambiguous match lets PostgreSQL store the profile with the
// very same course and semester IDs that the section write resolves. Partial
// inputs still need the independent database checks and conflict accounting.
func matchingSectionProfiles(sections []SectionBuild, profiles []OfficialProfile, semesters map[int64]int64) map[int64]*OfficialProfile {
	if len(sections) == 0 || len(sections) != len(profiles) {
		return nil
	}
	byID := make(map[int64]*OfficialProfile, len(profiles))
	for i := range profiles {
		p := &profiles[i]
		if byID[p.JwID] != nil {
			return nil
		}
		byID[p.JwID] = p
	}
	// ValidateMappedSections has already rejected duplicate section IDs.
	for _, section := range sections {
		p := byID[section.JwID]
		if p == nil || p.CourseJwID != section.CourseJwID || p.SemesterJwID != section.SemesterJwID || semesters[section.SemesterJwID] == 0 {
			return nil
		}
	}
	return byID
}

func upsertSections(tx *gorm.DB, builds []SectionBuild, refs SectionReferences, profiles map[int64]*OfficialProfile) (map[int64]int64, error) {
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
	columns := []string{
		"code", "bizTypeId", "period", "requiredWeeks", "timesPerWeek", "stdCount", "limitCount",
		"selectedStdCount", "credits", "periodsPerWeek", "actualPeriods", "theoryPeriods", "practicePeriods",
		"experimentPeriods", "machinePeriods", "designPeriods", "testPeriods", "dateTimePlaceText",
		"scheduleState", "suggestScheduleWeekInfo", "remark", "scheduleRemark", "graduateAndPostgraduate",
		"catalogAdminClasses", "dateTimePlacePersonText", "suggestScheduleWeeks", "scheduleJsonParams",
		"courseId", "semesterId", "campusId", "examModeId", "openDepartmentId", "teachLanguageId", "roomTypeId",
	}
	if profiles == nil {
		return upsertJWRows(tx, rows, "Section", columns, func(row Section) int64 { return row.JwID })
	}
	type profiledSection struct {
		Section
		Document string `gorm:"column:officialProfile;type:jsonb"`
	}
	batch := make([]profiledSection, len(rows))
	for i, row := range rows {
		doc, err := profiles[row.JwID].PayloadJSON()
		if err != nil {
			return nil, err
		}
		batch[i] = profiledSection{row, doc}
	}
	return upsertJWRows(tx, batch, "Section", append(columns, "officialProfile"), func(row profiledSection) int64 { return row.JwID })
}
