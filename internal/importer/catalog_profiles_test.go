package importer

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestCatalogProfileIdentityAndSupplement(t *testing.T) {
	path := filepath.Join(t.TempDir(), "profiles.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	for _, table := range []string{"catalog_teach_course_infos", "jw_catalog_course_infos", "catalog_teach_lesson_infos", "jw_catalog_lesson_infos"} {
		if _, err = raw.Exec(`CREATE TABLE ` + table + ` (id, code, payload_json, courseId, semester_id)`); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(table string, id any, code, document string, course, semester any) {
		t.Helper()
		if _, err := raw.Exec(`INSERT INTO `+table+` VALUES (?,?,?,?,?)`, id, code, document, course, semester); err != nil {
			t.Fatal(err)
		}
	}
	const primary = "catalog_teach_course_infos"
	const fallback = "jw_catalog_course_infos"
	insert(primary, 1, "C1", `{"id":1,"code":"C1","name":{"cn":"主","en":""},"extra":{"b":2},"list":[]}`, nil, nil)
	insert(fallback, 1, "C1", `{"id":1,"code":"C1","name":{"en":"English","cn":"fallback"},"extra":{"a":1,"b":3},"list":[9],"last":true}`, nil, nil)
	for range 2 {
		insert(primary, 2, "C2", `{"id":2,"code":"C2"}`, nil, nil)
	}
	insert(primary, 3, "C3", `{`, nil, nil)
	insert(primary, 4, "DUP", `{"id":4,"code":"DUP"}`, nil, nil)
	insert(primary, 5, "DUP", `{"id":5,"code":"DUP"}`, nil, nil)
	insert(primary, "9", "C9", `{"id":9,"code":"C9"}`, nil, nil)
	insert(primary, 7, "C7", `{"id":7,"code":"C7","courseId":11}`, nil, nil)
	insert(fallback, 2, "C2", `{"id":2,"code":"C2"}`, nil, nil)
	insert(fallback, 3, "C3", `{"id":3,"code":"C3"}`, nil, nil)
	insert(primary, 10, "C10", `{"id":10,"code":"C10"}`, nil, nil)
	insert(fallback, 6, "C10", `{"id":6,"code":"C10"}`, nil, nil)
	insert(fallback, 7, "C7", `{"id":7,"code":"C7","courseId":12}`, nil, nil)
	large := ` { "id":8,"code":"C8","description":"` + strings.Repeat("资料🧪", 2000) + `" } `
	insert(fallback, 8, "C8", large, nil, nil)
	insert("catalog_teach_lesson_infos", 101, "S1", `{"id":101,"code":"S1","courseId":1}`, 1, "401")
	insert("catalog_teach_lesson_infos", 102, "S2", `{"id":102,"code":"S2","courseId":2}`, 1, "401")
	insert("jw_catalog_lesson_infos", 102, "S2", `{"id":102,"code":"S2","courseId":1}`, 1, "401")
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	profiles, err := LoadCatalogProfiles(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if len(profiles.Courses) != 4 || profiles.CourseIdentityConflicts != 9 || len(profiles.Sections) != 1 || profiles.SectionIdentityConflicts != 2 {
		t.Fatalf("profiles %+v", profiles)
	}
	merged := profiles.Courses[0]
	document, err := merged.PayloadJSON()
	const want = `{"id":1,"code":"C1","name":{"en":"English","cn":"主"},"extra":{"a":1,"b":2},"list":[],"last":true}`
	if err != nil || document != want || merged.NameCN != "主" || merged.NameEN == nil || *merged.NameEN != "English" {
		t.Fatalf("merged %s: %v", document, err)
	}
	retained := profiles.Courses[3]
	document, err = retained.PayloadJSON()
	if err != nil || document != large || retained.document != "" || len(retained.compressed) == 0 {
		t.Fatal("compressed document did not retain exact text")
	}
	builds := OfficialCourseBuilds([]CourseBuild{{JwID: 1, Code: "other"}, {JwID: 99, Code: "C7"}, {JwID: 10, Code: "C10"}}, profiles)
	if len(builds) != 1 || builds[0].JwID != 8 {
		t.Fatalf("official-only builds %+v", builds)
	}
	// Optional profile tables can be absent in older snapshots.
	if _, err = raw.Exec(`DROP TABLE jw_catalog_course_infos; DROP TABLE jw_catalog_lesson_infos`); err != nil {
		t.Fatal(err)
	}
	if _, err = LoadCatalogProfiles(t.Context(), source); err != nil {
		t.Fatal(err)
	}
}

func TestProfileObjectWireOrder(t *testing.T) {
	missing, _ := parseProfileJSON(`{}`)
	explicitNull, _ := parseProfileJSON(`{"courseId":null}`)
	if sameProfileCourse(missing, explicitNull) {
		t.Fatal("missing and null course identities conflated")
	}

	object, err := parseProfileJSON(`{"z":-0,"10":10,"2":2,"01":1,"z":4,"nested":{"x":"<🧪>\u2028"}}`)
	if err != nil {
		t.Fatal(err)
	}
	value, err := encodeProfileJSON(object)
	if err != nil || value != "{\"2\":2,\"10\":10,\"z\":4,\"01\":1,\"nested\":{\"x\":\"<🧪>\u2028\"}}" {
		t.Fatalf("wire %s: %v", value, err)
	}
	for _, invalid := range []string{`[]`, `{} {}`, `{`, `{"x":NaN}`} {
		if _, err := parseProfileJSON(invalid); err == nil {
			t.Fatalf("invalid accepted: %s", invalid)
		}
	}
}
