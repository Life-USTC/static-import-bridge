package importer

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"testing"

	"gorm.io/gorm"
)

func TestPostgresRelatedCatalog(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("disposable PostgreSQL not configured")
	}
	source, metadata := relatedFixture(t, "")
	catalog, err := LoadRelatedCatalog(t.Context(), source, metadata)
	if err != nil {
		t.Fatal(err)
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		stale, err := catalogRecord("substitution", "stale", profileObject{{"old", true}}, []string{"OLD"})
		if err != nil {
			return err
		}
		outside, err := catalogRecord("other", "retained", profileObject{}, []string{`with,comma`, `with"quote`, `with\slash`, "NULL", "{}"})
		if err != nil {
			return err
		}
		if err = tx.Create(&[]CatalogRecord{stale, outside}).Error; err != nil {
			return err
		}
		stats, err := ReplaceRelatedCatalog(tx, catalog)
		if err != nil {
			return err
		}
		if stats.Substitutions == nil || *stats.Substitutions != 1 || stats.GroupSources == nil || *stats.GroupSources != 1 || stats.StudyPlans == nil || *stats.StudyPlans != 1 || stats.PublicModules == nil || *stats.PublicModules != 1 {
			t.Fatalf("stats %+v", stats)
		}
		var matching int64
		if err = tx.Model(&CatalogRecord{}).Where(`source = 'substitution' AND key = '7' AND "courseCodes" = ARRAY['A','B','C'] AND payload->>'id' = '7'`).Count(&matching).Error; err != nil {
			return err
		}
		if matching != 1 {
			t.Fatal("SQLite document/codes did not roundtrip through ORM")
		}
		if err = tx.Model(&CatalogRecord{}).Where("source = ? AND key = ?", "substitution", "stale").Count(&matching).Error; err != nil {
			return err
		}
		if matching != 0 {
			t.Fatal("stale catalog row retained")
		}
		var before, after string
		if err = tx.Model(&CatalogRecord{}).Select("ctid::text").Where("source = ?", "substitution").Scan(&before).Error; err != nil {
			return err
		}
		if _, err = ReplaceRelatedCatalog(tx, catalog); err != nil {
			return err
		}
		if _, err = ReplaceRelatedCatalog(tx, RelatedCatalog{}); err != nil {
			return err
		}
		if err = tx.Model(&CatalogRecord{}).Select("ctid::text").Where("source = ?", "substitution").Scan(&after).Error; err != nil {
			return err
		}
		if before != after {
			t.Fatal("replay or unavailable source rewrote records")
		}
		if _, err = ReplaceRelatedCatalog(tx, RelatedCatalog{Rules: []CatalogRecord{}}); err == nil {
			t.Fatal("empty declared source accepted")
		}
		var previous CatalogState
		if err = tx.Where("source = ?", "substitution").Take(&previous).Error; err != nil {
			return err
		}
		if previous.Digest != "04464d6faac73c40cb40796308b5d3dc0c6225848b726c87a1932c18a969d64a" {
			t.Fatal("legacy source digest not retained")
		}
		changed := RelatedCatalog{Rules: append([]CatalogRecord{}, catalog.Rules...)}
		for i := range 30 {
			row, err := catalogRecord("substitution", fmt.Sprintf("extra/%02d", i), profileObject{{"id", 100 + i}}, nil)
			if err != nil {
				return err
			}
			changed.Rules = append(changed.Rules, row)
		}
		abort := errors.New("rollback related catalog")
		if err = tx.Transaction(func(inner *gorm.DB) error {
			if _, err := ReplaceRelatedCatalog(inner, changed); err != nil {
				return err
			}
			var count int64
			if err := inner.Model(&CatalogRecord{}).Where("source = ?", "substitution").Count(&count).Error; err != nil {
				return err
			}
			if count != 31 {
				t.Fatalf("batched replacement count %d", count)
			}
			return abort
		}); !errors.Is(err, abort) {
			return err
		}
		var restored CatalogState
		if err = tx.Where("source = ?", "substitution").Take(&restored).Error; err != nil {
			return err
		}
		if restored.Digest != previous.Digest {
			t.Fatal("rollback advanced catalog digest")
		}
		if err = tx.Model(&CatalogRecord{}).Where("source = ?", "substitution").Count(&matching).Error; err != nil {
			return err
		}
		if matching != 1 {
			t.Fatal("rollback failed to restore rows")
		}
		if _, err = ReplaceRelatedCatalog(tx, changed); err != nil {
			return err
		}
		if err = tx.Model(&CatalogRecord{}).Where("source = ?", "other").Count(&matching).Error; err != nil {
			return err
		}
		if matching != 1 {
			t.Fatal("replacement touched other source")
		}

		var retained CatalogRecord
		if err = tx.Where("source = ? AND key = ?", "other", "retained").Take(&retained).Error; err != nil {
			return err
		}
		if !slices.Equal(retained.CourseCodes, outside.CourseCodes) {
			t.Fatalf("array roundtrip %+v", retained.CourseCodes)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var count int64
	if err = db.Model(&CatalogRecord{}).Where("source = ?", "substitution").Count(&count).Error; err != nil || count != 31 {
		t.Fatalf("committed catalog count %d: %v", count, err)
	}
}
