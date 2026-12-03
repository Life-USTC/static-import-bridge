package importer

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"gorm.io/gorm"
)

func TestPostgresExamSnapshotAndRooms(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	path := filepath.Join(t.TempDir(), "snapshot.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../tests/fixtures/static-loader-snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	exams, err := LoadExams(t.Context(), source, map[int64]bool{101: true})
	if err != nil || len(exams) != 1 {
		t.Fatalf("%+v %v", exams, err)
	}
	ignored, err := LoadExams(t.Context(), source, nil)
	if err != nil || len(ignored) != 0 {
		t.Fatal("exam escaped imported-section scope")
	}
	courses, parents, err := LoadCourses(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	semesters, err := LoadSemesters(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	infra, err := LoadInfrastructure(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	sections, _, err := LoadSections(t.Context(), source, 401, parents, nil)
	if err != nil {
		t.Fatal(err)
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	var examIDs map[int64]int64
	var sectionIDs map[int64]int64
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		courses, err := UpsertCourses(tx, courses, nil, false)
		if err != nil {
			return err
		}
		semesters, err := UpsertSemesters(tx, semesters)
		if err != nil {
			return err
		}
		campuses, err := UpsertCampuses(tx, infra.Campuses)
		if err != nil {
			return err
		}
		types, err := UpsertRoomTypes(tx, infra.RoomTypes)
		if err != nil {
			return err
		}
		sectionIDs, err = UpsertSections(tx, sections, SectionReferences{Courses: courses, Semesters: semesters, Campuses: campuses, RoomTypes: types})
		if err != nil {
			return err
		}
		groups, err := LoadScheduleGroups(t.Context(), source, map[int64]bool{101: true})
		if err != nil {
			return err
		}
		groupIDs, err := UpsertScheduleGroups(tx, groups, sectionIDs)
		if err != nil {
			return err
		}
		if len(groups) != 1 || groupIDs[groups[0].JwID] == 0 {
			t.Fatal("schedule group not imported")
		}
		var group ScheduleGroup
		if err = tx.First(&group, "id = ?", groupIDs[groups[0].JwID]).Error; err != nil {
			return err
		}
		if group.SectionID != sectionIDs[101] {
			t.Fatal("schedule group section relation")
		}
		examIDs, err = UpsertExams(tx, exams, sectionIDs, nil)
		if err != nil {
			return err
		}
		return WriteExamRooms(tx, exams, examIDs)
	})
	if err != nil {
		t.Fatal(err)
	}
	examID := examIDs[exams[0].JwID]
	var persisted Exam
	if err = db.First(&persisted, "id = ?", examID).Error; err != nil {
		t.Fatal(err)
	}
	if persisted.SectionID != sectionIDs[101] || persisted.ExamDate == nil || len(persisted.Monitors) != 0 {
		t.Fatalf("persisted %+v", persisted)
	}
	var rooms []ExamRoom
	if err = db.Where(`"examId" = ?`, examID).Find(&rooms).Error; err != nil || len(rooms) != 1 || rooms[0].Room != "Fixture exam room" {
		t.Fatalf("rooms %+v %v", rooms, err)
	}
	rollback := errors.New("rollback room replacement")
	changed := append([]ExamBuild(nil), exams...)
	changed[0].Rooms = []ExamRoom{{Room: "replacement", Count: 10}}
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		if err := WriteExamRooms(tx, changed, examIDs); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	rooms = nil
	if err = db.Where(`"examId" = ?`, examID).Find(&rooms).Error; err != nil || len(rooms) != 1 || rooms[0].Room != "Fixture exam room" {
		t.Fatal("rollback lost rooms")
	}
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		replay, err := UpsertExams(tx, exams, sectionIDs, nil)
		if err != nil {
			return err
		}
		if replay[exams[0].JwID] != examID {
			t.Fatal("exam ID changed")
		}
		if err = WriteExamRooms(tx, changed, replay); err != nil {
			return err
		}
		if _, err = UpsertExams(tx, exams, nil, nil); err == nil {
			t.Fatal("missing section accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rooms = nil
	if err = db.Where(`"examId" = ?`, examID).Find(&rooms).Error; err != nil || len(rooms) != 1 || rooms[0].Room != "replacement" {
		t.Fatal("replacement not committed")
	}
}
