package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// A semester can be interleaved with another in SQLite rowid order. Group
// overlapping ranges and invalidate every member if any of their pages change.
type slotSpan struct {
	first, last, count int64
	terms              []int64
}

func (d *Database) slotSpans(ctx context.Context) []slotSpan {
	columns, err := d.Fields(ctx, ScheduleTable)
	if err != nil {
		return nil
	}
	for _, name := range columns {
		if strings.EqualFold(name, "_rowid_") {
			return nil
		}
	}
	var terms []struct{ Term, First, Last, Count, Invalid int64 }
	const projection = `CAST(semester_id AS INTEGER) AS term, min(_rowid_) AS first,
 max(_rowid_) AS last, count(*) AS count,
 count(CASE WHEN semester_id IS NULL OR typeof(semester_id) NOT IN ('integer','text')
 OR CAST(semester_id AS TEXT) != CAST(CAST(semester_id AS INTEGER) AS TEXT) THEN 1 END) AS invalid`
	if err := d.db.WithContext(ctx).Table(ScheduleTable).Select(projection).Group("CAST(semester_id AS INTEGER)").Order("first").Scan(&terms).Error; err != nil {
		return nil
	}
	var spans []slotSpan
	for _, t := range terms {
		if t.Term <= 0 || t.Invalid != 0 || t.Count <= 0 || t.First <= 0 || t.First > t.Last {
			return nil
		}
		if len(spans) == 0 || t.First > spans[len(spans)-1].last {
			spans = append(spans, slotSpan{first: t.First})
		}
		s := &spans[len(spans)-1]
		s.last = max(s.last, t.Last)
		s.count += t.Count
		s.terms = append(s.terms, t.Term)
	}
	return spans
}

// ScheduleFingerprints is only available on immutable inputs already checked
// by AcademicFingerprints. The b-tree leaf order is the rowid order. Hash a
// boundary page into both spans, so an edit can invalidate extra semesters.
// Legacy layouts, overflow pages and incomplete inventories take the full path.
func (d *Database) ScheduleFingerprints(ctx context.Context, verified Fingerprints) map[int64]string {
	if len(verified[ScheduleTable]) != sha256.Size*2 {
		return nil
	}
	spans := d.slotSpans(ctx)
	if len(spans) == 0 {
		return nil
	}
	db := d.db.WithContext(ctx)
	var size int64
	var schema, encoding string
	if db.Raw("PRAGMA page_size").Scan(&size).Error != nil || size < 512 || size > 4096 ||
		db.Raw("PRAGMA encoding").Scan(&encoding).Error != nil ||
		db.Table("sqlite_schema").Select("sql").Where("type = 'table' AND name = ?", ScheduleTable).Scan(&schema).Error != nil || schema == "" {
		return nil
	}
	// At most three hexadecimal digits per path element on these page sizes.
	rows, err := db.Raw("SELECT pagetype,pageno,ncell FROM main.dbstat('main') WHERE name=? AND pagetype!='internal' ORDER BY path", ScheduleTable).Rows()
	if err != nil {
		return nil
	}
	defer rows.Close()
	file, err := os.Open(d.path)
	if err != nil {
		return nil
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil
	}
	out := make(map[int64]string)
	buf := make([]byte, size)
	h := sha256.New()
	var consumed int64
	for rows.Next() {
		var kind string
		var page, cells int64
		if rows.Scan(&kind, &page, &cells) != nil || kind != "leaf" || cells <= 0 || page <= 0 || page > info.Size()/size {
			return nil
		}
		if _, err := file.ReadAt(buf, (page-1)*size); err != nil {
			return nil
		}
		for offset := int64(0); offset < cells; {
			if len(spans) == 0 {
				return nil
			}
			s := spans[0]
			if consumed == 0 {
				fmt.Fprintln(h, size, encoding, schema, s.first, s.last, s.count, s.terms)
			}
			n := min(cells-offset, s.count-consumed)
			fmt.Fprintln(h, page, offset, n)
			h.Write(buf)
			offset += n
			consumed += n
			if consumed == s.count {
				digest := hex.EncodeToString(h.Sum(nil))
				for _, term := range s.terms {
					out[term] = digest
				}
				spans = spans[1:]
				consumed = 0
				h.Reset()
			}
		}
	}
	if rows.Err() != nil || ctx.Err() != nil || len(spans) != 0 {
		return nil
	}
	return out
}
