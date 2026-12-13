package importer

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
)

func relatedFixture(t *testing.T, mutation string) (*snapshot.Database, map[string]string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "catalog.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../tests/fixtures/catalog-related-snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(string(fixture)); err != nil {
		t.Fatal(err)
	}
	if mutation != "" {
		if _, err = raw.Exec(mutation); err != nil {
			t.Fatal(err)
		}
	}
	if err = raw.Close(); err != nil {
		t.Fatal(err)
	}
	source, err := snapshot.OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { source.Close() })
	metadata, err := source.Metadata(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return source, metadata
}
func TestRelatedCatalogSnapshot(t *testing.T) {
	source, metadata := relatedFixture(t, "")
	catalog, err := loadRelatedCatalog(t.Context(), source, metadata, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(catalog.Rules) != 1 || catalog.Directory == nil || len(catalog.Directory.Records) != 1 || catalog.Directory.GroupPaths != 1 || catalog.Directory.GroupMembers != 3 || len(catalog.Programs) != 3 {
		t.Fatalf("catalog %+v", catalog)
	}
	for _, source := range []struct {
		name string
		rows []CatalogRecord
	}{{"substitution", catalog.Rules}, {"directory", catalog.Directory.Records}, {"program", catalog.Programs}} {
		_, digest, err := orderedCatalogRecords(source.rows)
		if err != nil {
			t.Fatal(err)
		}
		// Goldens were verified against the original Bun loader and writer.
		want := map[string]string{
			"substitution": "04464d6faac73c40cb40796308b5d3dc0c6225848b726c87a1932c18a969d64a",
			"directory":    "18a27c8a452ac899d938cf284f6cf702a087cd810f195c99bd3ad7c130b4c8ec",
			"program":      "fd5ed93a9282a156f061e66595e5e3bcef219b483709314f53ff7b113847befa",
		}
		if digest != want[source.name] {
			t.Fatalf("%s digest %s", source.name, digest)
		}
		for _, row := range source.rows {
			if !json.Valid(row.Payload) {
				t.Fatal("invalid retained JSON")
			}
		}
	}
	if string(catalog.Directory.Records[0].Payload) != `{"groups":[{"id":4,"name":"目录"}],"paths":[{"path":["root","leaf"],"position":2,"displayLabelCn":"路径"}],"routes":[{"key":"route/1","routePosition":2,"sourcePosition":1,"nameCn":"课程组","nameEn":"Course group"}]}` {
		t.Fatal("directory mapping differs")
	}
	if got := catalog.Rules[0].CourseCodes; len(got) != 3 || got[0] != "A" || got[1] != "B" || got[2] != "C" {
		t.Fatalf("codes %+v", got)
	}
}
func TestRelatedCatalogValidation(t *testing.T) {
	for _, tc := range []struct {
		name, mutation string
		valid          bool
		absent         string
	}{
		{"count mismatch", `UPDATE metadata SET value='9' WHERE key='catalog_teach_course_substitute_pool_list_count'`, false, ""},
		{"invalid rule", `UPDATE catalog_teach_course_substitute_pool_list SET payload_json='{"id":7,"originalCourses":[],"substituteCourses":[{"code":"A"}]}'`, false, ""},
		{"orphan directory", `UPDATE catalog_teach_course_group_members SET source_id=99`, false, ""},
		{"missing routes", `DELETE FROM catalog_teach_course_group_entries; UPDATE metadata SET value='0' WHERE key='catalog_teach_course_group_entries_count'`, false, ""},
		{"invalid module", `UPDATE catalog_teach_course_module_info SET payload_json='{"self":{"id":99}}'`, false, ""},
		{"invalid tree", `UPDATE catalog_teach_program_tree SET id=2`, false, ""},
		{"empty plans", `DELETE FROM catalog_teach_program_info; UPDATE metadata SET value='0' WHERE key='catalog_teach_program_info_count'`, false, ""},
		{"missing directory metadata", `DELETE FROM metadata WHERE key='catalog_teach_course_group_members_count'`, true, "directory"},
		{"missing program table", `DROP TABLE catalog_teach_course_module_info`, true, "program"},
		{"empty declared rules", `DELETE FROM catalog_teach_course_substitute_pool_list; UPDATE metadata SET value='0' WHERE key='catalog_teach_course_substitute_pool_list_count'`, true, "emptyRules"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source, metadata := relatedFixture(t, tc.mutation)
			catalog, err := loadRelatedCatalog(t.Context(), source, metadata, nil)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v err=%v", tc.valid, err)
			}
			if tc.absent == "directory" && catalog.Directory != nil {
				t.Fatal("incomplete directory was enabled")
			}
			if tc.absent == "program" && catalog.Programs != nil {
				t.Fatal("incomplete programs were enabled")
			}
			if tc.absent == "emptyRules" && (catalog.Rules == nil || len(catalog.Rules) != 0) {
				t.Fatal("empty source conflated with unavailable source")
			}
		})
	}
}
func TestProfileLiteralEscapes(t *testing.T) {
	// A literal backslash-u must remain text; only real separators become UTF-8.
	input := `{"text":"\\u2028","separator":"\u2028","both":"\\\u2029"}`
	value, err := parseProfileJSON(input)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := encodeProfileJSON(value)
	if err != nil || !json.Valid([]byte(encoded)) {
		t.Fatalf("encoded %q: %v", encoded, err)
	}
	var before, after map[string]string
	if err = json.Unmarshal([]byte(input), &before); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal([]byte(encoded), &after); err != nil {
		t.Fatal(err)
	}
	for key, want := range before {
		if after[key] != want {
			t.Fatalf("%s changed: %q -> %q", key, want, after[key])
		}
	}
}
