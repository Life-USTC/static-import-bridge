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
	type sourceTable struct {
		name    string
		digest  hash.Hash
		sawRoot bool
	}
	byRoot := make(map[int64]*sourceTable, len(tables))
	var names []string
	for _, table := range tables {
		if table.Type != "table" || table.Root < 1 {
			return nil, errors.New("unsupported SQLite source layout")
		}
		if table.Name == "metadata" {
			continue
		}
		if byRoot[table.Root] != nil {
			return nil, errors.New("duplicate SQLite table root")
		}
		h := sha256.New()
		byRoot[table.Root] = &sourceTable{name: table.Name, digest: h}
		fmt.Fprintln(h, size, encoding)
		if err := json.NewEncoder(h).Encode(table); err != nil {
			return nil, err
		}
		names = append(names, table.Name)
	}
	if len(names) == 0 {
		return nil, errors.New("no source tables")
	}
	// Resolve each table name once in SQLite. Only two integers cross the
	// driver boundary for each page, including overflow pages.
	pages, err := db.Raw(`
		SELECT s.rootpage, p.pageno
		FROM sqlite_schema AS s
		CROSS JOIN main.dbstat('main') AS p
		WHERE p.name = s.name AND s.type = 'table' AND s.name IN ?
		ORDER BY p.pageno`, names).Rows()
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
	window := pageWindow{file: file, size: info.Size(), data: make([]byte, 0, 1<<20)}
	var first, last int64
	var current *sourceTable
	flush := func() error {
		if current == nil {
			return nil
		}
		fmt.Fprintln(current.digest, first, last)
		return window.hashRange(ctx, current.digest, (first-1)*size, last*size)
	}
	var root, page int64
	for pages.Next() {
		if err := pages.Scan(&root, &page); err != nil {
			return nil, err
		}
		table := byRoot[root]
		if table == nil || page <= last || page > info.Size()/size {
			return nil, errors.New("invalid SQLite page sequence")
		}
		if page != last+1 || table != current {
			if err := flush(); err != nil {
				return nil, err
			}
			current, first = table, page
		}
		last = page
		if page == root {
			table.sawRoot = true
		}
	}
	if err := pages.Err(); err != nil {
		return nil, err
	}
	if err := flush(); err != nil {
		return nil, err
	}
	result := make(Fingerprints, len(byRoot))
	for _, table := range byRoot {
		if !table.sawRoot {
			return nil, errors.New("incomplete SQLite page inventory")
		}
		result[table.name] = hex.EncodeToString(table.digest.Sum(nil))
	}
	return result, nil
}

// The inventory visits physical pages in order. Read nearby ranges together
// even across table boundaries, but hash only the bytes owned by each range.
type pageWindow struct {
	file  io.ReaderAt
	size  int64
	start int64
	data  []byte
}

func (w *pageWindow) hashRange(ctx context.Context, h hash.Hash, offset, end int64) error {
	if offset < w.start || offset >= end || end > w.size || cap(w.data) == 0 {
		return errors.New("invalid SQLite byte range")
	}
	for offset < end {
		if err := ctx.Err(); err != nil {
			return err
		}
		if offset >= w.start+int64(len(w.data)) {
			w.start = offset
			w.data = w.data[:min(int64(cap(w.data)), w.size-offset)]
			if _, err := w.file.ReadAt(w.data, offset); err != nil {
				return err
			}
		}
		stop := min(end, w.start+int64(len(w.data)))
		h.Write(w.data[offset-w.start : stop-w.start])
		offset = stop
	}
	return ctx.Err()
}
