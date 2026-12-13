package importer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

var lookupOrder = []LookupKind{CourseCategory, CourseClassify, CourseGradation, CourseType, EducationLevel, ClassType, ExamMode, TeachLanguage}

type academicPlan struct {
	slots            *scheduleSummary
	skippedSemesters map[string]bool
	parentCourses    map[int64]int64
	Infrastructure
	TeachingLookups
	Semesters             []Semester
	Departments           []Department
	Placeholders          []DepartmentPlaceholder
	Courses, OfficialOnly []CourseBuild
	Lookups               map[LookupKind][]Lookup
	Teachers              []Teacher
	Sections              []SectionBuild
	Groups                []ScheduleGroup
	TeacherPairs          []SectionTeacherPair
	Assignments           []TeacherAssignmentBuild
	ClassPairs            []AdminClassSectionPair
	Exams                 []ExamBuild
	Profiles              CatalogProfiles
	Digests               map[string]string
	ScheduleCount         int
	profileContext        string
	reusedProfiles        bool
}

func missingDepartments(departments []Department, sections []SectionBuild, teachers []Teacher) []DepartmentPlaceholder {
	known := map[string]bool{}
	for _, v := range departments {
		known[v.Code] = true
	}
	var result []DepartmentPlaceholder
	collect := func(ptr *string) {
		if ptr == nil || *ptr == "" || known[*ptr] {
			return
		}
		known[*ptr] = true
		result = append(result, DepartmentPlaceholder{*ptr, *ptr})
	}
	for _, v := range sections {
		collect(v.OpenDepartmentCode)
	}
	for _, v := range teachers {
		collect(v.DepartmentCode)
	}
	slices.SortFunc(result, func(a, b DepartmentPlaceholder) int { return compareWire(a.Code, b.Code) })
	return result
}

func buildAcademicPlan(ctx context.Context, source *snapshot.Database, scope Completeness) (*academicPlan, error) {
	return planAcademicInputs(ctx, source, scope, nil, nil)
}

func planAcademicInputs(ctx context.Context, source *snapshot.Database, scope Completeness, inputs snapshot.Fingerprints, last *academicReference) (*academicPlan, error) {
	p := &academicPlan{Lookups: map[LookupKind][]Lookup{}, Digests: map[string]string{}}
	var err error
	var previousSchedule *academicReference
	if last.onlySchedules(inputs, scope) {
		previousSchedule = last
		v := &last.plan
		p.Infrastructure, p.TeachingLookups = v.Infrastructure, v.TeachingLookups
		p.Semesters, p.Departments = v.Semesters, v.Departments
		p.Courses, p.parentCourses, p.Lookups = v.Courses, v.parentCourses, v.Lookups
	} else if err = p.loadReferences(ctx, source); err != nil {
		return nil, err
	}
	teachers, err := LoadTeachers(ctx, source)
	if err != nil {
		return nil, err
	}
	p.Teachers = teachers.Teachers
	p.Sections, p.TeacherPairs, err = LoadSections(ctx, source, scope.CatalogMinSemester, p.parentCourses, teachers.CatalogIDs)
	if err != nil {
		return nil, err
	}
	if err = ValidateMappedSections(scope.SectionJwIDs, p.Sections); err != nil {
		return nil, err
	}
	p.Placeholders = missingDepartments(p.Departments, p.Sections, p.Teachers)
	selected, examIDs := map[int64]bool{}, map[int64]bool{}
	for _, row := range p.Sections {
		selected[row.JwID] = true
		if slices.Contains(scope.ExamSemesterJwIDs, row.SemesterJwID) {
			examIDs[row.JwID] = true
		}
	}
	if p.Groups, err = LoadScheduleGroups(ctx, source, selected); err != nil {
		return nil, err
	}
	if p.Assignments, p.ClassPairs, err = LoadTeacherAssignments(ctx, source, selected); err != nil {
		return nil, err
	}
	if p.Exams, err = LoadExams(ctx, source, examIDs); err != nil {
		return nil, err
	}
	if len(inputs) > 0 {
		p.prepareSchedules(source.ScheduleFingerprints(ctx, inputs))
	}
	if err = p.hashSemesters(ctx, source, scope, selected, previousSchedule); err != nil {
		return nil, err
	}
	if len(inputs) > 0 {
		p.profileContext, err = p.referenceContext()
		if err != nil {
			return nil, err
		}
		if last != nil && p.profileContext == last.plan.profileContext &&
			inputs.SameTables(last.inputs, courseProfileTables...) &&
			inputs.SameTables(last.inputs, sectionProfileTables...) {
			p.OfficialOnly = last.plan.OfficialOnly
			p.Profiles = last.plan.Profiles
			p.Digests[officialProfilesGroup] = last.plan.Digests[officialProfilesGroup]
			p.Digests[sectionReferenceGroup] = last.plan.Digests[sectionReferenceGroup]
			p.reusedProfiles = true
			return p, p.hashCore()
		}
	}
	if p.Profiles, err = LoadCatalogProfiles(ctx, source); err != nil {
		return nil, err
	}
	p.OfficialOnly = OfficialCourseBuilds(p.Courses, p.Profiles)
	if err = p.hashReferences(ctx); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *academicPlan) loadReferences(ctx context.Context, source *snapshot.Database) error {
	var err error
	if p.Infrastructure, err = LoadInfrastructure(ctx, source); err != nil {
		return err
	}
	if p.Semesters, err = LoadSemesters(ctx, source); err != nil {
		return err
	}
	if p.Departments, err = LoadDepartments(ctx, source); err != nil {
		return err
	}
	p.Courses, p.parentCourses, err = LoadCourses(ctx, source)
	if err != nil {
		return err
	}
	for _, kind := range lookupOrder {
		if p.Lookups[kind], err = LoadLookups(ctx, source, kind); err != nil {
			return err
		}
	}
	if p.TeachingLookups, err = LoadTeachingLookups(ctx, source); err != nil {
		return err
	}

	return nil
}

type termDigest struct {
	groupHash
	sections     []SectionBuild
	groups       []ScheduleGroup
	teachers     []SectionTeacherPair
	assignments  []TeacherAssignmentBuild
	classes      []AdminClassSectionPair
	exams        []ExamBuild
	hasSchedules bool
}

func (p *academicPlan) hashSemesters(ctx context.Context, source *snapshot.Database, scope Completeness, selected map[int64]bool, last *academicReference) error {
	columns, err := source.Fields(ctx, "jw_ws_schedule_table_datum_result_lessonList_scheduleJsonParams")
	if err != nil {
		return err
	}
	byTerm := map[int64]*termDigest{}
	bySection := map[int64]*termDigest{}
	for _, r := range p.Sections {
		term := byTerm[r.SemesterJwID]
		if term == nil {
			term = &termDigest{groupHash: newGroupHash()}
			byTerm[r.SemesterJwID] = term
		}
		term.sections = append(term.sections, r)
		bySection[r.JwID] = term
	}
	for _, r := range p.Groups {
		t := bySection[r.SectionJwID]
		t.groups = append(t.groups, r)
	}
	for _, r := range p.Assignments {
		t := bySection[r.SectionJwID]
		t.assignments = append(t.assignments, r)
	}
	for _, r := range p.ClassPairs {
		t := bySection[r.SectionJwID]
		t.classes = append(t.classes, r)
	}
	for _, r := range p.Exams {
		t := bySection[r.SectionJwID]
		t.exams = append(t.exams, r)
	}
	filter := p.changedScheduleTerms(byTerm, last)
	for term, t := range byTerm {
		if p.skippedSemesters[semesterGroup(term)] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		addRows(t.groupHash, t.sections, func(v SectionBuild) json.RawMessage { return sectionLine(v, columns) })
		addRows(t.groupHash, t.groups, scheduleGroupLine)
		t.sections = nil
		t.groups = nil
	}
	_, pairs, err := readSchedules(ctx, source, selected, snapshot.ScheduleScan{Terms: filter}, func(term int64, slots []ScheduleBuild) error {
		t := byTerm[term]
		if t == nil || t.hasSchedules {
			return fmt.Errorf("unexpected schedule semester %d", term)
		}
		var digest scheduleDigest
		lines := make([]string, len(slots))
		for i := range slots {
			if bySection[slots[i].SectionJwID] != t {
				return errors.New("schedule outside its section semester")
			}
			line, err := digest.line(&slots[i])
			if err != nil {
				return err
			}
			lines[i] = line
		}
		t.add(lines)
		t.hasSchedules = true
		p.ScheduleCount += len(slots)
		if p.slots != nil {
			p.slots.counts[term] = len(slots)
		}
		return nil
	})
	if err != nil {
		return err
	}
	p.TeacherPairs = append(p.TeacherPairs, pairs...)
	for _, r := range p.TeacherPairs {
		t := bySection[r.SectionJwID]
		t.teachers = append(t.teachers, r)
	}
	for term, t := range byTerm {
		if p.skippedSemesters[semesterGroup(term)] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !t.hasSchedules {
			t.add(nil)
		}
		addRows(t.groupHash, t.teachers, sectionTeacherLine)
		addRows(t.groupHash, t.assignments, assignmentLine)
		addRows(t.groupHash, t.classes, classLine)
		addRows(t.groupHash, t.exams, examLine)
		t.add([]string{strconv.FormatBool(slices.Contains(scope.ExamSemesterJwIDs, term))})
		p.Digests[semesterGroup(term)] = t.sum()
	}
	return nil
}

func (p *academicPlan) hashReferences(ctx context.Context) error {
	profiles := newGroupHash()
	if err := profiles.profiles(ctx, p.Profiles.Courses, false); err != nil {
		return err
	}
	if err := profiles.profiles(ctx, p.Profiles.Sections, true); err != nil {
		return err
	}
	var courseKeys, sectionKeys []string
	for _, r := range p.Courses {
		line, err := encodeProfileJSON([]any{r.JwID, r.Code})
		if err != nil {
			return err
		}
		courseKeys = append(courseKeys, line)
	}
	for _, r := range p.Sections {
		line, err := sectionIdentity(r)
		if err != nil {
			return err
		}
		sectionKeys = append(sectionKeys, line)
	}
	profiles.add(courseKeys)
	profiles.add(sectionKeys)
	profiles.add([]string{strconv.Itoa(p.Profiles.CourseIdentityConflicts), strconv.Itoa(p.Profiles.SectionIdentityConflicts)})
	p.Digests[officialProfilesGroup] = profiles.sum()

	reference := newGroupHash()
	p.addReferenceKeys(reference)
	// The merged official-only courses still contain the original payloadJson
	// here, even though the write plan needs only their typed metadata.
	officialIDs := map[int64]bool{}
	for _, c := range p.OfficialOnly {
		officialIDs[c.JwID] = true
	}
	var official []OfficialProfile
	for _, c := range p.Profiles.Courses {
		if officialIDs[c.JwID] {
			official = append(official, c)
		}
	}
	if err := reference.profiles(ctx, official, false); err != nil {
		return err
	}
	p.addReferenceLookups(reference)
	p.Digests[sectionReferenceGroup] = reference.sum()

	return p.hashCore()
}

func (p *academicPlan) addReferenceKeys(reference groupHash) {
	addRows(reference, p.Semesters, semesterLine)
	addRows(reference, p.Departments, departmentLine)
	addRows(reference, p.Placeholders, placeholderLine)
	addRows(reference, p.Courses, courseLine)
}

func (p *academicPlan) addReferenceLookups(reference groupHash) {
	addRows(reference, p.Teachers, teacherLine)
	for _, kind := range lookupOrder {
		addRows(reference, p.Lookups[kind], lookupLine)
	}
	addRows(reference, p.Titles, titleLine)
	addRows(reference, p.LessonTypes, lessonTypeLine)
	addRows(reference, p.ExamBatches, examBatchLine)
	addRows(reference, p.Campuses, campusKey)
	addRows(reference, p.RoomTypes, roomTypeKey)
	addRows(reference, p.Buildings, buildingKey)
	addRows(reference, p.Rooms, roomKey)
	addRows(reference, p.AdminClasses, AdminClass.key)
}

// A profile digest also incorporates its mapped course and section identities.
// Check those and all reference rows before reusing the two persisted digests.
// Changing an enrollment count alone does not invalidate official documents.
func (p *academicPlan) referenceContext() (string, error) {
	reference := newGroupHash()
	p.addReferenceKeys(reference)
	p.addReferenceLookups(reference)
	sections := make([]string, len(p.Sections))
	for i, row := range p.Sections {
		line, err := sectionIdentity(row)
		if err != nil {
			return "", err
		}
		sections[i] = line
	}
	reference.add(sections)
	return reference.sum(), nil
}

func sectionIdentity(row SectionBuild) (string, error) {
	return encodeProfileJSON([]any{row.JwID, row.Code, row.CourseJwID, row.SemesterJwID})
}

func (p *academicPlan) hashCore() error {
	// Group names are part of the cache identity. Removing a semester must
	// invalidate previews even if all remaining rows are unchanged.
	core := newGroupHash()
	lines := make([]string, 0, len(p.Digests))
	for key, value := range p.Digests {
		line, err := encodeProfileJSON([2]string{key, value})
		if err != nil {
			return err
		}
		lines = append(lines, line)
	}
	core.add(lines)
	p.Digests[sectionCoreGroup] = core.sum()
	return nil
}
