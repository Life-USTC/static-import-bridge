package importer

import (
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresTeachingLookups(t *testing.T) {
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
		enabled := false
		english := "Title"
		role := "主讲"
		titles := []TeacherTitle{{JwID: 11, NameCN: "职称", NameEN: &english, Code: "T", Enabled: &enabled}}
		types := []TeacherLessonType{{JwID: 22, NameCN: "授课", Code: "L", Role: &role, Enabled: &enabled}}
		batches := []ExamBatch{{JwID: 33, NameCN: "批次"}, {JwID: 44, NameCN: "批次"}}
		ids, err := UpsertTeacherTitles(tx, titles)
		if err != nil {
			return err
		}
		titleID := ids[11]
		if titleID == 0 {
			t.Fatal("title ID missing")
		}
		typeIDs, err := UpsertTeacherLessonTypes(tx, types)
		if err != nil {
			return err
		}
		batchIDs, err := UpsertExamBatches(tx, batches)
		if err != nil {
			return err
		}
		if batchIDs[33] == 0 || batchIDs[44] == batchIDs[33] {
			t.Fatal("same-name exam batches merged")
		}
		// ctid changes on every UPDATE, including updates in the same transaction.
		var before, after string
		if err = tx.Raw(`SELECT ctid::text FROM "TeacherTitle" WHERE "jwId"=11`).Scan(&before).Error; err != nil {
			return err
		}
		replay, err := UpsertTeacherTitles(tx, titles)
		if err != nil {
			return err
		}
		if replay[11] != titleID {
			t.Fatal("title ID changed")
		}
		if err = tx.Raw(`SELECT ctid::text FROM "TeacherTitle" WHERE "jwId"=11`).Scan(&after).Error; err != nil {
			return err
		}
		if before != after {
			t.Fatal("unchanged title rewritten")
		}
		titles[0].Enabled = nil
		titles[0].NameEN = nil
		if _, err = UpsertTeacherTitles(tx, titles); err != nil {
			return err
		}
		var title TeacherTitle
		if err = tx.First(&title, "id = ?", titleID).Error; err != nil {
			return err
		}
		if title.Enabled != nil || title.NameEN != nil {
			t.Fatal("optional title fields not cleared")
		}
		types[0].Role = nil
		types[0].Enabled = nil
		if _, err = UpsertTeacherLessonTypes(tx, types); err != nil {
			return err
		}
		var lessonType TeacherLessonType
		if err = tx.First(&lessonType, "id = ?", typeIDs[22]).Error; err != nil {
			return err
		}
		if lessonType.Role != nil || lessonType.Enabled != nil {
			t.Fatal("optional lesson-type fields not cleared")
		}
		batches[0].NameCN = "更新批次"
		updated, err := UpsertExamBatches(tx, batches)
		if err != nil {
			return err
		}
		if updated[33] != batchIDs[33] {
			t.Fatal("exam batch identity changed")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
