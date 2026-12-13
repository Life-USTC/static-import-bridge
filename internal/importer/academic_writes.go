package importer

import (
	"context"
	"fmt"
	"slices"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

type academicIDs struct {
	SectionReferences
	teachers, lessonTypes, titles, examBatches, rooms, classes map[int64]int64
}

func (p *academicPlan) writeReferences(tx *gorm.DB) (refs academicIDs, blocked map[int64]bool, err error) {
	if refs.Semesters, err = UpsertSemesters(tx, p.Semesters); err != nil {
		return
	}
	if refs.Departments, err = UpsertDepartments(tx, p.Departments, p.Placeholders); err != nil {
		return
	}
	fallback := map[LookupKind][]string{}
	for _, course := range p.OfficialOnly {
		for key, name := range map[LookupKind]*string{CourseCategory: course.Category, CourseClassify: course.Classify, CourseType: course.Type} {
			if name != nil {
				fallback[key] = append(fallback[key], *name)
			}
		}
	}
	lookups := map[LookupKind]map[string]int64{}
	for _, kind := range lookupOrder {
		if lookups[kind], err = UpsertLookups(tx, kind, p.Lookups[kind], fallback[kind]); err != nil {
			return
		}
	}
	refs.ExamModes, refs.TeachLanguages = lookups[ExamMode], lookups[TeachLanguage]
	if refs.Courses, err = UpsertCourses(tx, p.Courses, lookups, false); err != nil {
		return
	}
	if blocked, err = FindOfficialCourseConflicts(tx, p.Profiles); err != nil {
		return
	}
	official := slices.DeleteFunc(slices.Clone(p.OfficialOnly), func(c CourseBuild) bool { return blocked[c.JwID] })
	if _, err = UpsertCourses(tx, official, lookups, true); err != nil {
		return
	}
	if refs.titles, err = UpsertTeacherTitles(tx, p.Titles); err != nil {
		return
	}
	if refs.lessonTypes, err = UpsertTeacherLessonTypes(tx, p.LessonTypes); err != nil {
		return
	}
	if refs.examBatches, err = UpsertExamBatches(tx, p.ExamBatches); err != nil {
		return
	}
	if refs.teachers, err = UpsertTeachers(tx, p.Teachers, refs.Departments); err != nil {
		return
	}
	if refs.Campuses, err = UpsertCampuses(tx, p.Campuses); err != nil {
		return
	}
	if refs.RoomTypes, err = UpsertRoomTypes(tx, p.RoomTypes); err != nil {
		return
	}
	buildings, err := UpsertBuildings(tx, p.Buildings, refs.Campuses)
	if err != nil {
		return
	}
	if refs.rooms, err = UpsertRooms(tx, p.Rooms, buildings, refs.RoomTypes); err != nil {
		return
	}
	refs.classes, err = UpsertAdminClasses(tx, p.AdminClasses)
	return
}

type sectionScope struct {
	ids              map[int64]int64
	selected         map[int64]bool
	terms            map[int64]bool
	order, all, exam []int64
	wroteProfiles    bool
}

func (p *academicPlan) writeSections(tx *gorm.DB, refs SectionReferences, scope Completeness, changed map[string]bool) (sectionScope, error) {
	out := sectionScope{ids: map[int64]int64{}, selected: map[int64]bool{}, terms: map[int64]bool{}}
	sections := slices.DeleteFunc(p.Sections, func(v SectionBuild) bool { return !changed[semesterGroup(v.SemesterJwID)] })
	var profiles map[int64]*OfficialProfile
	if changed[officialProfilesGroup] && p.Profiles.SectionIdentityConflicts == 0 && len(sections) == len(p.Sections) {
		profiles = matchingSectionProfiles(sections, p.Profiles.Sections, refs.Semesters)
	}
	for batch := range slices.Chunk(sections, 500) {
		ids, err := upsertSections(tx, batch, refs, profiles)
		if err != nil {
			return out, err
		}
		for _, row := range batch {
			id, ok := ids[row.JwID]
			if !ok {
				return out, fmt.Errorf("section %d did not resolve", row.JwID)
			}
			out.ids[row.JwID] = id
			out.selected[row.JwID] = true
			out.order = append(out.order, row.JwID)
			out.all = append(out.all, id)
			term := row.SemesterJwID
			out.terms[term] = true
			if slices.Contains(scope.ExamSemesterJwIDs, term) {
				out.exam = append(out.exam, id)
			}
		}
	}
	out.wroteProfiles = profiles != nil
	p.Sections = nil
	return out, nil
}

func (s sectionScope) writeSchedules(ctx context.Context, tx *gorm.DB, source *snapshot.Database, refs academicIDs, groups map[int64]int64) error {
	if len(s.ids) == 0 {
		return nil
	}
	// The advisory lock serializes imports, and every batch below owns
	// a disjoint section set. On an empty target this avoids scanning all
	// earlier inserts for each successive batch in the same transaction.
	var initial []Schedule
	if err := tx.Select("id").Limit(1).Find(&initial).Error; err != nil {
		return err
	}
	writer := scheduleWriter{tx: tx, sections: s.ids, groups: groups, rooms: refs.rooms, teachers: refs.teachers, emptyAtStart: len(initial) == 0}
	scan := snapshot.ScheduleScan{SectionOrder: s.order}
	if len(s.terms) <= 4 {
		scan.Terms = sortedKeys(s.terms)
	}
	batches := slices.Collect(slices.Chunk(s.all, scheduleBatchSections))
	_, _, err := readSchedules(ctx, source, s.selected, scan, func(index int64, rows []ScheduleBuild) error {
		if index < 0 || index >= int64(len(batches)) || batches[index] == nil {
			return fmt.Errorf("unexpected schedule batch %d in write pass", index)
		}
		ids := batches[index]
		batches[index] = nil
		return writer.write(rows, ids)
	})
	if err != nil {
		return err
	}
	// Batches with no remaining slots still need stale rows removed.
	for _, ids := range batches {
		if ids == nil {
			continue
		}
		if err = writer.write(nil, ids); err != nil {
			return err
		}
	}
	return nil
}

func (p *academicPlan) writeHistory(ctx context.Context, tx *gorm.DB, source *snapshot.Database, refs academicIDs, s sectionScope) error {
	if len(s.ids) == 0 {
		return nil
	}
	groups := slices.DeleteFunc(p.Groups, func(v ScheduleGroup) bool { return !s.selected[v.SectionJwID] })
	groupIDs, err := UpsertScheduleGroups(tx, groups, s.ids)
	if err != nil {
		return err
	}
	teachers := slices.DeleteFunc(p.TeacherPairs, func(v SectionTeacherPair) bool { return !s.selected[v.SectionJwID] })
	if err = WriteSectionTeachers(tx, teachers, s.ids, refs.teachers, s.all); err != nil {
		return err
	}
	assignments := slices.DeleteFunc(p.Assignments, func(v TeacherAssignmentBuild) bool { return !s.selected[v.SectionJwID] })
	if err = WriteTeacherAssignments(tx, assignments, s.ids, refs.teachers, refs.lessonTypes, refs.titles); err != nil {
		return err
	}
	classes := slices.DeleteFunc(p.ClassPairs, func(v AdminClassSectionPair) bool { return !s.selected[v.SectionJwID] })
	if err = WriteAdminClassSections(tx, classes, s.ids, refs.classes); err != nil {
		return err
	}
	p.TeacherPairs, p.Assignments, p.ClassPairs = nil, nil, nil
	if err = s.writeSchedules(ctx, tx, source, refs, groupIDs); err != nil {
		return err
	}
	exams := slices.DeleteFunc(p.Exams, func(v ExamBuild) bool { return !s.selected[v.SectionJwID] })
	examIDs, err := UpsertExams(tx, exams, s.ids, refs.examBatches)
	if err != nil {
		return err
	}
	if err = WriteExamRooms(tx, exams, examIDs); err != nil {
		return err
	}
	currentGroups := make([]int64, len(groups))
	for i, row := range groups {
		currentGroups[i] = row.JwID
	}
	if err = ReconcileScheduleGroups(tx, s.all, currentGroups); err != nil {
		return err
	}
	currentExams := make([]int64, len(exams))
	for i, row := range exams {
		currentExams[i] = row.JwID
	}
	return ReconcileExams(tx, s.exam, currentExams)
}
