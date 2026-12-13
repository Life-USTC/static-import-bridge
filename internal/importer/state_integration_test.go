package importer

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"
)

// The caller provisions a disposable database from Server migrations and grants.
// Never initialize or migrate a Server database from the importer.
func TestPostgresStateTransactions(t *testing.T) {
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
	// Probe the deployed advisory key independently in both directions.
	const legacy = "SELECT pg_try_advisory_xact_lock(hashtext('life-ustc'), hashtext('static-loader'))"
	if err := db.Transaction(func(tx *gorm.DB) error {
		var acquired bool
		if err := tx.Raw(legacy).Scan(&acquired).Error; err != nil || !acquired {
			t.Fatalf("legacy lock: %v, %v", acquired, err)
		}
		err := Transaction(t.Context(), db, func(*gorm.DB) error { return nil })
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("legacy import did not exclude this worker: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	generation := Generation{time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC), strings.Repeat("a", 64), TransformRevision}
	young := generation.GeneratedAt.Add(-time.Hour)
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		unchanged, err := Check(tx, generation)
		if err != nil {
			return err
		}
		if unchanged {
			t.Fatal("test requires an empty disposable state table")
		}
		return Record(tx, "", generation, &young)
	})
	if err != nil {
		t.Fatal(err)
	}
	var first State
	if err = db.First(&first, "id = ?", "global").Error; err != nil {
		t.Fatal(err)
	}
	if first.YoungSyncedAt == nil || !first.YoungSyncedAt.Equal(young) {
		t.Fatalf("young timestamp: %v", first.YoungSyncedAt)
	}
	next := generation
	next.GeneratedAt = next.GeneratedAt.Add(time.Hour + 123456789*time.Nanosecond).In(time.FixedZone("CST", 8*3600))
	next.SHA256 = strings.Repeat("b", 64)
	rollback := errors.New("force rollback")
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		if err := Record(tx, "", next, nil); err != nil {
			return err
		}
		relabelled := next
		relabelled.GeneratedAt = next.GeneratedAt.Add(time.Millisecond)
		if unchanged, err := Check(tx, relabelled); unchanged || !errors.Is(err, ErrIdentity) {
			t.Fatalf("accepted relabelled snapshot: %v, %v", unchanged, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		unchanged, err := Check(tx, generation)
		if err != nil {
			return err
		}
		if !unchanged {
			t.Fatal("rollback advanced generation")
		}
		older, conflict, replay := generation, generation, generation
		older.GeneratedAt = older.GeneratedAt.Add(-time.Millisecond)
		conflict.SHA256 = strings.Repeat("c", 64)
		replay.Revision++
		for _, check := range []struct {
			incoming Generation
			want     error
		}{{older, ErrStale}, {conflict, ErrConflict}, {replay, nil}} {
			if unchanged, err := Check(tx, check.incoming); unchanged || !errors.Is(err, check.want) {
				t.Fatalf("generation decision: %v, %v; expected false, %v", unchanged, err, check.want)
			}
		}
		var acquired bool
		if err = db.Raw(legacy).Scan(&acquired).Error; err != nil || acquired {
			t.Fatalf("current worker did not exclude legacy import: %v, %v", acquired, err)
		}
		err = Transaction(t.Context(), db, func(*gorm.DB) error { return errors.New("lock unexpectedly acquired") })
		if !errors.Is(err, ErrBusy) {
			t.Fatalf("competing transaction: %v", err)
		}
		return Record(tx, "", next, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	var after State
	if err = db.First(&after, "id = ?", "global").Error; err != nil {
		t.Fatal(err)
	}
	if !after.GeneratedAt.Equal(next.GeneratedAt.Truncate(time.Millisecond)) || after.SHA256 != next.SHA256 || !after.CreatedAt.Equal(first.CreatedAt) || after.YoungSyncedAt == nil || !after.YoungSyncedAt.Equal(young) {
		t.Fatalf("upsert lost state: %+v", after)
	}
	ctx, cancel := context.WithCancel(t.Context())
	err = Transaction(ctx, db, func(tx *gorm.DB) error {
		if err := Record(tx, "", generation, nil); err != nil {
			return err
		}
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if err = Transaction(t.Context(), db, func(tx *gorm.DB) error {
		unchanged, err := Check(tx, next)
		if !unchanged {
			t.Error("cancel advanced generation")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The role deliberately has no DDL privilege; the ORM must not require it.
	if err = db.Exec(`CREATE TABLE forbidden_importer_ddl(id integer)`).Error; err == nil {
		t.Fatal("test role can perform DDL")
	}
}
