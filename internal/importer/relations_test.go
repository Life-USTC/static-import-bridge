package importer

import (
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresRelationScope(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		courses, err := UpsertCourses(tx, []CourseBuild{{JwID: 901, Code: "REL", NameCN: "relation fixture"}}, nil, false)
		if err != nil {
			return err
		}
		sections := []Section{{JwID: 902, Code: "REL1", CourseID: courses[901]}, {JwID: 903, Code: "REL2", CourseID: courses[901]}}
		if err = tx.Create(&sections).Error; err != nil {
			return err
		}
		teachers, err := UpsertTeachers(tx, []Teacher{{JwID: 904, NameCN: "relation teacher"}}, nil)
		if err != nil {
			return err
		}
		sectionIDs := map[int64]int64{902: sections[0].ID, 903: sections[1].ID}
		pairs := []SectionTeacherPair{{902, 904}, {902, 904}, {903, 904}}
		if err = WriteSectionTeachers(tx, pairs, sectionIDs, teachers, mapValues(sectionIDs)); err != nil {
			return err
		}
		if err = WriteSectionTeachers(tx, nil, sectionIDs, teachers, []int64{sections[0].ID}); err != nil {
			return err
		}
		var outside SectionTeacher
		if err = tx.Where(`"sectionId" = ?`, sections[1].ID).First(&outside).Error; err != nil {
			return err
		}
		if outside.RetiredAt != nil {
			t.Fatal("out-of-scope relation retired")
		}
		var count int64
		if err = tx.Table("_SectionTeachers").Where(`"A" = ?`, sections[1].ID).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			t.Fatal("out-of-scope legacy link deleted")
		}
		classes, err := UpsertAdminClasses(tx, []AdminClass{{JwID: 905, NameCN: "relation class"}})
		if err != nil {
			return err
		}
		if err = WriteAdminClassSections(tx, []AdminClassSectionPair{{905, 902}, {905, 902}, {905, 903}}, sectionIDs, classes); err != nil {
			return err
		}
		if err = WriteAdminClassSections(tx, nil, map[int64]int64{902: sections[0].ID}, classes); err != nil {
			return err
		}
		if err = tx.Table("_SectionAdminClasses").Where(`"B" = ?`, sections[1].ID).Count(&count).Error; err != nil {
			return err
		}
		if count != 1 {
			t.Fatal("out-of-scope admin link deleted")
		}
		period := 1.25
		assignments := []TeacherAssignmentBuild{{SectionJwID: 902, TeacherJwID: 904, TeacherAssignment: TeacherAssignment{Period: &period, WeekIndices: []int64{1, 3}}}, {SectionJwID: 902, TeacherJwID: 904}}
		if err = WriteTeacherAssignments(tx, assignments, sectionIDs, teachers, nil, nil); err != nil {
			return err
		}
		var rows []TeacherAssignment
		if err = tx.Where(`"sectionId" = ?`, sections[0].ID).Find(&rows).Error; err != nil {
			return err
		}
		if len(rows) != 1 || rows[0].Period == nil || *rows[0].Period != period || len(rows[0].WeekIndices) != 2 {
			t.Fatal("assignment dedup/JSON/precision")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
