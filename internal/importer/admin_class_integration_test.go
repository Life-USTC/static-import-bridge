package importer

import (
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresAdminClassIdentity(t *testing.T) {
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
		code := "A"
		enabled := false
		rows := []AdminClass{{JwID: 700, Code: &code, NameCN: "同名班级", Enabled: &enabled}, {JwID: 701, Code: &code, NameCN: "同名班级"}}
		ids, err := UpsertAdminClasses(tx, rows)
		if err != nil {
			return err
		}
		if ids[700] == 0 || ids[700] == ids[701] {
			t.Fatal("admin identities coalesced")
		}
		rows[0].Code = nil
		rows[0].Enabled = nil
		replay, err := UpsertAdminClasses(tx, rows)
		if err != nil {
			return err
		}
		if replay[700] != ids[700] {
			t.Fatal("class ID changed")
		}
		var row AdminClass
		if err = tx.First(&row, "id = ?", ids[700]).Error; err != nil {
			return err
		}
		if row.Code != nil || row.Enabled != nil {
			t.Fatal("class optional values not cleared")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
