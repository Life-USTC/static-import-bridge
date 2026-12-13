package importer

import (
	"os"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresCatalogIdentity(t *testing.T) {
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
	id := int64(77)
	english := "Original english"
	college := true
	official := Department{JwID: &id, Code: "CS", NameCN: "计算机", NameEN: &english, IsCollege: &college}
	placeholder := DepartmentPlaceholder{Code: "CS", NameCN: "代码占位"}
	var officialID, placeholderID int64
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		ids, err := UpsertDepartments(tx, []Department{official}, nil)
		if err != nil {
			return err
		}
		officialID = ids["CS"]
		ids, err = UpsertDepartments(tx, []Department{{JwID: &id, Code: "CS", NameCN: "计算机学院"}}, []DepartmentPlaceholder{placeholder})
		if err != nil {
			return err
		}
		placeholderID = ids["CS"]
		if placeholderID == officialID || officialID == 0 || placeholderID == 0 {
			t.Fatal("placeholder replaced official identity")
		}
		ids, err = UpsertDepartments(tx, nil, []DepartmentPlaceholder{{Code: "CS", NameCN: "do not overwrite"}})
		if err != nil {
			return err
		}
		if ids["CS"] != placeholderID {
			t.Fatal("placeholder not reused")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var row Department
	if err = db.First(&row, "id = ?", officialID).Error; err != nil {
		t.Fatal(err)
	}
	if row.NameCN != "计算机学院" || row.NameEN == nil || *row.NameEN != english || row.IsCollege == nil || !*row.IsCollege {
		t.Fatalf("omitted values overwritten %+v", row)
	}
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		ids, err := UpsertLookups(tx, CourseCategory, []Lookup{{NameCN: "known", NameEN: &english}}, nil)
		if err != nil {
			return err
		}
		knownID := ids["known"]
		ids, err = UpsertLookups(tx, CourseCategory, nil, []string{"known", "new", "new"})
		if err != nil {
			return err
		}
		if ids["known"] != knownID || ids["new"] == 0 || len(ids) != 2 {
			t.Fatal("lookup fallback identities")
		}
		var known Lookup
		if err = tx.Table(string(CourseCategory)).First(&known, "id = ?", knownID).Error; err != nil {
			return err
		}
		if known.NameEN == nil || *known.NameEN != english {
			t.Fatal("fallback erased english")
		}
		if _, err = UpsertLookups(tx, CourseCategory, []Lookup{{NameCN: "known"}}, nil); err != nil {
			return err
		}
		known = Lookup{}
		if err = tx.Table(string(CourseCategory)).First(&known, "id = ?", knownID).Error; err != nil {
			return err
		}
		if known.NameEN != nil {
			t.Fatal("explicit catalog refresh did not clear absent english")
		}
		_, err = UpsertLookups(tx, LookupKind("unsafe table"), nil, nil)
		if err == nil {
			t.Fatal("unknown table accepted")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
