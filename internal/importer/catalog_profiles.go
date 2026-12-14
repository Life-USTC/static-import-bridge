package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"strconv"

	"github.com/Life-USTC/static-import-bridge/internal/snapshot"
	"github.com/klauspost/compress/s2"
)

type OfficialProfile struct {
	CourseBuild
	SemesterJwID, CourseJwID int64
	document                 string
	compressed               []byte
	dictionary               *s2.Dict
	documentSize             int
	checksum                 uint32
}
type CatalogProfiles struct {
	Courses, Sections                                 []OfficialProfile
	CourseIdentityConflicts, SectionIdentityConflicts int
}

// Check the expected length before allocating the reconstructed document.
// These blocks exist only in the in-memory plan. The database, digests and
// rollback path always use the original JSON text.
func (p OfficialProfile) PayloadJSON() (string, error) {
	if p.compressed == nil {
		return p.document, nil
	}
	data, err := p.payloadBytes(nil)
	return string(data), err
}

// A decoded document may share dst. Callers retaining documents pass nil.
func (p OfficialProfile) payloadBytes(dst []byte) ([]byte, error) {
	if p.compressed == nil {
		return []byte(p.document), nil
	}
	if p.dictionary == nil {
		return nil, errors.New("missing profile dictionary")
	}
	length, err := s2.DecodedLen(p.compressed)
	if err != nil || length != p.documentSize {
		return nil, io.ErrUnexpectedEOF
	}
	body, err := p.dictionary.Decode(dst, p.compressed)
	if err != nil {
		return nil, err
	}
	if crc32.ChecksumIEEE(body) != p.checksum {
		return nil, errors.New("corrupt profile document")
	}
	return body, nil
}

// Documents within one source table repeat many of the same fields. Seed
// a shared dictionary from a bounded prefix. Each document remains separately
// decodable, including earlier rows when later duplicates are rejected.
type profileCompressor struct {
	seed, scratch []byte
	dictionary    *s2.Dict
}

func (c *profileCompressor) compact(p *OfficialProfile) {
	c.compress(p, []byte(p.document))
}

// The input may belong to the pooled JSON encoder. Copy the dictionary seed
// and any retained block before returning. On false the caller keeps the text.
func (c *profileCompressor) compress(p *OfficialProfile, doc []byte) bool {
	if len(doc) < 128 || s2.MaxEncodedLen(len(doc)) < 0 {
		return false
	}
	if c.dictionary == nil {
		n := min(len(doc), s2.MaxDictSize-len(c.seed))
		c.seed = append(c.seed, doc[:n]...)
		if len(c.seed) < 16<<10 {
			return false
		}
		c.dictionary = s2.MakeDict(c.seed, nil)
		c.seed = nil
	}
	c.scratch = c.dictionary.Encode(c.scratch, doc)
	if len(c.scratch) < len(doc) {
		p.compressed = bytes.Clone(c.scratch)
		p.dictionary = c.dictionary
		p.documentSize = len(doc)
		p.checksum = crc32.ChecksumIEEE(doc)
		p.document = ""
		return true
	}
	return false
}

func profileID(value any) (int64, bool) {
	switch n := value.(type) {
	case int64:
		return n, n > 0 && n <= 2147483647
	case float64:
		if n > 0 && n <= 2147483647 && n == float64(int64(n)) {
			return int64(n), true
		}
	}
	return 0, false
}
func mapOfficialProfile(row snapshot.Row, section profileObject) *OfficialProfile {
	id, ok := profileID(row["id"])
	code, codeIsString := row["code"].(string)
	document, documentIsString := row["payload_json"].(string)
	if !ok || !codeIsString || text(code) == "" || text(code) != code || !documentIsString {
		return nil
	}
	var payload map[string]any
	if section != nil {
		// A section needs only these three identity fields. The ordered
		// document is also used when supplementing the primary source.
		payload = map[string]any{"id": section.get("id"), "code": section.get("code"), "courseId": section.get("courseId")}
	} else if json.Unmarshal([]byte(document), &payload) != nil {
		return nil
	}
	payloadID, hasID := profileID(payload["id"])
	if !hasID || payloadID != id || payload["code"] != code {
		return nil
	}
	profile := &OfficialProfile{CourseBuild: CourseBuild{JwID: id, Code: code}, document: document}
	if section != nil {
		course, ok := profileID(row["courseId"])
		context := row["semester_id"]
		if value, ok := context.(string); ok && nonnegativeInteger.MatchString(value) {
			context, _ = strconv.ParseInt(value, 10, 64)
		}
		semester, hasSemester := profileID(context)
		payloadCourse, hasCourse := profileID(payload["courseId"])
		if !ok || !hasSemester || !hasCourse || payloadCourse != course {
			return nil
		}
		profile.CourseJwID, profile.SemesterJwID = course, semester
	} else {
		name, _ := payload["name"].(map[string]any)
		profile.NameCN, profile.NameEN = text(name["cn"]), optionalText(name["en"])
		if profile.NameCN == "" && profile.NameEN != nil {
			profile.NameCN = *profile.NameEN
		}
		if profile.NameCN == "" {
			profile.NameCN = code
		}
		profile.Category = optionalText(payload["courseCategory"])
		profile.Classify = optionalText(payload["courseClassify"])
		profile.Type = optionalText(payload["courseType"])
	}
	return profile
}
func profileIdentity(p OfficialProfile, section bool) string {
	if section {
		return strconv.FormatInt(p.SemesterJwID, 10) + ":" + strconv.FormatInt(p.JwID, 10)
	}
	return p.Code
}
func profilePrimitiveEqual(a, b any) bool {
	switch a.(type) {
	case nil, string, float64, bool:
		return a == b
	}
	return false
}
func sameProfileCourse(a, b profileObject) bool {
	left, leftExists := a.lookup("courseId")
	right, rightExists := b.lookup("courseId")
	return leftExists == rightExists && profilePrimitiveEqual(left, right)
}

// Merge only after validating the same identity in both tables. An
// incompatible fallback is ignored and counted without replacing the primary.
func (c *profileCompressor) merge(known OfficialProfile, next *OfficialProfile, section bool, payload profileObject) (bool, error) {
	previous, err := known.PayloadJSON()
	if err != nil {
		return false, err
	}
	preferred, err := parseProfileJSON(previous)
	if err != nil {
		return false, err
	}
	if payload == nil {
		payload, err = parseProfileJSON(next.document)
		if err != nil {
			return false, err
		}
	}
	return c.supplement(next, section, preferred, payload)
}

func (c *profileCompressor) supplement(next *OfficialProfile, section bool, preferred, payload profileObject) (bool, error) {
	if !sameProfileCourse(preferred, payload) {
		return false, nil
	}
	value := supplementProfile(preferred, payload)
	if section {
		// Section identity is already verified. Only courses need the merged
		// document as a string to rebuild typed fields.
		err := withProfileJSON(value, func(doc []byte) {
			if !c.compress(next, doc) {
				next.document = string(doc)
			}
		})
		return err == nil, err
	}
	document, err := encodeProfileJSON(value)
	if err != nil {
		return false, err
	}
	merged := mapOfficialProfile(snapshot.Row{"id": next.JwID, "code": next.Code, "payload_json": document}, nil)
	if merged == nil {
		return false, nil
	}
	*next = *merged
	c.compact(next)
	return true, nil
}

func sectionProfile(row snapshot.Row) (*OfficialProfile, profileObject) {
	document, _ := row["payload_json"].(string)
	payload, err := parseProfileJSON(document)
	if err != nil {
		return nil, nil
	}
	return mapOfficialProfile(row, payload), payload
}

// A one-to-one catalog needs only one parse per document and one compression
// per pair. A partial scan can supply conversions but cannot determine which
// profiles survive. The full conflict pass must still see both tables.
func pairedSectionProfiles(ctx context.Context, source *snapshot.Database) ([]OfficialProfile, bool, error) {
	mismatch := errors.New("unmatched section profiles")
	profiles := []OfficialProfile{}
	seen := map[int64]bool{}
	var compressor profileCompressor
	complete, err := source.EachSectionProfilePair(ctx, sectionProfileTables, func(a, b snapshot.Row) error {
		first, preferred := sectionProfile(a)
		next, fallback := sectionProfile(b)
		if first == nil || next == nil || first.JwID != next.JwID || seen[first.JwID] ||
			first.SemesterJwID != next.SemesterJwID || first.Code != next.Code {
			return mismatch
		}
		merged, err := compressor.supplement(next, true, preferred, fallback)
		if err != nil {
			return err
		}
		if !merged {
			return mismatch
		}
		seen[first.JwID] = true
		profiles = append(profiles, *next)
		return nil
	})
	if err == mismatch {
		return profiles, false, nil
	}
	if err != nil || !complete {
		return nil, false, err
	}
	return profiles, true, nil
}

func readOfficialProfiles(ctx context.Context, source *snapshot.Database, tables []string, section bool, verified []OfficialProfile) ([]OfficialProfile, int, error) {
	// Only the first primary row and its unique companion were validated
	// together in this snapshot. Later duplicates still have to invalidate
	// the first row, even if it has already been converted and compressed.
	pairs := make(map[int64]*OfficialProfile, len(verified))
	for i := range verified {
		pairs[verified[i].JwID] = &verified[i]
	}
	combined := map[int64]OfficialProfile{}
	order := []int64{}
	owners, blockedKeys := map[string]int64{}, map[string]bool{}
	blockedIDs := map[int64]bool{}
	conflicts := 0
	for _, table := range tables {
		exists, err := source.HasTable(ctx, table)
		if err != nil {
			return nil, conflicts, err
		}
		if !exists {
			continue
		}
		// Stage compact candidates without modifying previous sources. A later
		// duplicate can invalidate an earlier candidate in the same table.
		count, err := source.RowCount(ctx, table)
		if err != nil {
			return nil, conflicts, err
		}
		var compressor profileCompressor
		pending := make([]OfficialProfile, 0, count)
		rejected := map[int64]bool{}
		seen, invalid := map[int64]bool{}, map[int64]bool{}
		byKey := map[string]int64{}
		err = source.Each(ctx, table, func(row snapshot.Row) error {
			id, validID := profileID(row["id"])
			if !validID {
				conflicts++
				return nil
			}
			known, exists := combined[id]
			var profile *OfficialProfile
			var sectionPayload profileObject
			reuse := pairs[id] != nil && !seen[id]
			if reuse {
				profile = pairs[id]
			} else if section {
				profile, sectionPayload = sectionProfile(row)
			} else {
				profile = mapOfficialProfile(row, nil)
			}
			if profile == nil {
				invalid[id] = true
				return nil
			}
			key := profileIdentity(*profile, section)
			if seen[profile.JwID] {
				invalid[profile.JwID] = true
			}
			if owner, exists := byKey[key]; exists && owner != profile.JwID {
				invalid[owner], invalid[profile.JwID] = true, true
			}
			seen[profile.JwID], byKey[key] = true, profile.JwID
			if invalid[profile.JwID] {
				return nil
			}
			owner, owned := owners[key]
			if blockedIDs[profile.JwID] || blockedKeys[key] || (owned && owner != profile.JwID) || (exists && (profileIdentity(known, section) != key || known.Code != profile.Code)) {
				rejected[profile.JwID] = true
				return nil
			}
			if exists && !reuse {
				ok, err := compressor.merge(known, profile, section, sectionPayload)
				if err != nil {
					return err
				}
				if !ok {
					rejected[profile.JwID] = true
					return nil
				}
			} else if !reuse {
				compressor.compact(profile)
			}
			pending = append(pending, *profile)
			return nil
		})
		if err != nil {
			return nil, conflicts, err
		}
		conflicts += len(invalid)
		for id := range invalid {
			if _, exists := combined[id]; !exists {
				blockedIDs[id] = true
			}
		}
		for key, id := range byKey {
			if _, exists := owners[key]; invalid[id] && !exists {
				blockedKeys[key] = true
			}
		}
		for id := range rejected {
			if !invalid[id] {
				conflicts++
			}
		}
		for _, profile := range pending {
			if invalid[profile.JwID] {
				continue
			}
			if _, exists := combined[profile.JwID]; !exists {
				order = append(order, profile.JwID)
			}
			combined[profile.JwID] = profile
			owners[profileIdentity(profile, section)] = profile.JwID
		}
	}
	result := make([]OfficialProfile, 0, len(order))
	for _, id := range order {
		result = append(result, combined[id])
	}
	return result, conflicts, nil
}

var courseProfileTables = []string{"catalog_teach_course_infos", "jw_catalog_course_infos"}
var sectionProfileTables = []string{"catalog_teach_lesson_infos", "jw_catalog_lesson_infos"}

func LoadCatalogProfiles(ctx context.Context, source *snapshot.Database) (CatalogProfiles, error) {
	var result CatalogProfiles
	var err error
	result.Courses, result.CourseIdentityConflicts, err = readOfficialProfiles(ctx, source, courseProfileTables, false, nil)
	if err != nil {
		return result, err
	}
	var paired bool
	result.Sections, paired, err = pairedSectionProfiles(ctx, source)
	if err == nil && !paired {
		result.Sections, result.SectionIdentityConflicts, err = readOfficialProfiles(ctx, source, sectionProfileTables, true, result.Sections)
	}
	return result, err
}
func OfficialCourseBuilds(courses []CourseBuild, profiles CatalogProfiles) []CourseBuild {
	ids, codes := map[int64]bool{}, map[string]bool{}
	for _, c := range courses {
		ids[c.JwID], codes[c.Code] = true, true
	}
	result := []CourseBuild{}
	for _, p := range profiles.Courses {
		if !ids[p.JwID] && !codes[p.Code] {
			result = append(result, p.CourseBuild)
		}
	}
	return result
}
