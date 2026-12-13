package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"maps"
	"os"
	"strings"
)

// Fingerprints are local reuse keys for verified SQLite source tables.
// A missing inventory disables all reuse, including a match on two nil maps.
type Fingerprints map[string]string

func (f Fingerprints) Equal(other Fingerprints) bool {
	return len(f) > 0 && maps.Equal(f, other)
}

func (f Fingerprints) SameTables(other Fingerprints, names ...string) bool {
	if len(f) == 0 || len(other) == 0 || len(names) == 0 {
		return false
	}
	for _, name := range names {
		if f[name] != other[name] {
			return false
		}
	}
	return true
}

// AcademicFingerprints returns only keys for academic planning.
func (d *Database) AcademicFingerprints(ctx context.Context) Fingerprints {
	academic, _ := d.SourceFingerprints(ctx)
	return academic
}

// SourceFingerprints separates academic sources from Young records and their
// fetch receipts in a single pass over table and overflow pages. The caller
// checks metadata separately. Unsupported layouts disable all reuse.
func (d *Database) SourceFingerprints(ctx context.Context) (academic, young Fingerprints) {
	academic, err := d.tableFingerprints(ctx)
	if err != nil {
		return nil, nil
	}
	young = Fingerprints{}
	for name, digest := range academic {
		if name == "upstream_fetches" || strings.HasPrefix(name, "young_") {
			young[name] = digest
			delete(academic, name)
		}
	}
	return academic, young
}

func (d *Database) tableFingerprints(ctx context.Context) (Fingerprints, error) {
	for _, suffix := range []string{"-wal", "-journal"} {
		if info, err := os.Stat(d.path + suffix); err == nil && info.Size() > 0 || err != nil && !os.IsNotExist(err) {
			return nil, errors.New("source has an outstanding journal")
		}
	}
	db := d.db.WithContext(ctx)
	var tables []struct {
		Name string
		Type string
		Root int64  `gorm:"column:rootpage"`
		SQL  string `gorm:"column:sql"`
	}
	if err := db.Raw("SELECT name,type,rootpage,sql FROM sqlite_schema WHERE type IN ('table','view') ORDER BY name").Scan(&tables).Error; err != nil {
		return nil, err
	}
	var size int64
	var encoding string
	if err := db.Raw("PRAGMA page_size").Scan(&size).Error; err != nil {
		return nil, err
	}
	if err := db.Raw("PRAGMA encoding").Scan(&encoding).Error; err != nil {
		return nil, err
	}
	if size < 512 || size > 65536 {
		return nil, errors.New("unknown SQLite page size")
	}
	hashes := make(map[string]hash.Hash)
	var names []string
	missing := map[string]bool{}
	for _, table := range tables {
		if table.Type != "table" || table.Root < 1 {
			return nil, errors.New("unsupported SQLite source layout")
		}
		if table.Name == "metadata" {
			continue
		}
		h := sha256.New()
		hashes[table.Name] = h
		fmt.Fprintln(h, size, encoding)
		if err := json.NewEncoder(h).Encode(table); err != nil {
			return nil, err
		}
		names = append(names, table.Name)
		missing[table.Name] = true
	}
	if len(names) == 0 {
		return nil, errors.New("no source tables")
	}
	pages, err := db.Raw("SELECT name,pageno FROM main.dbstat('main') WHERE name IN ? ORDER BY pageno", names).Rows()
	if err != nil {
		return nil, err
	}
	defer pages.Close()
	file, err := os.Open(d.path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	buf := make([]byte, 1024*1024)
	var first, last int64
	var current string
	flush := func() error {
		if first == 0 {
			return nil
		}
		h := hashes[current]
		fmt.Fprintln(h, first, last)
		start, length := (first-1)*size, (last-first+1)*size
		pageReader := io.NewSectionReader(file, start, length)
		copied, err := io.CopyBuffer(h, contextReader{ctx, pageReader}, buf)
		if err != nil {
			return err
		}
		if copied != length {
			return io.ErrUnexpectedEOF
		}
		return nil
	}
	for pages.Next() {
		var name string
		var page int64
		if err := pages.Scan(&name, &page); err != nil {
			return nil, err
		}
		if hashes[name] == nil || page <= last || page > info.Size()/size {
			return nil, errors.New("invalid SQLite page sequence")
		}
		if first == 0 || page != last+1 || name != current {
			if err := flush(); err != nil {
				return nil, err
			}
			current, first = name, page
		}
		last = page
		delete(missing, name)
	}
	if err := pages.Err(); err != nil {
		return nil, err
	}
	if len(missing) > 0 {
		return nil, errors.New("incomplete SQLite page inventory")
	}
	if err := flush(); err != nil {
		return nil, err
	}
	result := make(Fingerprints, len(hashes))
	for name, h := range hashes {
		result[name] = hex.EncodeToString(h.Sum(nil))
	}
	return result, nil
}
