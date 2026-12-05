package importer

import (
	"errors"
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresMissingSnapshotRows(t *testing.T) {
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
		courses, err := UpsertCourses(tx, []CourseBuild{{JwID: 2901, Code: "RECONCILE", NameCN: "reconciliation"}}, nil, false)
		if err != nil {
			return err
		}
		sections := []Section{{JwID: 2902, Code: "scope", CourseID: courses[2901]}, {JwID: 2903, Code: "outside", CourseID: courses[2901]}}
		if err = tx.Create(&sections).Error; err != nil {
			return err
		}
		exams := make([]Exam, 1003)
		for i := range exams {
			exams[i] = Exam{JwID: int64(3000 + i), SectionID: sections[0].ID, Monitors: []ExamMonitor{}}
		}
		exams[1002].SectionID = sections[1].ID
		if err = tx.CreateInBatches(&exams, 500).Error; err != nil {
			return err
		}
		room := ExamRoom{ExamID: exams[1].ID, Room: "stale exam room", Count: 1}
		if err = tx.Create(&room).Error; err != nil {
			return err
		}
		groups := []ScheduleGroup{{JwID: 2904, SectionID: sections[0].ID}, {JwID: 2905, SectionID: sections[0].ID}, {JwID: 2906, SectionID: sections[1].ID}}
		if err = tx.Create(&groups).Error; err != nil {
			return err
		}
		scope := []int64{sections[0].ID, sections[0].ID}
		checkCount := func(model any, query string, ids []int64, want int64) error {
			var count int64
			if err := tx.Model(model).Where(query, ids).Count(&count).Error; err != nil {
				return err
			}
			if count != want {
				t.Fatalf("%T count %d, want %d", model, count, want)
			}
			return nil
		}
		// Empty scope never means global replacement.
		if err = ReconcileExams(tx, nil, nil); err != nil {
			return err
		}
		if err = checkCount(&Exam{}, `"sectionId" IN ?`, scope, 1002); err != nil {
			return err
		}
		cleanup := func(inner *gorm.DB) error {
			if err := ReconcileExams(inner, scope, []int64{exams[0].JwID}); err != nil {
				return err
			}
			return ReconcileScheduleGroups(inner, scope, []int64{groups[0].JwID})
		}
		abort := errors.New("rollback missing rows")
		if err = tx.Transaction(func(inner *gorm.DB) error {
			if err := cleanup(inner); err != nil {
				return err
			}
			return abort
		}); !errors.Is(err, abort) {
			return err
		}
		if err = checkCount(&Exam{}, `"sectionId" IN ?`, scope, 1002); err != nil {
			return err
		}
		if err = checkCount(&ExamRoom{}, `"examId" IN ?`, []int64{room.ExamID}, 1); err != nil {
			return err
		}
		if err = cleanup(tx); err != nil {
			return err
		}
		if err = cleanup(tx); err != nil {
			return err
		}
		for _, model := range []any{&Exam{}, &ScheduleGroup{}} {
			if err = checkCount(model, `"sectionId" IN ?`, scope, 1); err != nil {
				return err
			}
			if err = checkCount(model, `"sectionId" IN ?`, []int64{sections[1].ID}, 1); err != nil {
				return err
			}
		}
		if err = checkCount(&ExamRoom{}, `"examId" IN ?`, []int64{room.ExamID}, 0); err != nil {
			return err
		}
		var keptExam Exam
		if err = tx.First(&keptExam, "id = ?", exams[0].ID).Error; err != nil {
			return err
		}
		var keptGroup ScheduleGroup
		if err = tx.First(&keptGroup, "id = ?", groups[0].ID).Error; err != nil {
			return err
		}
		// A validated empty result removes all rows in the selected scope only.
		if err = ReconcileExams(tx, scope, nil); err != nil {
			return err
		}
		if err = ReconcileScheduleGroups(tx, scope, nil); err != nil {
			return err
		}
		for _, model := range []any{&Exam{}, &ScheduleGroup{}} {
			if err = checkCount(model, `"sectionId" IN ?`, scope, 0); err != nil {
				return err
			}
			if err = checkCount(model, `"sectionId" IN ?`, []int64{sections[1].ID}, 1); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
