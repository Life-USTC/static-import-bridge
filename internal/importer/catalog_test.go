package importer

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestCatalogSnapshotMapping(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`
 CREATE TABLE catalog_teach_department_college_tree(id,store_id,code,nameZh);
 INSERT INTO catalog_teach_department_college_tree VALUES(1,10,'C1','College');
 CREATE TABLE catalog_teach_department_college_tree_children(id,parent_store_id,code,name);
 INSERT INTO catalog_teach_department_college_tree_children VALUES(2,10,'D1','Department');
 CREATE TABLE catalog_teach_lesson_list_for_teach_courseCategory(cn,en);
 INSERT INTO catalog_teach_lesson_list_for_teach_courseCategory VALUES(' 重复 ',NULL),('重复',' English '),('重复','Ignored later'),('', 'invalid');
 `)
	if err != nil {
		t.Fatal(err)
	}
	raw.Close()
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	departments, err := LoadDepartments(t.Context(), source)
	if err != nil || len(departments) != 2 || departments[1].Code != "D1" {
		t.Fatalf("departments: %+v %v", departments, err)
	}
	lookups, err := LoadLookups(t.Context(), source, CourseCategory)
	if err != nil || len(lookups) != 1 || lookups[0].NameCN != "重复" || lookups[0].NameEN == nil || *lookups[0].NameEN != "English" {
		t.Fatalf("lookups %+v %v", lookups, err)
	}
}
