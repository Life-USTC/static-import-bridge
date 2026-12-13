package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// Only remove files owned by the single worker using this cache. Protect the
// current raw generation and its verified compressed retry copy even when they
// exceed the nominal budget.
var cacheEntry = regexp.MustCompile(`^[a-f0-9]{64}\.sqlite(?:\.gz|\.[a-f0-9-]{36}\.partial)?$`)
var interrupted = regexp.MustCompile(`^\.snapshot-[0-9]+$`)

func Reserve(ctx context.Context, dir string, m Manifest, limit int64) error {
	if err := m.Validate(); err != nil {
		return err
	}
	if limit < 0 {
		return errors.New("negative cache budget")
	}
	if err := os.MkdirAll(dir, 0750); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	// The first download needs space for both artifacts even when neither
	// exists yet. Subtract separately so their sum cannot overflow int64.
	remaining := max(0, limit-m.Snapshot.Size)
	remaining = max(0, remaining-m.Compressed.Size)
	raw := m.Snapshot.SHA256 + ".sqlite"
	compressed := m.Compressed.SHA256 + ".sqlite.gz"
	var older []os.FileInfo
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := entry.Name()
		if name == raw || name == compressed || !entry.Type().IsRegular() || (!cacheEntry.MatchString(name) && !interrupted.MatchString(name)) {
			continue
		}
		if strings.HasSuffix(name, ".partial") || interrupted.MatchString(name) {
			if err = os.Remove(filepath.Join(dir, name)); err != nil {
				return err
			}
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		older = append(older, info)
	}
	slices.SortStableFunc(older, func(a, b os.FileInfo) int { return b.ModTime().Compare(a.ModTime()) })
	for _, entry := range older {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.Size() <= remaining {
			remaining -= entry.Size()
			continue
		}
		if err = os.Remove(filepath.Join(dir, entry.Name())); err != nil {
			return err
		}
	}
	return nil
}
