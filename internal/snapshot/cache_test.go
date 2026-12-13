package snapshot

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReserveCacheProtectsActiveFilesAndUnrelatedData(t *testing.T) {
	dir := t.TempDir()
	m, raw, gzip := fixture(t)
	current := m.Snapshot.SHA256 + ".sqlite"
	compressed := m.Compressed.SHA256 + ".sqlite.gz"
	old := strings.Repeat("a", 64) + ".sqlite"
	recent := strings.Repeat("b", 64) + ".sqlite"
	interrupted := strings.Repeat("c", 64) + ".sqlite." + strings.Repeat("0", 36) + ".partial"
	for _, name := range []string{old, recent, current, compressed, interrupted, ".snapshot-129", "other.sqlite", ".snapshot-user"} {
		body := []byte("test")
		switch name {
		case current:
			body = raw
		case compressed:
			body = gzip
		}
		if err := os.WriteFile(filepath.Join(dir, name), body, 0600); err != nil {
			t.Fatal(err)
		}
	}
	then := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, old), then, then); err != nil {
		t.Fatal(err)
	}
	if err := Reserve(t.Context(), dir, m, m.Snapshot.Size+m.Compressed.Size+4); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{old, interrupted, ".snapshot-129"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !os.IsNotExist(err) {
			t.Errorf("%s was retained", name)
		}
	}
	for _, name := range []string{current, compressed, recent, "other.sqlite", ".snapshot-user"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("lost %s", name)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Reserve(ctx, dir, m, 1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled reservation: %v", err)
	}
	if err := Reserve(t.Context(), dir, m, 1); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{current, compressed} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("lost %s under pressure", name)
		}
	}
}

func TestReserveBeforeFirstDownload(t *testing.T) {
	m, _, _ := fixture(t)
	for _, tc := range []struct {
		name                    string
		raw, compressed, budget int64
		keep                    bool
	}{
		{"both files and old copy fit", m.Snapshot.Size, m.Compressed.Size, m.Snapshot.Size + m.Compressed.Size + 4, true},
		{"incoming gzip displaces old copy", m.Snapshot.Size, m.Compressed.Size, m.Snapshot.Size + m.Compressed.Size + 3, false},
		{"incoming files exceed int64", math.MaxInt64 - 1, math.MaxInt64 - 1, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			old := filepath.Join(dir, strings.Repeat("f", 64)+".sqlite")
			if err := os.WriteFile(old, []byte("test"), 0600); err != nil {
				t.Fatal(err)
			}
			incoming := m
			incoming.Snapshot.Size = tc.raw
			incoming.Compressed.Size = tc.compressed
			if err := Reserve(t.Context(), dir, incoming, tc.budget); err != nil {
				t.Fatal(err)
			}
			_, err := os.Stat(old)
			if tc.keep && err != nil || !tc.keep && !os.IsNotExist(err) {
				t.Fatalf("retained old copy = %t, want %t (stat error %v)", err == nil, tc.keep, err)
			}
		})
	}
}
