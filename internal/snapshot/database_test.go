package snapshot

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBorrowedRowAndChildScans(t *testing.T) {
	path := filepath.Join(t.TempDir(), "children.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(`
CREATE TABLE "group"(parent_store_id INTEGER, "select" TEXT);
INSERT INTO "group" VALUES(1,'first'),(1,NULL),(1,'last');
CREATE INDEX by_child ON "group"(parent_store_id, "select" DESC);
`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	scans := map[string]func(context.Context, func(any)) error{
		"borrowed": func(ctx context.Context, visit func(any)) error {
			return db.EachBorrowed(ctx, "group", func(r Row) error {
				visit(r["select"])
				return nil
			})
		},
		"projected": func(ctx context.Context, visit func(any)) error {
			return db.EachColumns(ctx, "group", []string{"optional", "select"}, func(r Row) error {
				if len(r) != 2 || r["optional"] != nil {
					return fmt.Errorf("unexpected projection: %v", r)
				}
				visit(r["select"])
				return nil
			})
		},
		"child": func(ctx context.Context, visit func(any)) error {
			return db.EachChildValue(ctx, "group", "select", func(_, v any) { visit(v) })
		},
	}
	for name, scan := range scans {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			visited := 0
			err := scan(ctx, func(any) {
				visited++
				cancel()
			})
			if !errors.Is(err, context.Canceled) || visited != 1 {
				t.Fatalf("canceled after %d rows: %v", visited, err)
			}
			var values []any
			err = scan(t.Context(), func(value any) { values = append(values, value) })
			if err != nil || !slices.Equal(values, []any{"first", nil, "last"}) {
				t.Fatalf("scan after cancellation: %v, %v", values, err)
			}
		})
	}
}

func TestReadOnlyStreamingFixture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "snapshot with space.sqlite")
	raw, err := sql.Open("sqlite3", path)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := os.ReadFile("../../tests/fixtures/static-loader-snapshot.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = raw.Exec(string(fixture) + `CREATE TABLE sample(z TEXT, a INTEGER, derived INTEGER GENERATED ALWAYS AS (a + 1));`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	db, err := OpenDatabase(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fields, err := db.Fields(t.Context(), "sample")
	if err != nil || !slices.Equal(fields, []string{"z", "a", "derived"}) {
		t.Fatalf("field order: %v (%v)", fields, err)
	}
	for _, invalid := range []string{"sample)", "absent"} {
		if _, err := db.Fields(t.Context(), invalid); err == nil {
			t.Fatalf("accepted invalid projection %q", invalid)
		}
	}
	metadata, err := db.Metadata(t.Context())
	if err != nil || metadata["schema_version"] != "6" {
		t.Fatalf("%v %v", metadata, err)
	}
	count := 0
	if err = db.Each(t.Context(), "catalog_teach_semester_list", func(row Row) error {
		count++
		if row["nameZh"] != "Fixture semester" {
			t.Fatal(row)
		}
		return nil
	}); err != nil || count != 1 {
		t.Fatalf("rows %d: %v", count, err)
	}
	if err = db.db.Exec("DELETE FROM metadata").Error; err == nil {
		t.Fatal("snapshot allowed write")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err = db.Each(ctx, "metadata", func(Row) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	// A cancellation during iteration must stop this cursor and leave the
	// single read connection ready for the next query.
	stream, stopStream := context.WithCancel(t.Context())
	defer stopStream()
	visited := 0
	err = db.Each(stream, "metadata", func(Row) error {
		visited++
		stopStream()
		return nil
	})
	if !errors.Is(err, context.Canceled) || visited != 1 {
		t.Fatalf("canceled after %d rows: %v", visited, err)
	}
	if next, err := db.Metadata(t.Context()); err != nil || len(next) != len(metadata) {
		t.Fatalf("read after cancellation: got %d entries: %v", len(next), err)
	}
	stop := errors.New("stop iteration")
	if err = db.Each(t.Context(), "metadata", func(Row) error { return stop }); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if _, err = db.Metadata(t.Context()); err != nil {
		t.Fatalf("cursor not released: %v", err)
	}
	if err = db.Each(t.Context(), `metadata"; DROP TABLE metadata`, func(Row) error { return nil }); err == nil {
		t.Fatal("invalid identifier accepted")
	}
}
