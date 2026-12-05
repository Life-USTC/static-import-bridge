package importer

import (
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresTeacherIdentity(t *testing.T) {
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
		department := Department{Code: "Teacher department", NameCN: "Teacher department"}
		if err := tx.Create(&department).Error; err != nil {
			return err
		}
		code := department.Code
		email := "teacher@example.test"
		builds := []Teacher{{JwID: 111, NameCN: "同名", Email: &email, DepartmentCode: &code}, {JwID: 222, NameCN: "同名"}}
		ids, err := UpsertTeachers(tx, builds, map[string]int64{code: department.ID})
		if err != nil {
			return err
		}
		if ids[111] == 0 || ids[222] == 0 || ids[111] == ids[222] {
			t.Fatal("same-name teachers coalesced")
		}
		builds[0].Email = nil
		builds[0].DepartmentCode = nil
		replay, err := UpsertTeachers(tx, builds, nil)
		if err != nil {
			return err
		}
		if replay[111] != ids[111] {
			t.Fatal("teacher identity changed")
		}
		var teacher Teacher
		if err = tx.First(&teacher, `"jwId" = ?`, 111).Error; err != nil {
			return err
		}
		if teacher.Email != nil || teacher.DepartmentID != nil {
			t.Fatal("refresh did not clear absent metadata")
		}
		builds[0].DepartmentCode = &code
		if _, err = UpsertTeachers(tx, builds, nil); err == nil {
			t.Fatal("unresolved teacher department accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
