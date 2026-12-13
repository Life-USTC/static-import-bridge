package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReserveCacheProtectsActiveFilesAndUnrelatedData(t *testing.T) {
	dir := t.TempDir()
	m, _, _ := fixture(t)
	current := m.Snapshot.SHA256 + ".sqlite"
	compressed := m.Compressed.SHA256 + ".sqlite.gz"
	old := strings.Repeat("a", 64) + ".sqlite"
	recent := strings.Repeat("b", 64) + ".sqlite"
	interrupted := strings.Repeat("c", 64) + ".sqlite." + strings.Repeat("0", 36) + ".partial"
	for _, name := range []string{old, recent, current, compressed, interrupted, ".snapshot-129", "other.sqlite", ".snapshot-user"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("test"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	then := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(dir, old), then, then); err != nil {
		t.Fatal(err)
	}
	if err := Reserve(t.Context(), dir, m, m.Snapshot.Size+8); err != nil {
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
