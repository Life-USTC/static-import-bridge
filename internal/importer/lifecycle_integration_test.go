package importer

import (
	"errors"
	"maps"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

func TestPostgresSectionLifecycle(t *testing.T) {
	dsn := os.Getenv("BRIDGE_TEST_DATABASE_URL")
	ownerDSN := os.Getenv("BRIDGE_TEST_OWNER_DATABASE_URL")
	if dsn == "" || ownerDSN == "" {
		t.Skip("disposable PostgreSQL owner/importer not configured")
	}
	db, err := Open(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	pool, _ := db.DB()
	defer pool.Close()
	owner, err := Open(t.Context(), ownerDSN)
	if err != nil {
		t.Fatal(err)
	}
	ownerPool, _ := owner.DB()
	defer ownerPool.Close()
	observed := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	var rows []Section
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		courses, err := UpsertCourses(tx, []CourseBuild{{JwID: 1901, Code: "LIFECYCLE", NameCN: "lifecycle"}}, nil, false)
		if err != nil {
			return err
		}
		semesters, err := UpsertSemesters(tx, []Semester{{JwID: 1902, Code: "S1", NameCN: "scope"}, {JwID: 1903, Code: "S2", NameCN: "outside"}})
		if err != nil {
			return err
		}
		scoped, outside := semesters[1902], semesters[1903]
		rows = []Section{{JwID: 1904, Code: "seen", CourseID: courses[1901], SemesterID: &scoped}, {JwID: 1905, Code: "missing", CourseID: courses[1901], SemesterID: &scoped}, {JwID: 1906, Code: "returning", CourseID: courses[1901], SemesterID: &scoped}, {JwID: 1907, Code: "outside", CourseID: courses[1901], SemesterID: &outside}}
		if err = tx.Create(&rows).Error; err != nil {
			return err
		}
		if err = tx.Table("Section").Where("id = ?", rows[2].ID).Update("retiredAt", observed.Add(-time.Hour)).Error; err != nil {
			return err
		}
		input := PresenceInput{ObservedAt: observed, SemesterIDs: []int64{scoped}, SeenSectionJwIDs: []int64{1904, 1906}, SnapshotSHA256: strings.Repeat("a", 64)}
		// A full semester can exceed the PostgreSQL bind parameter limit.
		for i := range int64(70_000) {
			input.SeenSectionJwIDs = append(input.SeenSectionJwIDs, i+10_000)
		}
		// JSONB rejects a NUL in the audit metadata after the lifecycle
		// updates. Both updates must roll back with the failed audit.
		err = tx.Transaction(func(inner *gorm.DB) error {
			bad := input
			bad.SnapshotSHA256 = "invalid\x00snapshot"
			_, err := ReconcileSectionPresence(inner, bad)
			return err
		})
		if err == nil {
			t.Fatal("invalid audit metadata committed")
		}
		stats, err := ReconcileSectionPresence(tx, input)
		if err != nil {
			return err
		}

		var acquired bool
		if err = owner.Raw("SELECT pg_try_advisory_xact_lock(hashtext(?), ?::integer)", "life-ustc-section-lifecycle", rows[1].ID).Scan(&acquired).Error; err != nil {
			return err
		}
		if acquired {
			t.Fatal("lifecycle lock does not match Server namespace")
		}
		if stats.SeenSectionCount != 70_002 || stats.DeactivatedCount != 1 || stats.ReactivatedCount != 1 || stats.Before.Active != 2 || stats.Before.Retired != 1 || stats.After.Active != 2 {
			t.Fatalf("stats %+v", stats)
		}
		replay, err := ReconcileSectionPresence(tx, input)
		if err != nil {
			return err
		}
		if replay.DeactivatedCount != 0 || replay.ReactivatedCount != 0 {
			t.Fatal("replay changed lifecycle")
		}
		empty := input
		empty.SeenSectionJwIDs = nil
		if _, err = ReconcileSectionPresence(tx, empty); err == nil {
			t.Fatal("empty source deactivation accepted")
		}
		rollback := errors.New("rollback lifecycle")
		err = tx.Transaction(func(inner *gorm.DB) error {
			changed := input
			changed.SeenSectionJwIDs = []int64{1904}
			if _, err := ReconcileSectionPresence(inner, changed); err != nil {
				return err
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatalf("rollback %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var persisted []sectionPresence
	if err = owner.Table("Section").Where("id IN ?", []int64{rows[1].ID, rows[2].ID, rows[3].ID}).Find(&persisted).Error; err != nil {
		t.Fatal(err)
	}
	for _, row := range persisted {
		if (row.JwID == 1905) != (row.RetiredAt != nil) || row.RetiredAt != nil && !row.RetiredAt.Equal(observed) {
			t.Fatalf("lifecycle state %+v", row)
		}
	}
	var audits []lifecycleAudit
	if err = owner.Where(`"targetId" IN ?`, []string{strconv.FormatInt(rows[1].ID, 10), strconv.FormatInt(rows[2].ID, 10)}).Find(&audits).Error; err != nil {
		t.Fatal(err)
	}
	if len(audits) != 2 {
		t.Fatalf("audit rows %d", len(audits))
	}
	for _, audit := range audits {
		const format = "2006-01-02T15:04:05.000Z"
		metadata := map[string]any{
			"source":         "static-loader",
			"observedAt":     observed.Format(format),
			"snapshotSha256": strings.Repeat("a", 64),
			"jwId":           float64(1905),
		}
		action := "section_retire"
		if audit.TargetID == strconv.FormatInt(rows[2].ID, 10) {
			action = "section_reactivate"
			metadata["jwId"] = float64(1906)
			metadata["previousRetiredAt"] = observed.Add(-time.Hour).Format(format)
		}
		if audit.TargetType != "section" || audit.Action != action || audit.Channel != "web" ||
			audit.Outcome != "success" || !maps.Equal(audit.Metadata, metadata) {
			t.Fatalf("unexpected lifecycle audit %+v", audit)
		}
	}
}
