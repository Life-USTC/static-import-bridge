package importer

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func TestPairedSectionProfiles(t *testing.T) {
	const seed = `
CREATE TABLE catalog_teach_lesson_infos(store_id INTEGER PRIMARY KEY, id, code, courseId, semester_id, payload_json);
CREATE TABLE jw_catalog_lesson_infos(id INTEGER PRIMARY KEY, code, courseId, semester_id, payload_json);
INSERT INTO catalog_teach_lesson_infos VALUES
 (1,8,'B',4,'7','{"id":8,"code":"B","courseId":4,"name":{"cn":"主","en":""}}'),
 (2,2,'A',3,'8','{"id":2,"code":"A","courseId":3}');
INSERT INTO jw_catalog_lesson_infos VALUES
 (2,'A',3,8,'{"id":2,"code":"A","courseId":3,"list":[2]}'),
 (8,'B',4,7,'{"id":8,"code":"B","courseId":4,"name":{"en":"extra"},"list":[8]}');
CREATE INDEX reverse_order ON catalog_teach_lesson_infos(id,code,courseId,semester_id,payload_json);`
	for name, change := range map[string]string{
		"complete":        "",
		"missing partner": `UPDATE jw_catalog_lesson_infos SET id=4 WHERE id=2`,
		"extra fallback":  `INSERT INTO jw_catalog_lesson_infos VALUES(9,'Z',6,9,'{"id":9,"code":"Z","courseId":6}')`,
		"duplicate primary": `UPDATE catalog_teach_lesson_infos SET id=8, code='B', courseId=4, semester_id=7,
			payload_json='{"id":8,"code":"B","courseId":4}' WHERE id=2`,
		"malformed payload": `UPDATE jw_catalog_lesson_infos SET payload_json='{' WHERE id=2`,
		"course conflict":   `UPDATE jw_catalog_lesson_infos SET courseId=6, payload_json='{"id":2,"code":"A","courseId":6}' WHERE id=2`,
		"semester conflict": `UPDATE jw_catalog_lesson_infos SET semester_id=5 WHERE id=2`,
		"legacy key": `ALTER TABLE jw_catalog_lesson_infos RENAME TO old;
			CREATE TABLE jw_catalog_lesson_infos AS SELECT * FROM old;`,
		"descending key": `ALTER TABLE catalog_teach_lesson_infos RENAME TO old;
			CREATE TABLE catalog_teach_lesson_infos(store_id INTEGER PRIMARY KEY DESC, id, code, courseId, semester_id, payload_json);
			INSERT INTO catalog_teach_lesson_infos SELECT 10-store_id, id, code, courseId, semester_id, payload_json FROM old ORDER BY store_id;`,
		"missing field": `ALTER TABLE jw_catalog_lesson_infos RENAME COLUMN courseId TO unused`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "paired.sqlite")
			db, err := sql.Open("sqlite3", path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.Exec(seed + change); err != nil {
				t.Fatal(err)
			}
			source, err := snapshot.OpenDatabase(path)
			if err != nil {
				t.Fatal(err)
			}
			defer source.Close()
			pairs, ok, err := pairedSectionProfiles(t.Context(), source)
			if err != nil || ok != (change == "") {
				t.Fatalf("unexpected paired result (%d profiles, %v): %v", len(pairs), ok, err)
			}
			if name == "duplicate primary" && (len(pairs) != 1 || pairs[0].JwID != 8) {
				t.Fatal("fixture did not verify the first occurrence before encountering the duplicate")
			}
			want, conflicts, err := readOfficialProfiles(t.Context(), source, sectionProfileTables, true, nil)
			if err != nil {
				t.Fatal(err)
			}
			got, err := LoadCatalogProfiles(t.Context(), source)
			if err != nil || !reflect.DeepEqual(got.Sections, want) || got.SectionIdentityConflicts != conflicts {
				t.Fatalf("streamed result changed the two-pass profiles or conflict count: %v", err)
			}
			if ok {
				if len(pairs) != 2 || pairs[0].JwID != 8 || pairs[1].JwID != 2 ||
					!strings.Contains(pairs[0].document, `"name":{"en":"extra","cn":"主"}`) {
					t.Fatal("changed primary order or lost a nested supplement")
				}
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				visits := 0
				_, err := source.EachSectionProfilePair(ctx, sectionProfileTables, func(_, _ snapshot.Row) error {
					visits++
					cancel()
					return nil
				})
				if !errors.Is(err, context.Canceled) || visits != 1 {
					t.Fatalf("canceled pair scan visited %d rows: %v", visits, err)
				}
			}
		})
	}
}

func TestSupplementedSectionsOwnTheirDocuments(t *testing.T) {
	var compressor profileCompressor
	var profiles []OfficialProfile
	var expected []string
	for i, sample := range []struct {
		value      string
		compressed bool
	}{
		{strings.Repeat("a", 256), false}, // Still seeding the dictionary.
		{strings.Repeat("b", 17<<10), true},
		{strings.Repeat("c", 8<<10), true},
		{"short", false},
	} {
		next := OfficialProfile{document: "unmerged"}
		ok, err := compressor.supplement(&next, true, profileObject{{"title", sample.value}}, profileObject{{"extra", true}})
		if err != nil || !ok || (next.compressed != nil) != sample.compressed {
			t.Fatalf("unexpected merged section %d: %v", i, err)
		}
		profiles = append(profiles, next)
		expected = append(expected, `{"extra":true,"title":"`+sample.value+`"}`)
	}
	for i, p := range profiles {
		if got, err := p.PayloadJSON(); err != nil || got != expected[i] {
			t.Fatalf("encoder or dictionary reuse changed section %d: %v", i, err)
		}
	}
}

func TestProfileBlocksRetainIndependentDocuments(t *testing.T) {
	original := strings.Repeat("课程介绍", 4096)
	first := OfficialProfile{document: original}
	var compressor profileCompressor
	compressor.compact(&first)
	second := OfficialProfile{document: strings.Repeat("另一门课程", 2048)}
	compressor.compact(&second)
	if first.document != "" || second.document != "" || first.dictionary != second.dictionary {
		t.Fatal("expected both large documents to be compressed")
	}
	if got, err := first.PayloadJSON(); err != nil || got != original {
		t.Fatalf("scratch buffer reuse changed an earlier profile: %v", err)
	}
	buffer := make([]byte, len(original))
	firstBody, err := first.payloadBytes(buffer)
	if err != nil || string(firstBody) != original || &firstBody[0] != &buffer[0] {
		t.Fatalf("could not reuse decode buffer for the first profile: %v", err)
	}
	secondBody, err := second.payloadBytes(firstBody)
	if err != nil || string(secondBody) != strings.Repeat("另一门课程", 2048) || &secondBody[0] != &buffer[0] {
		t.Fatalf("could not reuse decode buffer for the shorter profile: %v", err)
	}
	missing := first
	missing.dictionary = nil
	if _, err := missing.PayloadJSON(); err == nil {
		t.Fatal("accepted a compressed profile without its dictionary")
	}
	first.checksum ^= 1
	if _, err := first.PayloadJSON(); err == nil {
		t.Fatal("accepted well-formed data with the wrong checksum")
	}
	if _, err := first.payloadBytes(secondBody); err == nil {
		t.Fatal("reused decode buffer bypassed the checksum")
	}
}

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
	damaged := retained
	damaged.compressed = append([]byte{}, retained.compressed...)
	damaged.compressed[len(damaged.compressed)-1] ^= 1
	if _, err = damaged.PayloadJSON(); err == nil {
		t.Fatal("damaged profile checksum was ignored")
	}
	damaged = retained
	damaged.documentSize++
	if _, err = damaged.PayloadJSON(); err == nil {
		t.Fatal("incorrect profile length was ignored")
	}
	if doc, err := retained.PayloadJSON(); err != nil || doc != large {
		t.Fatal("subsequent profile did not recover")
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

func TestProfileFallbackConflictLeavesPrimaryUnchanged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "catalog.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const seed = `
 CREATE TABLE catalog_teach_course_infos(id,code,payload_json);
 CREATE TABLE jw_catalog_course_infos(id,code,payload_json);
 INSERT INTO catalog_teach_course_infos VALUES(1,'A','{"id":1,"code":"A","name":{"cn":"原名"}}');
 INSERT INTO jw_catalog_course_infos VALUES
 (1,'A','{"id":1,"code":"A","name":{"en":"ignored"}}'),
 (2,'A','{"id":2,"code":"A"}'),
 (3,'C','{"id":3,"code":"C","name":{"en":"kept"}}');
 `
	if _, err = db.Exec(seed); err != nil {
		t.Fatal(err)
	}
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	items, err := LoadCatalogProfiles(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if items.CourseIdentityConflicts != 2 || len(items.Courses) != 2 || items.Courses[0].NameEN != nil || items.Courses[1].NameCN != "kept" {
		t.Fatalf("late conflict changed the primary or skipped an independent course: %+v", items)
	}
}

func TestSectionSupplementKeepsIdentityAndDocumentOrder(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sections.sqlite")
	db, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const seed = `
 CREATE TABLE catalog_teach_lesson_infos(id,code,payload_json,courseId,semester_id);
 CREATE TABLE jw_catalog_lesson_infos(id,code,payload_json,courseId,semester_id);
 INSERT INTO catalog_teach_lesson_infos VALUES
 (NULL,'X','{',9,401),
 (0,'Y','{',9,401),
 (4,'D','{"id":4,"code":"D","courseId":9,"invalid":1e9999}',9,401),
 (1,'A','{"id":1,"code":"A","courseId":9,"name":{"cn":"课程"}}',9,401),
 (2,'B','{"id":2,"code":"B","courseId":9}',9,401),
 (3,'C','{"id":3,"code":"C","courseId":9}',9,401);
 INSERT INTO jw_catalog_lesson_infos VALUES
 (1,'A','{"z":1,"id":1,"name":{"en":"Title","cn":"ignored"},"courseId":9,"code":"A","a":2}',9,'401'),
 (2,'B','{"id":2,"code":"B","courseId":8,"extra":"no"}',9,401),
 (3,'C','{"id":3,"code":"C","courseId":9} {}',9,401);`
	if _, err := db.Exec(seed); err != nil {
		t.Fatal(err)
	}
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	profiles, err := LoadCatalogProfiles(t.Context(), source)
	if err != nil {
		t.Fatal(err)
	}
	if profiles.SectionIdentityConflicts != 5 || len(profiles.Sections) != 3 {
		t.Fatalf("unexpected supplement conflicts: %+v", profiles)
	}
	for i, want := range []string{
		`{"z":1,"id":1,"name":{"en":"Title","cn":"课程"},"courseId":9,"code":"A","a":2}`,
		`{"id":2,"code":"B","courseId":9}`,
		`{"id":3,"code":"C","courseId":9}`,
	} {
		section := profiles.Sections[i]
		body, err := section.PayloadJSON()
		if err != nil || section.CourseJwID != 9 || section.SemesterJwID != 401 || body != want {
			t.Fatalf("section %d: got %q, want %q (%v)", i, body, want, err)
		}
	}
}

func TestProfileDocumentRoundTrip(t *testing.T) {
	for _, s := range []string{
		`{"a":[{},[],null,true,false,"<&>",["🧪"]],"value":0}`,
		`{"integer":9007199254740991,"a":"\\u2028","array":[{"x":12.34}]}`,
	} {
		object, err := parseProfileJSON(s)
		if err != nil {
			t.Fatal(err)
		}
		got, err := encodeProfileJSON(object)
		if err != nil || got != s {
			t.Fatalf("document changed: %s, err %v", got, err)
		}
	}
}
