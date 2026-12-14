package importer

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hash"
	"io"
	"slices"
	"strconv"
	"strings"
)

const (
	officialProfilesGroup = "official-profiles"
	sectionReferenceGroup = "section-reference-data"
	sectionCoreGroup      = "section-page-core"
	sectionCoreSource     = "section-page-core-source"
)

func semesterGroup(term int64) string { return "semester:" + strconv.FormatInt(term, 10) }

// Bun hashes a sequence of collections. Each collection has its own brackets,
// and each input line (including duplicates) contributes exactly one newline.
type groupHash struct{ hash.Hash }

func newGroupHash() groupHash   { return groupHash{sha256.New()} }
func (d groupHash) sum() string { return hex.EncodeToString(d.Sum(nil)) }

// UTF-8 byte ordering differs from JavaScript UTF-16 order for supplementary
// characters. All inputs are JSON and therefore valid Unicode.
func compareWire(a, b string) int {
	// ASCII strings and BMP-only strings can take the same fast path as UTF-8.
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	if i == len(a) || i == len(b) || a[i] < 0xee || b[i] < 0xee {
		return strings.Compare(a, b)
	}
	// Only the leading bytes of U+E000..FFFF and U+10000..10FFFF
	// reverse order. Bytes after a shared UTF-8 prefix are continuation bytes.
	supplementaryA, supplementaryB := a[i] >= 0xf0, b[i] >= 0xf0
	if supplementaryA != supplementaryB {
		if supplementaryA {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func (d groupHash) add(lines []string) {
	// Native string sorting skips long shared JSON prefixes efficiently. Check
	// JavaScript order before hashing, including mixed BMP and supplementary text.
	slices.Sort(lines)
	if !slices.IsSortedFunc(lines, compareWire) {
		slices.SortFunc(lines, compareWire)
	}
	// Batch short lines so the hash doesn't need a byte slice per string.
	w := bufio.NewWriter(d)
	w.WriteByte('[')
	for _, line := range lines {
		w.WriteString(line)
		w.WriteByte('\n')
	}
	w.WriteByte(']')
	w.Flush()
}

func addRows[T any](d groupHash, rows []T, line func(T) json.RawMessage) {
	lines := make([]string, len(rows))
	for i, row := range rows {
		lines[i] = string(line(row))
	}
	d.add(lines)
}

// A profile's first field is a unique positive jwId. Sorting its decimal
// representation plus the following delimiter is enough to order full JSON.
// Stream the large payloads one at a time to bound memory.
func (d groupHash) profiles(ctx context.Context, rows []OfficialProfile, section bool) error {
	type item struct {
		key string
		row *OfficialProfile
	}
	ordered := make([]item, len(rows))
	for i := range rows {
		ordered[i] = item{strconv.FormatInt(rows[i].JwID, 10) + ",", &rows[i]}
	}
	slices.SortFunc(ordered, func(a, b item) int { return strings.Compare(a.key, b.key) })
	io.WriteString(d, "[")
	var scratch []byte
	for _, entry := range ordered {
		if err := ctx.Err(); err != nil {
			return err
		}
		doc := entry.row.document
		if entry.row.compressed != nil {
			body, err := entry.row.payloadBytes(scratch)
			if err != nil {
				return err
			}
			doc = string(body)
			if cap(body) <= maxPooledProfileBytes {
				scratch = body
			}
		}
		if err := d.writeProfile(entry.row, doc, section); err != nil {
			return err
		}
		io.WriteString(d, "\n")
	}
	io.WriteString(d, "]")
	return nil
}

func (d groupHash) writeProfile(p *OfficialProfile, doc string, section bool) error {
	write := func(line []byte) { d.Write(line) }
	if section {
		return withProfileJSON(struct {
			JwID     int64  `json:"jwId"`
			Code     string `json:"code"`
			Payload  string `json:"payloadJson"`
			Semester int64  `json:"semesterJwId"`
			Course   int64  `json:"courseJwId"`
		}{p.JwID, p.Code, doc, p.SemesterJwID, p.CourseJwID}, write)
	}
	return withProfileJSON(struct {
		JwID     int64   `json:"jwId"`
		Code     string  `json:"code"`
		Payload  string  `json:"payloadJson"`
		NameCN   string  `json:"nameCn"`
		NameEN   *string `json:"nameEn,omitempty"`
		Category *string `json:"categoryName,omitempty"`
		Classify *string `json:"classifyName,omitempty"`
		Type     *string `json:"typeName,omitempty"`
	}{p.JwID, p.Code, doc, p.NameCN, p.NameEN, p.Category, p.Classify, p.Type}, write)
}
